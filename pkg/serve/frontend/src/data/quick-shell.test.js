import { expect, test } from "bun:test";
import {
  ENTRY_LIMIT, HISTORY_LIMIT, createQuickShell, cwdLabel, postQuickShell,
} from "./quick-shell.js";

const step = (o = {}) => ({ command: "pwd", stdout: "/tmp\n", stderr: "", exitCode: 0, ...o });

function shell(reply, opts) {
  const calls = [];
  const post = async (body, signal) => {
    calls.push({ body, signal });
    return typeof reply === "function" ? reply(body, signal) : reply;
  };
  const q = createQuickShell({ post, ...opts });
  return { q, calls };
}
const type = (q, text, mode) => { if (mode) q.setMode(mode); q.setDraft(text); };

test("a fresh sheet is home, empty, in direct mode", () => {
  const { q } = shell({});
  expect(q.get()).toMatchObject({ cwd: "", mode: "command", entries: [], history: [], busy: false });
  expect(cwdLabel("")).toBe("~");
  expect(cwdLabel("/srv")).toBe("/srv");
});

test("a direct command posts cwd/mode/text and shows steps and the new cwd", async () => {
  const { q, calls } = shell({ cwd: "/tmp", steps: [step({ stderr: "w", exitCode: 2, timedOut: true, truncated: true })] });
  type(q, "cd /tmp && pwd");
  await q.submit();
  expect(calls[0].body).toEqual({ cwd: "", mode: "command", text: "cd /tmp && pwd" });
  const s = q.get();
  expect(s.cwd).toBe("/tmp");
  expect(s.busy).toBe(false);
  expect(s.drafts.command).toBe("");
  expect(s.entries[0].steps[0]).toEqual({ command: "pwd", stdout: "/tmp\n", stderr: "w", exitCode: 2, timedOut: true, truncated: true });
  type(q, "ls");
  await q.submit();
  expect(calls[1].body.cwd).toBe("/tmp");
});

test("natural mode sends the text and shows several steps", async () => {
  const { q, calls } = shell({ cwd: "", steps: [step(), step({ command: "ls" })] });
  type(q, "what is here", "natural");
  await q.submit();
  expect(calls[0].body).toEqual({ cwd: "", mode: "natural", text: "what is here" });
  expect(q.get().entries[0].steps).toHaveLength(2);
  expect(q.get().history).toEqual([]);
});

test("an error is shown even when steps came back", async () => {
  const { q } = shell({ cwd: "", steps: [step()], error: "step limit reached" });
  type(q, "x");
  await q.submit();
  const e = q.get().entries[0];
  expect(e.steps).toHaveLength(1);
  expect(e.error).toBe("step limit reached");
});

test("a failed request keeps the text for a retry", async () => {
  const { q } = shell(() => { throw new Error("boom"); });
  type(q, "ls");
  await q.submit();
  expect(q.get().entries[0].error).toBe("boom");
  expect(q.get().drafts.command).toBe("ls");
  expect(q.get().busy).toBe(false);
});

test("postQuickShell keeps steps of a refused request and surfaces plain errors", async () => {
  const real = globalThis.fetch;
  try {
    globalThis.fetch = async () => new Response(JSON.stringify({ cwd: "", steps: [step()], error: "denied" }), { status: 403 });
    expect((await postQuickShell({}, undefined))).toMatchObject({ error: "denied", steps: [{ command: "pwd" }] });
    globalThis.fetch = async () => new Response(JSON.stringify({ error: "nope" }), { status: 400 });
    await expect(postQuickShell({}, undefined)).rejects.toThrow("nope");
    globalThis.fetch = async (_p, o) => { expect(o.headers["X-Moa-Request"]).toBe("1"); return new Response("{}"); };
    await postQuickShell({}, undefined);
  } finally { globalThis.fetch = real; }
});

test("pending fills the direct field, and only the next explicit submit runs it", async () => {
  const { q, calls } = shell({ cwd: "", steps: [], pending: "rm -rf build" });
  type(q, "clean up", "natural");
  await q.submit();
  const s = q.get();
  expect(calls).toHaveLength(1);
  expect(s.mode).toBe("command");
  expect(s.drafts.command).toBe("rm -rf build");
  expect(s.note).toContain("Review");
  await q.submit();
  expect(calls).toHaveLength(2);
  expect(calls[1].body).toEqual({ cwd: "", mode: "command", text: "rm -rf build" });
});

test("a multi-line pending command says so", async () => {
  const { q } = shell({ cwd: "", steps: [], pending: "ls\nrm x" });
  type(q, "go", "natural");
  await q.submit();
  expect(q.get().note).toContain("2 lines");
  expect(q.get().drafts.command).toBe("ls\nrm x");
});

