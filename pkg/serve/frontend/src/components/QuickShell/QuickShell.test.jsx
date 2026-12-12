import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";

const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);

let voiceOptions;
// bun keeps mock.module for the whole process: spread the real exports.
const realGesture = await import("../../hooks/useVoiceGesture.js");
const realCan = await import("../../hooks/useCanTranscribe.js");
mock.module("../../hooks/useVoiceGesture.js", () => ({
  ...realGesture,
  useVoiceGesture: (options) => {
    voiceOptions = options;
    return { handlers: {}, recording: false, transcribing: false, supported: true, cancel() {} };
  },
}));
let canTranscribe = true;
mock.module("../../hooks/useCanTranscribe.js", () => ({ ...realCan, useCanTranscribe: () => canTranscribe }));

const { QuickShellPanel } = await import("./QuickShell.jsx?real-hooks");
const { createQuickShell } = await import("../../data/quick-shell.js");

const all = (n, pred, out = []) => { for (const c of n.childNodes || []) { if (c.nodeType === 1 && pred(c)) out.push(c); all(c, pred, out); } return out; };
const byClass = (r, c) => all(r, (n) => n.className.split(/\s+/).includes(c));
// The mini-dom may hold a value as property or attribute depending on load order.
const val = (el) => el.value ?? el.attributes.value;
const key = (el, init) => Object.entries(el.listeners).filter(([t]) => t.toLowerCase() === "keydown")
  .forEach(([type, fns]) => fns.forEach((fn) => fn.call(el, { type, target: el, currentTarget: el, preventDefault() {}, ...init })));

let restore; let root; let calls; let q;
beforeEach(() => {
  restore = installMiniDom();
  root = document.createElement("div");
  calls = [];
  canTranscribe = true;
  q = createQuickShell({ post: async (b) => { calls.push(b); return { cwd: "", steps: [] }; } });
});
afterEach(() => { act(() => render(null, root)); restore(); });
const mount = () => act(() => render(h(QuickShellPanel, { controller: q }), root));

test("Enter runs, a held (repeating) Enter does not", async () => {
  mount();
  act(() => q.setDraft("ls"));
  const field = byClass(root, "field-input")[0];
  expect(Object.keys(field.listeners).some((t) => t.toLowerCase() === "keydown")).toBe(true);
  key(field, { key: "Enter", repeat: true });
  expect(calls).toHaveLength(0);
  await act(async () => { key(field, { key: "Enter", repeat: false }); });
  expect(calls).toEqual([{ cwd: "", mode: "command", text: "ls" }]);
});

test("Shift+Enter does not run", () => {
  mount();
  act(() => q.setDraft("ls"));
  key(byClass(root, "field-input")[0], { key: "Enter", shiftKey: true });
  expect(calls).toHaveLength(0);
});

test("a dictated transcript switches to Ask, fills it and does not run", () => {
  mount();
  act(() => q.setDraft("git status"));
  act(() => voiceOptions.onTranscript("show the log"));
  expect(q.get().mode).toBe("natural");
  expect(val(byClass(root, "field-input")[0])).toBe("show the log");
  expect(calls).toHaveLength(0);
});

test("the mic is offered only when transcription is available", () => {
  mount();
  expect(byClass(root, "zl-mic")).toHaveLength(1);
  act(() => render(null, root));
  canTranscribe = false;
  mount();
  expect(byClass(root, "zl-mic")).toHaveLength(0);
});

test("a proposed multi-line command is fully visible in an editable field and its note says so", async () => {
  q = createQuickShell({ post: async () => ({ cwd: "", steps: [], pending: "ls\nrm x" }) });
  mount();
  act(() => { q.setMode("natural"); q.setDraft("tidy"); });
  await act(() => q.submit());
  const field = byClass(root, "field-input")[0];
  expect(field.nodeName).toBe("textarea");
  expect(val(field)).toBe("ls\nrm x");
  expect(field.getAttribute("rows")).toBe("2");
  expect(byClass(root, "qs-note")[0].textContent).toContain("2 lines");
});

test("output shows cwd, command, stdout, stderr, exit code, timed out and truncated", async () => {
  q = createQuickShell({ post: async () => ({ cwd: "/srv", steps: [{ command: "make", stdout: "OUT", stderr: "ERR", exitCode: 3, timedOut: true, truncated: true }], error: "limit" }) });
  mount();
  q.setDraft("make");
  await act(() => q.submit());
  const text = root.textContent;
  for (const s of ["make", "OUT", "ERR", "exit 3", "timed out", "output truncated", "limit", "/srv"]) expect(text).toContain(s);
  expect(byClass(root, "qs-cwd")[0].textContent).toBe("/srv");
});

test("reset returns to home with an empty transcript", async () => {
  q = createQuickShell({ post: async () => ({ cwd: "/srv", steps: [] }) });
  mount();
  q.setDraft("cd /srv");
  await act(() => q.submit());
  act(() => byClass(root, "qs-reset")[0].dispatch("click"));
  expect(byClass(root, "qs-cwd")[0].textContent).toBe("~");
  expect(byClass(root, "qs-entry")).toHaveLength(0);
});

test("in direct mode the command is printed once, by its step", async () => {
  q = createQuickShell({ post: async () => ({ cwd: "", steps: [{ command: "uniq-cmd", stdout: "", stderr: "", exitCode: 0 }] }) });
  mount();
  q.setDraft("uniq-cmd");
  await act(() => q.submit());
  expect(root.textContent.split("uniq-cmd").length - 1).toBe(1);
});

test("the next Enter confirms an editable pending command, never the natural request", async () => {
  q = createQuickShell({ post: async (body) => {
    calls.push(body);
    return body.mode === "natural" ? { steps: [], pending: "mkdir foo" } : { steps: [] };
  } });
  mount();
  act(() => q.insertTranscript("create foo"));
  const field = byClass(root, "field-input")[0];
  await act(async () => { key(field, { key: "Enter" }); });
  expect(val(field)).toBe("mkdir foo");
  expect(calls).toHaveLength(1);
  act(() => q.setDraft("mkdir bar"));
  await act(async () => { key(field, { key: "Enter" }); });
  expect(calls[1]).toEqual({ mode: "command", cwd: "", text: "mkdir bar" });
});
