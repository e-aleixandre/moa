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

test("Enter sends unprefixed commands to the model, a held (repeating) Enter does not", async () => {
  mount();
  act(() => q.setDraft("ls"));
  const field = byClass(root, "field-input")[0];
  expect(Object.keys(field.listeners).some((t) => t.toLowerCase() === "keydown")).toBe(true);
  key(field, { key: "Enter", repeat: true });
  expect(calls).toHaveLength(0);
  await act(async () => { key(field, { key: "Enter", repeat: false }); });
  expect(calls).toEqual([{ cwd: "", mode: "natural", text: "ls" }]);
});

test("Stop aborts the only request without turning the clicked button into Run", () => {
  q = createQuickShell({ post: (body, signal) => {
    calls.push({ body, signal });
    return new Promise((_, reject) => signal.addEventListener("abort", () => reject(new Error("aborted"))));
  } });
  mount();
  const form = byClass(root, "qs-form")[0];
  act(() => q.setDraft("! sleep 3"));
  act(() => form.dispatch("submit"));
  const stop = byClass(form, "qs-go")[0];
  expect(stop.getAttribute("aria-label")).toBe("Stop");
  act(() => stop.dispatch("click"));

  // Mini DOM has no default click action. Chromium submits if this node becomes Run.
  const run = byClass(form, "qs-go")[0];
  expect(run === stop).toBe(false);
  expect(run.getAttribute("type")).toBe("submit");
  expect(calls).toHaveLength(1);
  expect(calls[0].signal.aborted).toBe(true);
  expect(val(byClass(form, "field-input")[0])).toBe("! sleep 3");
});

test("Shift+Enter does not run", () => {
  mount();
  act(() => q.setDraft("ls"));
  key(byClass(root, "field-input")[0], { key: "Enter", shiftKey: true });
  expect(calls).toHaveLength(0);
});

test("one prompt, no segmented modes, and touch never focuses the textarea, even on a proposal", async () => {
  const original = globalThis.matchMedia;
  const focus = mock(() => {});
  const create = document.createElementNS;
  document.createElementNS = (...args) => Object.assign(create(...args), { focus });
  globalThis.matchMedia = (query) => ({ matches: !query.includes("fine") });
  try {
    q = createQuickShell({ post: async () => ({ pending: "mkdir foo" }) });
    mount();
    await act(() => voiceOptions.onTranscript("create foo"));
    const fields = byClass(root, "field-input");
    expect(fields).toHaveLength(1);
    expect(fields[0].getAttribute("placeholder")).toBe("Ask or !command");
    expect(fields[0].getAttribute("autofocus")).toBeNull();
    expect(focus).not.toHaveBeenCalled();
    expect(byClass(root, "field-leading")[0].textContent).toBe("$");
    expect(byClass(root, "segmented-item")).toHaveLength(0);
    expect(root.textContent).not.toMatch(/Command|Ask/);
    expect(byClass(root, "qs-go")[0].textContent).toBe("Run");
  } finally { globalThis.matchMedia = original; }
});

test("mic submits natural automatically, Run appends a direct command to the same log", async () => {
  q = createQuickShell({ post: async (body) => {
    calls.push(body);
    return { steps: [{ command: body.mode === "natural" ? "free -h" : body.text, stdout: body.text === "ls" ? "dev" : "Mem: 10G", exitCode: 0 }] };
  } });
  mount();
  await act(() => voiceOptions.onTranscript("!ls"));
  expect(calls).toEqual([{ cwd: "", mode: "natural", text: "!ls" }]);
  const log = byClass(root, "qs-log")[0];
  act(() => q.setDraft("!ls"));
  await act(async () => byClass(root, "qs-form")[0].dispatch("submit"));
  expect(calls[1]).toEqual({ cwd: "", mode: "command", text: "ls" });
  expect(byClass(log, "qs-cmd").map((el) => el.textContent)).toEqual(["~ $ free -h", "~ $ ls"]);
  expect(byClass(log, "qs-out").map((el) => el.textContent)).toEqual(["Mem: 10G", "dev"]);
  expect(log.textContent).not.toContain("exit 0");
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
  act(() => q.setDraft("tidy"));
  await act(() => q.submit());
  const field = byClass(root, "field-input")[0];
  expect(field.nodeName).toBe("textarea");
  expect(val(field)).toBe("! ls\nrm x");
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
  q.setDraft("! uniq-cmd");
  await act(() => q.submit());
  expect(root.textContent.split("uniq-cmd").length - 1).toBe(1);
});

