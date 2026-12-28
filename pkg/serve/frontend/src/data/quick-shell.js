// Quick terminal keeps the prompt, cwd and scrollback only until close.
import { REQUEST_HEADERS } from "./api.js";
import { failureReason } from "./request-error.js";

export const HISTORY_LIMIT = 20;
export const ENTRY_LIMIT = 30;
export const REQUEST_TIMEOUT_MS = 90000;

// postQuickShell — POST /api/quick-shell. Asks for NDJSON so each step shows
// up as it runs (step_start, step_end, then done); a server that answers plain
// JSON still works. A refusal that still carries steps (the server ran some,
// then failed) is returned as a reply so the steps stay visible next to the error.
export async function postQuickShell(body, signal, { onStepStart, onStepEnd } = {}) {
  const r = await fetch("/api/quick-shell", {
    method: "POST", headers: { ...REQUEST_HEADERS, Accept: "application/x-ndjson, application/json" },
    body: JSON.stringify(body), signal,
  });
  if (r.ok && r.body?.getReader && /x-ndjson/i.test(r.headers.get("Content-Type") || "")) {
    return readEvents(r, { onStepStart, onStepEnd });
  }
  const raw = await r.text();
  let parsed = null;
  try { parsed = raw ? JSON.parse(raw) : null; } catch { parsed = null; }
  if (r.ok) return parsed || {};
  if (parsed && Array.isArray(parsed.steps)) {
    return { ...parsed, error: parsed.error || `Request failed (${r.status})` };
  }
  throw new Error((parsed && parsed.error) || raw || `Request failed (${r.status})`);
}

async function readEvents(r, { onStepStart, onStepEnd }) {
  const reader = r.body.getReader();
  const decoder = new TextDecoder();
  const steps = [];
  let done = null;
  let buffer = "";
  const handle = (line) => {
    if (!line.trim()) return;
    let ev;
    try { ev = JSON.parse(line); } catch { return; }
    if (ev.type === "step_start") onStepStart?.({ command: String(ev.command ?? ""), cwd: ev.cwd ?? "" });
    else if (ev.type === "step_end") {
      steps.push(ev.step);
      onStepEnd?.(ev.step, ev.cwd ?? "");
    } else if (ev.type === "done") done = ev;
  };
  try {
    for (;;) {
      const { value, done: eof } = await reader.read();
      buffer += decoder.decode(value, { stream: !eof });
      const lines = buffer.split("\n");
      buffer = eof ? "" : lines.pop();
      lines.forEach(handle);
      if (eof) break;
    }
  } finally {
    reader.cancel().catch(() => {});
  }
  if (!done) throw new Error("Connection lost before the terminal finished.");
  return { cwd: done.cwd, steps, pending: done.pending, error: done.error };
}

export function normalizeStep(s) {
  return {
    command: String(s?.command ?? ""),
    stdout: String(s?.stdout ?? ""),
    stderr: String(s?.stderr ?? ""),
    exitCode: Number.isFinite(s?.exitCode) ? s.exitCode : 0,
    timedOut: !!s?.timedOut,
    truncated: !!s?.truncated,
  };
}

// cwdLabel — '' is the home directory, shown as ~.
export function cwdLabel(cwd) {
  return cwd || "~";
}

export function typedRequest(draft) {
  const text = draft.trim();
  return text.startsWith("!")
    ? { mode: "command", text: text.slice(1).trimStart() }
    : { mode: "natural", text };
}

const commandDraft = (text) => `! ${text}`;

// This is model context, separate from up/down recall. Use the server's
// redacted steps, never the raw typed command or an unexecuted draft.
function recentContext(entries) {
  return entries.filter((e) => e.steps.length || (e.mode === "natural" && !e.error)).slice(-6).map((e) => ({
    // Omit oversized raw requests rather than splitting a possible secret.
    ...(e.mode === "natural" && e.text.length <= 1024 ? { request: e.text } : {}),
    steps: e.steps.slice(-2).map(({ command, exitCode, stdout, stderr, truncated }) => ({
      command: command.slice(0, 512), exitCode, truncated: !!truncated,
      stdout: !truncated && command.length <= 512 ? stdout.slice(0, 512) : "",
      stderr: truncated ? "" : stderr.slice(0, 512),
    })),
  }));
}

function initial() {
  return {
    cwd: "", draft: "", pending: "", pendingRequest: "",
    entries: [], busy: false, history: [], histPos: -1,
  };
}

