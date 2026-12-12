// Quick terminal keeps the prompt, cwd and scrollback only until close.
import { REQUEST_HEADERS } from "./api.js";

export const HISTORY_LIMIT = 20;
export const ENTRY_LIMIT = 30;
export const REQUEST_TIMEOUT_MS = 90000;

// postQuickShell — POST /api/quick-shell. A refusal that still carries steps
// (the server ran some, then failed) is returned as a reply so the steps stay
// visible next to the error.
export async function postQuickShell(body, signal) {
  const r = await fetch("/api/quick-shell", {
    method: "POST", headers: REQUEST_HEADERS, body: JSON.stringify(body), signal,
  });
  const raw = await r.text();
  let parsed = null;
  try { parsed = raw ? JSON.parse(raw) : null; } catch { parsed = null; }
  if (r.ok) return parsed || {};
  if (parsed && Array.isArray(parsed.steps)) {
    return { ...parsed, error: parsed.error || `Request failed (${r.status})` };
  }
  throw new Error((parsed && parsed.error) || raw || `Request failed (${r.status})`);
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

// Recognize shell input positively. Unknown words (even next to shell
// punctuation) go through the planner. A pasted "$ " prompt is an explicit
// literal command, including for custom executables. Never classify speech.
const commands = new Set(`
  ls pwd cd mkdir rmdir rm mv cp ln chmod chown stat du df ps uname uptime whoami
  cat head tail wc seq grep rg sed awk cut sort uniq tee less tar gzip zip unzip diff
  git gh npm npx bun node python python3 pip cargo docker kubectl systemctl journalctl
  bash sh zsh sudo env export echo printf which hostname id ssh scp curl wget ping
`.trim().split(/\s+/));

function looksLikeProse(text) {
  if (text.endsWith("?")) return true;
  // Two bare words after a command are ambiguous ("git status please").
  // Keep familiar multi-word subcommands literal; prefer the planner otherwise.
  const [name, arg, next] = text.split(/\s+/);
  if (!next || !/^\p{L}+$/u.test(arg) || !/^\p{L}+$/u.test(next)) return false;
  return !/^(?:npm run|bun run|git (?:add|checkout|switch|push|pull|remote)|docker compose|kubectl get|systemctl (?:status|restart))$/.test(`${name} ${arg}`);
}

function looksLikeCommand(text) {
  const [name, arg] = text.split(/\s+/);
  if (/^(?:\.{0,2}|~)\/\S/.test(name)) return true;
  // Ordinary verbs need stronger evidence than a matching executable name.
  switch (name) {
    case "free": return !arg || arg.startsWith("-");
    case "find": return !arg || /^[.~/\-]/.test(arg);
    case "touch": return !arg || /[./~'"_-]/.test(arg);
    case "make": return !arg || /^(?:-|all$|build$|test$|clean$|install$)/.test(arg);
    case "go": return /^(build|run|vet|test|mod|fmt|version|install|get)$/.test(arg);
    case "sleep": return /^\d/.test(arg);
  }
  return commands.has(name);
}

function typedRequest({ draft, pending, histPos }) {
  const text = draft.trim();
  // Edits to proposal arguments keep their origin; replacing the executable
  // or editing a history item re-enables normal detection in setDraft().
  if (pending || histPos >= 0) return { mode: "command", text };
  if (/^\$\s+/.test(text)) return { mode: "command", text: text.slice(1).trim() };
  if (/^\?\s+/.test(text)) return { mode: "natural", text: text.slice(1).trim() };
  return { mode: !looksLikeProse(text) && looksLikeCommand(text) ? "command" : "natural", text };
}

function initial() {
  return {
    cwd: "", draft: "", pending: "",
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
    retry = { draft: state.draft, pending: state.pending, histPos: state.histPos };
    const id = nextId++;
    const mine = ++gen;
    controller = new AbortController();
    const { signal } = controller;
    let timedOut = false;
    timer = setTimeout(() => { timedOut = true; controller?.abort(); }, timeoutMs);
    const history = mode === "command" && state.history[state.history.length - 1] !== text
      ? [...state.history, text].slice(-HISTORY_LIMIT)
      : state.history;
    set({
      busy: true, history, histPos: -1,
      ...(voice ? {} : { draft: "", pending: "" }),
      entries: [...state.entries, { id, mode, text, cwd: state.cwd, steps: [], error: "", running: true }].slice(-ENTRY_LIMIT),
    });
    try {
      const reply = await post({ cwd: state.cwd, mode, text }, signal);
      if (mine !== gen) return;
      const patch = { busy: false };
      if (typeof reply?.cwd === "string") patch.cwd = reply.cwd;
      const pending = typeof reply?.pending === "string" ? reply.pending.trim() : "";
      if (pending) Object.assign(patch, { draft: pending, pending });
      state = { ...state, ...patch };
      patchEntry(id, {
        running: false,
        steps: Array.isArray(reply?.steps) ? reply.steps.map(normalizeStep) : [],
        error: typeof reply?.error === "string" ? reply.error : "",
      });
    } catch (e) {
      if (mine !== gen) return;
      const message = timedOut ? "The request timed out." : (e?.message || "Request failed.");
      state = { ...state, busy: false, ...retry };
      patchEntry(id, { running: false, error: message });
    } finally {
      if (mine === gen) { clearTimeout(timer); timer = null; controller = null; retry = null; }
    }
  }

  return {
    get: () => state,
    subscribe(fn) { listeners.add(fn); return () => listeners.delete(fn); },
    setDraft(draft) {
      if (state.busy) return;
      // Do not leave a sticky command mode behind when replacing a proposal.
      const original = state.pending || state.history[state.histPos];
      const sameCommand = original && draft.trim().split(/\s+/)[0] === original.split(/\s+/)[0];
      const keep = sameCommand && (draft === original || !looksLikeProse(draft.trim()));
      set({ draft, pending: keep ? state.pending : "", histPos: keep ? state.histPos : -1 });
    },
    submit() { return run(typedRequest(state)); },
    submitVoice(text) { return run({ mode: "natural", text: text.trim() }, true); },
    // Up/down through the commands run in this sheet (direct mode only).
    recall(dir) {
      if (state.busy || state.history.length === 0) return;
      let pos = state.histPos;
      if (dir < 0) pos = pos < 0 ? state.history.length - 1 : Math.max(0, pos - 1);
      else if (pos < 0) return;
      else pos += 1;
      const command = state.history[pos];
      set({ histPos: command ? pos : -1, draft: command || "", pending: "" });
    },
    stop() {
      if (!state.busy) return;
      const last = state.entries[state.entries.length - 1];
      state = { ...state, busy: false, ...retry };
      abort();
      patchEntry(last.id, { running: false, error: "Stopped." });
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
