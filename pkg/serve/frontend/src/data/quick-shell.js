// quick-shell.js — controller for the Quick terminal sheet. Everything the
// sheet shows (cwd, transcript, drafts, history) lives in memory here and dies
// with the sheet: closing it aborts any request in flight and forgets the lot.
// The sheet never runs anything it did not get from the user's own Run/Enter:
// a command the server proposes (`pending`) and a voice transcript only fill a
// field.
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

function initial() {
  return {
    cwd: "", mode: "command", drafts: { command: "", natural: "" },
    entries: [], busy: false, history: [], histPos: -1,
    note: "", focusSeq: 0,
  };
}

export function createQuickShell({ post = postQuickShell, timeoutMs = REQUEST_TIMEOUT_MS } = {}) {
  let state = initial();
  let controller = null;
  let timer = null;
  let gen = 0;
  let nextId = 1;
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
  };

  async function submit() {
    const mode = state.mode;
    const text = state.drafts[mode].trim();
    if (!text || state.busy) return;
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
      busy: true, note: "", history, histPos: -1,
      drafts: { ...state.drafts, [mode]: "" },
      entries: [...state.entries, { id, mode, text, cwd: state.cwd, steps: [], error: "", running: true }].slice(-ENTRY_LIMIT),
    });
    try {
      const reply = await post({ cwd: state.cwd, mode, text }, signal);
      if (mine !== gen) return;
      const patch = { busy: false };
      if (typeof reply?.cwd === "string") patch.cwd = reply.cwd;
      const pending = typeof reply?.pending === "string" ? reply.pending.trim() : "";
      if (pending) {
        patch.mode = "command";
        patch.drafts = { ...state.drafts, command: pending };
        const lines = pending.split("\n").length;
        patch.note = lines > 1
          ? `This command has ${lines} lines. Read all of them, then press Run.`
          : "Review the command, then press Run.";
        patch.focusSeq = state.focusSeq + 1;
      }
      state = { ...state, ...patch };
      patchEntry(id, {
        running: false,
        steps: Array.isArray(reply?.steps) ? reply.steps.map(normalizeStep) : [],
        error: typeof reply?.error === "string" ? reply.error : "",
      });
    } catch (e) {
      if (mine !== gen) return;
      const message = timedOut ? "The request timed out." : (e?.message || "Request failed.");
      // Give the text back so a failed attempt can be retried without retyping.
      const drafts = state.drafts[mode] ? state.drafts : { ...state.drafts, [mode]: text };
      state = { ...state, busy: false, drafts };
      patchEntry(id, { running: false, error: message });
    } finally {
      if (mine === gen) { clearTimeout(timer); timer = null; controller = null; }
    }
  }

  return {
    get: () => state,
    subscribe(fn) { listeners.add(fn); return () => listeners.delete(fn); },
    setMode(mode) { if (mode === "command" || mode === "natural") set({ mode, note: "", histPos: -1 }); },
    setDraft(text) { set({ drafts: { ...state.drafts, [state.mode]: text }, histPos: -1 }); },
    // A transcript always lands in the Ask field, whatever mode the sheet was
    // in, and never submits: speech is never taken for a literal command.
    insertTranscript(text) {
      const t = String(text || "").trim();
      if (!t) return;
      const cur = state.drafts.natural;
      const sep = cur && !/\s$/.test(cur) ? " " : "";
      set({ mode: "natural", note: "", drafts: { ...state.drafts, natural: cur + sep + t }, focusSeq: state.focusSeq + 1 });
    },
    // Up/down through the commands run in this sheet (direct mode only).
    recall(dir) {
      if (state.mode !== "command" || state.history.length === 0) return;
      let pos = state.histPos;
      if (dir < 0) pos = pos < 0 ? state.history.length - 1 : Math.max(0, pos - 1);
      else if (pos < 0) return;
      else pos += 1;
      if (pos >= state.history.length) {
        set({ histPos: -1, drafts: { ...state.drafts, command: "" } });
        return;
      }
      set({ histPos: pos, drafts: { ...state.drafts, command: state.history[pos] } });
    },
    submit,
    // Stop: abandon the request in flight and give the text back.
    stop() {
      if (!state.busy) return;
      const last = state.entries[state.entries.length - 1];
      abort();
      const drafts = last && !state.drafts[last.mode]
        ? { ...state.drafts, [last.mode]: last.text } : state.drafts;
      state = { ...state, busy: false, drafts };
      if (last) patchEntry(last.id, { running: false, error: "Stopped." });
      else emit();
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