test("a transcript always goes to Ask, never runs and never touches the direct field", async () => {
  const { q, calls } = shell({});
  type(q, "git status");
  q.insertTranscript(" list the files ");
  q.insertTranscript("please");
  const s = q.get();
  expect(s.mode).toBe("natural");
  expect(s.drafts.natural).toBe("list the files please");
  expect(s.drafts.command).toBe("git status");
  expect(calls).toHaveLength(0);
  q.insertTranscript("   ");
  expect(q.get().drafts.natural).toBe("list the files please");
});

test("history is short, skips repeats and recalls with up/down in direct mode", async () => {
  const { q } = shell({ cwd: "", steps: [] });
  for (let i = 0; i < HISTORY_LIMIT + 5; i++) { type(q, `c${i}`); await q.submit(); }
  type(q, `c${HISTORY_LIMIT + 4}`); await q.submit();
  const h = q.get().history;
  expect(h).toHaveLength(HISTORY_LIMIT);
  expect(h[h.length - 1]).toBe(`c${HISTORY_LIMIT + 4}`);
  q.recall(-1);
  expect(q.get().drafts.command).toBe(h[h.length - 1]);
  q.recall(-1);
  expect(q.get().drafts.command).toBe(h[h.length - 2]);
  q.recall(1); q.recall(1);
  expect(q.get().drafts.command).toBe("");
  q.setMode("natural"); q.recall(-1);
  expect(q.get().drafts.natural).toBe("");
});

test("the transcript is bounded", async () => {
  const { q } = shell({ cwd: "", steps: [] });
  for (let i = 0; i < ENTRY_LIMIT + 5; i++) { type(q, `c${i}`); await q.submit(); }
  const e = q.get().entries;
  expect(e).toHaveLength(ENTRY_LIMIT);
  expect(e[e.length - 1].text).toBe(`c${ENTRY_LIMIT + 4}`);
});

test("reset clears cwd, output, drafts and history", async () => {
  const { q } = shell({ cwd: "/tmp", steps: [step()] });
  type(q, "cd /tmp"); await q.submit();
  type(q, "draft");
  q.reset();
  expect(q.get()).toMatchObject({ cwd: "", entries: [], history: [], drafts: { command: "", natural: "" }, mode: "command" });
});

test("close aborts the request in flight and ignores its late answer", async () => {
  let release; let signal;
  const { q } = shell((_b, s) => { signal = s; return new Promise((r) => { release = r; }); });
  type(q, "sleep 9");
  const run = q.submit();
  expect(q.get().busy).toBe(true);
  q.close();
  expect(signal.aborted).toBe(true);
  release({ cwd: "/late", steps: [step()] });
  await run;
  expect(q.get()).toMatchObject({ cwd: "", entries: [], busy: false });
});

test("a request that never answers times out with a message and gives the text back", async () => {
  const { q } = shell((_b, s) => new Promise((_r, rej) => s.addEventListener("abort", () => rej(new Error("aborted")))), { timeoutMs: 10 });
  type(q, "hang");
  await q.submit();
  expect(q.get().entries[0].error).toBe("The request timed out.");
  expect(q.get().drafts.command).toBe("hang");
});

test("stop abandons the request and returns the text", async () => {
  const { q } = shell((_b, s) => new Promise((_r, rej) => s.addEventListener("abort", () => rej(new Error("aborted")))));
  type(q, "sleep 9");
  const run = q.submit();
  q.stop();
  await run;
  expect(q.get()).toMatchObject({ busy: false });
  expect(q.get().drafts.command).toBe("sleep 9");
  expect(q.get().entries[0].error).toBe("Stopped.");
});

test("empty text and a second submit while busy do nothing", async () => {
  const { q, calls } = shell(() => new Promise(() => {}));
  await q.submit();
  type(q, "a"); q.submit(); q.setDraft("b"); await q.submit();
  expect(calls).toHaveLength(1);
  q.close();
});

test("opening again after dismissal starts with no transcript, draft or history", async () => {
  const { openQuickShell, closeQuickShell, isQuickShellOpen, quickShell } = await import("./quick-shell.js");
  try {
    openQuickShell();
    expect(isQuickShellOpen()).toBe(true);
    quickShell.insertTranscript("list my files");
    closeQuickShell();
    expect(isQuickShellOpen()).toBe(false);
    openQuickShell();
    expect(quickShell.get()).toMatchObject({ cwd: "", entries: [], history: [], drafts: { command: "", natural: "" } });
  } finally { closeQuickShell(); }
});
