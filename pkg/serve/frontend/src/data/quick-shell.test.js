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
const type = (q, text) => q.setDraft(text);

test("a fresh sheet is home with one empty prompt", () => {
  const { q } = shell({});
  expect(q.get()).toMatchObject({ cwd: "", draft: "", entries: [], history: [], busy: false });
  expect(cwdLabel("")).toBe("~");
  expect(cwdLabel("/srv")).toBe("/srv");
});

test("a direct command posts cwd/mode/text and shows steps and the new cwd", async () => {
  const { q, calls } = shell({ cwd: "/tmp", steps: [step({ stderr: "w", exitCode: 2, timedOut: true, truncated: true })] });
  type(q, "! cd /tmp && pwd");
  await q.submit();
  expect(calls[0].body).toEqual({ cwd: "", mode: "command", text: "cd /tmp && pwd" });
  const s = q.get();
  expect(s.cwd).toBe("/tmp");
  expect(s.busy).toBe(false);
  expect(s.draft).toBe("");
  expect(s.entries[0].steps[0]).toEqual({ command: "pwd", stdout: "/tmp\n", stderr: "w", exitCode: 2, timedOut: true, truncated: true });
  type(q, "!ls");
  await q.submit();
  expect(calls[1].body.cwd).toBe("/tmp");
});

test("natural mode sends the text and shows several steps", async () => {
  const { q, calls } = shell({ cwd: "", steps: [step(), step({ command: "ls" })] });
  type(q, "what is here");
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
  type(q, "!ls");
  await q.submit();
  expect(q.get().entries[0].error).toBe("boom");
  expect(q.get().draft).toBe("!ls");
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
  type(q, "clean up");
  await q.submit();
  const s = q.get();
  expect(calls).toHaveLength(1);
  expect(s.pending).toBe("rm -rf build");
  expect(s.draft).toBe("! rm -rf build");

  await q.submit();
  expect(calls).toHaveLength(2);
  expect(calls[1].body).toEqual({
    cwd: "", mode: "command", text: "rm -rf build", originalRequest: "clean up",
    history: [{ request: "clean up", steps: [] }],
  });
});

test("preserve all lines of a pending proposal", async () => {
  const { q } = shell({ cwd: "", steps: [], pending: "ls\nrm x" });
  type(q, "do this");
  await q.submit();
  expect(q.get().pending).toBe("ls\nrm x");
  expect(q.get().draft).toBe("! ls\nrm x");
});

test("dictation always submits independently as natural, even literal-looking speech", async () => {
  const { q, calls } = shell({ steps: [step()] });
  type(q, "git status");
  for (const text of ["ls", "!ls", "!", "mkdir foo", "$ rm tmp", "show files"]) {
    await q.submitVoice(` ${text} `);
    expect(calls.at(-1).body).toMatchObject({ mode: "natural", cwd: "", text });
  }
  await q.submitVoice("  ");
  expect(calls).toHaveLength(6);
  expect(q.get()).toMatchObject({ draft: "git status", history: [] });
});

test("a failed or cancelled voice request cannot turn speech into a command", async () => {
  const { q, calls } = shell(() => { throw new Error("offline"); });
  await q.submitVoice("!rm foo");
  await q.submit();
  expect(calls).toHaveLength(1);
  expect(q.get().draft).toBe("");
  const slow = shell((_body, signal) => new Promise((_res, reject) => signal.addEventListener("abort", reject)));
  const request = slow.q.submitVoice("!rm foo");
  slow.q.stop();
  await request;
  expect(slow.q.get().draft).toBe("");
});

test("typed input without ! always goes to the model, including former prefixes", async () => {
  const { q, calls } = shell({});
  for (const text of ["cuánta RAM queda", "ls -la", "git status", "./custom -v", "ls | wc -l", "$ rm tmp", "? git status"]) {
    type(q, `  ${text}  `); await q.submit();
    expect(calls.at(-1).body).toMatchObject({ mode: "natural", cwd: "", text });
  }
  expect(q.get().history).toEqual([]);
});