test("the next Enter confirms an editable pending command, never the natural request", async () => {
  q = createQuickShell({ post: async (body) => {
    calls.push(body);
    return body.mode === "natural" ? { steps: [], pending: "mkdir foo" } : { steps: [] };
  } });
  mount();
  await act(() => voiceOptions.onTranscript("create foo"));
  const field = byClass(root, "field-input")[0];
  await act(async () => { key(field, { key: "Enter", repeat: true }); });
  expect(val(field)).toBe("! mkdir foo");
  expect(calls).toHaveLength(1);
  act(() => q.setDraft("! mkdir bar"));
  await act(async () => { key(field, { key: "Enter" }); });
  expect(calls[1]).toEqual({ mode: "command", cwd: "", text: "mkdir bar" });
});

test("Run is disabled and Enter does nothing for a lone !", async () => {
  mount();
  act(() => q.setDraft(" !  "));
  expect(byClass(root, "qs-go")[0].getAttribute("disabled")).not.toBeNull();
  await act(async () => key(byClass(root, "field-input")[0], { key: "Enter" }));
  expect(calls).toHaveLength(0);
});

test("up/down recall direct commands with their visible ! prefix", async () => {
  mount();
  const field = byClass(root, "field-input")[0];
  for (const draft of ["!ls -la", "! git status"]) {
    act(() => q.setDraft(draft));
    await act(async () => key(field, { key: "Enter" }));
  }
  act(() => key(field, { key: "ArrowUp" }));
  expect(val(field)).toBe("! git status");
  act(() => key(field, { key: "ArrowUp" }));
  expect(val(field)).toBe("! ls -la");
  act(() => key(field, { key: "ArrowDown" }));
  expect(val(field)).toBe("! git status");
});

test("a running step paints its command at once, then its output, then the next command", async () => {
  let h; let finish;
  q = createQuickShell({ post: (_b, _s, handlers) => { h = handlers; return new Promise((r) => { finish = r; }); } });
  mount();
  act(() => q.setDraft("list things"));
  await act(async () => { q.submit(); });
  act(() => h.onStepStart({ command: "ls -la" }));
  expect(byClass(root, "qs-running")).toHaveLength(1);
  expect(byClass(root, "qs-cmd")[0].textContent).toContain("ls -la");
  expect(byClass(root, "qs-out")).toHaveLength(0);

  act(() => {
    h.onStepEnd({ command: "ls -la", stdout: "file-a\n", stderr: "", exitCode: 0 });
    h.onStepStart({ command: "pwd" });
  });
  expect(byClass(root, "qs-out")[0].textContent).toBe("file-a\n");
  expect(byClass(root, "qs-running")).toHaveLength(1);
  expect(byClass(root, "qs-cmd").map((n) => n.textContent).join("|")).toContain("pwd");

  await act(async () => { finish({ cwd: "", steps: [{ command: "ls -la", stdout: "file-a\n", stderr: "", exitCode: 0 }], pending: "mkdir x" }); });
  expect(byClass(root, "qs-running")).toHaveLength(0);
  expect(val(byClass(root, "field-input")[0])).toBe("! mkdir x");
});

test("Reset mid-stream aborts the request and leaves no running step", async () => {
  let signal; let h;
  q = createQuickShell({ post: (_b, s, handlers) => { signal = s; h = handlers; return new Promise(() => {}); } });
  mount();
  act(() => q.setDraft("slow"));
  await act(async () => { q.submit(); });
  act(() => h.onStepStart({ command: "sleep 9" }));
  expect(byClass(root, "qs-running")).toHaveLength(1);
  act(() => q.reset());
  expect(signal.aborted).toBe(true);
  expect(byClass(root, "qs-running")).toHaveLength(0);
});