export function createQuickShell({ post = postQuickShell, timeoutMs = REQUEST_TIMEOUT_MS } = {}) {
  let state = initial();
  let controller = null;
  let timer = null;
  let gen = 0;
  let nextId = 1;
  let retry = null;
  const listeners = new Set();

  const emit = () => listeners.forEach((fn) => fn(state));
  const set = (patch) => { state = { ...state, ...patch }; emit(); };
  const patchEntry = (id, patch) => set({
    entries: state.entries.map((e) => (e.id === id ? { ...e, ...patch } : e)),
  });
  const abort = () => {
    gen += 1;
    clearTimeout(timer);
    timer = null;
    if (controller) controller.abort();
    controller = null;
    retry = null;
  };

  async function run({ mode, text }, voice = false) {
    if (!text || state.busy) return;
    // Only the typed draft can be restored. Stopping or retrying dictation
    // must never put the transcript into a potentially executable prompt.
    const { draft, pending, pendingRequest, histPos } = state;
    retry = { draft, pending, pendingRequest, histPos };
    const body = { cwd: state.cwd, mode, text };
    const request = mode === "natural" ? text : text === pending ? pendingRequest : "";
    if (mode === "command" && request) body.originalRequest = request;
    if (request) {
      const context = recentContext(state.entries);
      if (context.length) body.history = context;
    }
    const id = nextId++;
    const mine = ++gen;
    controller = new AbortController();
    const { signal } = controller;
    let timedOut = false;
    timer = setTimeout(() => { timedOut = true; controller?.abort(); }, timeoutMs);
    const literal = mode === "command" ? commandDraft(text) : "";
    const history = literal && state.history.at(-1) !== literal
      ? [...state.history, literal].slice(-HISTORY_LIMIT)
      : state.history;
    set({
      busy: true, history, histPos: -1,
      ...(voice ? {} : { draft: "", pending: "", pendingRequest: "" }),
      entries: [...state.entries, { id, mode, text, cwd: state.cwd, steps: [], live: null, error: "", running: true }].slice(-ENTRY_LIMIT),
    });
    try {
      const live = {
        // A stopped or reset request must not repaint the sheet.
        onStepStart: ({ command }) => { if (mine === gen) patchEntry(id, { live: { command } }); },
        onStepEnd: (step) => {
          if (mine !== gen) return;
          const entry = state.entries.find((e) => e.id === id);
          patchEntry(id, { live: null, steps: [...(entry?.steps || []), normalizeStep(step)] });
        },
      };
      const reply = await post(body, signal, live);
      if (mine !== gen) return;
      const patch = { busy: false };
      if (typeof reply?.cwd === "string") patch.cwd = reply.cwd;
      const pending = typeof reply?.pending === "string" ? reply.pending.trim() : "";
      if (pending) Object.assign(patch, { draft: commandDraft(pending), pending, pendingRequest: request });
      state = { ...state, ...patch };
      patchEntry(id, {
        running: false, live: null,
        steps: Array.isArray(reply?.steps) ? reply.steps.map(normalizeStep) : [],
        error: typeof reply?.error === "string" ? reply.error : "",
      });
    } catch (e) {
      if (mine !== gen) return;
      const message = timedOut ? "The request timed out." : (failureReason(e) || "Request failed.");
      state = { ...state, busy: false, ...retry };
      patchEntry(id, { running: false, live: null, error: message });
    } finally {
      if (mine === gen) { clearTimeout(timer); timer = null; controller = null; retry = null; }
    }
  }

  return {
    get: () => state,
    subscribe(fn) { listeners.add(fn); return () => listeners.delete(fn); },
    setDraft(draft) {
      if (state.busy) return;
      const { mode, text } = typedRequest(draft);
      set({ draft, histPos: -1, pending: mode === "command" ? state.pending : "",
        pendingRequest: mode === "command" && text === state.pending ? state.pendingRequest : "" });
    },
    submit() { return run(typedRequest(state.draft)); },
    submitVoice(text) { return run({ mode: "natural", text: text.trim() }, true); },
    // Up/down through the commands run in this sheet (direct mode only).
    recall(dir) {
      if (state.busy || state.history.length === 0) return;
      let pos = state.histPos;
      if (dir < 0) pos = pos < 0 ? state.history.length - 1 : Math.max(0, pos - 1);
      else if (pos < 0) return;
      else pos += 1;
      const command = state.history[pos];
      set({ histPos: command ? pos : -1, draft: command || "", pending: "", pendingRequest: "" });
    },
    stop() {
      if (!state.busy) return;
      const last = state.entries[state.entries.length - 1];
      state = { ...state, busy: false, ...retry };
      abort();
      patchEntry(last.id, { running: false, live: null, error: "Stopped." });
    },
    // Reset and close forget everything: cwd, output, drafts and history.
    reset() { abort(); state = initial(); emit(); },
    close() { abort(); state = initial(); emit(); },
  };
}

// ── The app's single sheet ──────────────────────────────────────────────────
export const quickShell = createQuickShell();

let open = false;
const openListeners = new Set();
const emitOpen = () => openListeners.forEach((fn) => fn(open));

export function isQuickShellOpen() { return open; }
export function subscribeQuickShellOpen(fn) {
  openListeners.add(fn);
  fn(open);
  return () => openListeners.delete(fn);
}
export function openQuickShell() {
  if (open) return;
  quickShell.close();
  open = true;
  emitOpen();
}
export function closeQuickShell() {
  if (!open) return;
  open = false;
  quickShell.close();
  emitOpen();
}