test("only the first typed ! and following whitespace are removed", async () => {
  const { q, calls } = shell({});
  for (const [draft, text] of [
    ["!ls -la", "ls -la"], ["! ls -la", "ls -la"], ["  !   git status  ", "git status"],
    ["!foo", "foo"], ["!!foo", "!foo"], ["! !foo", "!foo"], ["! foo  bar?", "foo  bar?"],
  ]) {
    type(q, draft); await q.submit();
    expect(calls.at(-1).body).toEqual({ mode: "command", cwd: "", text });
  }
});

test("a typed ! without a command does nothing", async () => {
  const { q, calls } = shell({});
  for (const draft of ["!", "  !  ", "!\n\t"]) {
    type(q, draft); await q.submit();
    expect(q.get().draft).toBe(draft);
  }
  expect(calls).toHaveLength(0);
  expect(q.get()).toMatchObject({ entries: [], history: [] });
});

test("editing a proposal uses only the visible prefix, even when replacing the executable", async () => {
  const { q, calls } = shell({ pending: "mkdir foo" });
  await q.submitVoice("create foo");
  expect(q.get().draft).toBe("! mkdir foo");
  type(q, "! touch bar"); await q.submit();
  expect(calls[1].body).toEqual({ mode: "command", cwd: "", text: "touch bar" });
  type(q, "mkdir foo");
  expect(q.get().pending).toBe("");
  await q.submit();
  expect(calls[2].body).toMatchObject({ mode: "natural", text: "mkdir foo" });
});

test("history keeps the literal prefix and removing it returns to natural", async () => {
  const { q, calls } = shell({});
  type(q, "!ls"); await q.submit();
  type(q, "!!foo"); await q.submit();
  expect(q.get().history).toEqual(["! ls", "! !foo"]);
  q.recall(-1); await q.submit();
  expect(calls[2].body).toMatchObject({ mode: "command", text: "!foo" });
  q.recall(-1); q.recall(-1);
  expect(q.get().draft).toBe("! ls");
  type(q, "ls"); await q.submit();
  expect(calls[3].body).toMatchObject({ mode: "natural", text: "ls" });
});

test("history is short, skips repeats and recalls with up/down in direct mode", async () => {
  const { q } = shell({ cwd: "", steps: [] });
  for (let i = 0; i < HISTORY_LIMIT + 5; i++) { type(q, `!echo c${i}`); await q.submit(); }
  type(q, `! echo c${HISTORY_LIMIT + 4}`); await q.submit();
  const h = q.get().history;
  expect(h).toHaveLength(HISTORY_LIMIT);
  expect(h[h.length - 1]).toBe(`! echo c${HISTORY_LIMIT + 4}`);
  q.recall(-1);
  expect(q.get().draft).toBe(h[h.length - 1]);
  q.recall(-1);
  expect(q.get().draft).toBe(h[h.length - 2]);
  q.recall(1); q.recall(1);
  expect(q.get().draft).toBe("");
});

test("the transcript is bounded", async () => {
  const { q } = shell({ cwd: "", steps: [] });
  for (let i = 0; i < ENTRY_LIMIT + 5; i++) { type(q, `echo c${i}`); await q.submit(); }
  const e = q.get().entries;
  expect(e).toHaveLength(ENTRY_LIMIT);
  expect(e[e.length - 1].text).toBe(`echo c${ENTRY_LIMIT + 4}`);
});

test("reset clears cwd, output, drafts and history", async () => {
  const { q } = shell({ cwd: "/tmp", steps: [step()] });
  type(q, "! cd /tmp"); await q.submit();
  type(q, "draft");
  q.reset();
  expect(q.get()).toMatchObject({ cwd: "", entries: [], history: [], draft: "", pending: "" });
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
  expect(q.get().draft).toBe("hang");
});

test("stop abandons the request and returns the text", async () => {
  const { q } = shell((_b, s) => new Promise((_r, rej) => s.addEventListener("abort", () => rej(new Error("aborted")))));
  type(q, "sleep 9");
  const run = q.submit();
  q.stop();
  await run;
  expect(q.get()).toMatchObject({ busy: false });
  expect(q.get().draft).toBe("sleep 9");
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
    quickShell.setDraft("list my files");
    closeQuickShell();
    expect(isQuickShellOpen()).toBe(false);
    openQuickShell();
    expect(quickShell.get()).toMatchObject({ cwd: "", entries: [], history: [], draft: "", pending: "" });
  } finally { closeQuickShell(); }
});

test("a failed voice proposal keeps the original request but needs another Run for the correction", async () => {
  const request = "create Ano in Dev";
  const replies = [
    { pending: "mkdir ~/Dev/Ano" },
    { steps: [step({ command: "mkdir ~/Dev/Ano", stdout: "", stderr: "not found", exitCode: 1 }),
      step({ command: "ls", stdout: "dev" })], pending: "mkdir ~/dev/Ano" },
    { steps: [step({ command: "mkdir ~/dev/Ano", stdout: "" })] },
  ];
  const { q, calls } = shell(() => replies.shift());
  await q.submitVoice(request);
  await q.submit();
  expect(calls).toHaveLength(2);
  expect(calls[1].body.originalRequest).toBe(request);
  expect(q.get().draft).toBe("! mkdir ~/dev/Ano");
  await q.submit();
  expect(calls[2].body.originalRequest).toBe(request);
  expect(calls[2].body.history.at(-1).steps).toEqual([
    { command: "mkdir ~/Dev/Ano", stdout: "", stderr: "not found", exitCode: 1, truncated: false },
    { command: "ls", stdout: "dev", stderr: "", exitCode: 0, truncated: false },
  ]);
  q.recall(-1);
  await q.submit();
  expect(calls[3].body).toEqual({ cwd: "", mode: "command", text: "mkdir ~/dev/Ano" });
});

test("natural follow-ups include only recent, bounded scrollback until reset or close", async () => {
  const long = "x".repeat(8192);
  const { q, calls } = shell({ steps: [step(), step(), step({ command: "ls", stdout: long, stderr: long, exitCode: 1 })] });
  for (let i = 0; i < 8; i++) await q.submitVoice(`request ${i}`);
  type(q, "what failed?"); await q.submit();
  const history = calls.at(-1).body.history;
  expect(history.map((e) => e.request)).toEqual([2, 3, 4, 5, 6, 7].map((i) => `request ${i}`));
  expect(history[5].steps).toHaveLength(2);
  expect(history[5].steps[1]).toEqual({ command: "ls", stdout: long.slice(0, 512), stderr: long.slice(0, 512), exitCode: 1, truncated: false });
  expect(q.get().entries[0].steps[2].stdout).toBe(long);
  for (const clear of [q.reset, q.close]) {
    clear();
    await q.submitVoice("again");
    expect(calls.at(-1).body).toEqual({ cwd: "", mode: "natural", text: "again" });
  }
});

test("manual failures never opt in to recovery and raw literal text is not replayed", async () => {
  const { q, calls } = shell({ steps: [step({ command: "echo [REDACTED_SECRET]", exitCode: 1 })] });
  type(q, "!echo private"); await q.submit();
  expect(calls).toHaveLength(1);
  expect(calls[0].body).toEqual({ mode: "command", cwd: "", text: "echo private" });
  await q.submitVoice("what happened?");
  expect(JSON.stringify(calls[1].body)).not.toContain("private");
  expect(calls[1].body.history[0].steps[0].command).toBe("echo [REDACTED_SECRET]");
});

test("follow-up history flags truncated steps without replaying either stream", async () => {
  const { q, calls } = shell({ steps: [step({
    command: "ls", stdout: "partial output", stderr: "partial diagnostic", exitCode: 1, truncated: true,
  })] });
  await q.submitVoice("list files");
  await q.submitVoice("what happened?");
  expect(calls[1].body.history[0].steps).toEqual([
    { command: "ls", exitCode: 1, truncated: true, stdout: "", stderr: "" },
  ]);
  expect(q.get().entries[0].steps[0].stderr).toBe("partial diagnostic");
});
