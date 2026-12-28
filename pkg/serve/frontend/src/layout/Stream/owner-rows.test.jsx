// owner-rows.test.jsx — the owner's rows through the renderers the transcript
// really uses, so a piece that stops being wired is seen here.
import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";
import { A, batch, entry, reportMessage } from "../../testing/owner-reports.js";

const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const markdown = await import("../../data/util/markdown.js");
mock.module("../../data/util/markdown.js", () => ({ ...markdown, renderMarkdown: (t) => `<md>${t}</md>` }));
const { StreamBlock, docChildren } = await import("./ConversationStream.jsx?real-hooks");
const { projectStream } = await import("../../data/stream-model.js");
const { store, setState } = await import("../../data/store.js");

const until = async (done) => { for (let i = 0; i < 300 && !done(); i++) await new Promise((r) => setTimeout(r, 10)); };
const call = (tool_name, args, result, status = "done", id = "c1") => ({ _type: "tool_start", tool_call_id: id, _msg_id: id, tool_name, args, result, status });
const project = (...messages) => projectStream({ id: "o", messages });
const draw = (...messages) => render(h("div", null, docChildren(project(...messages)[0].blocks)), root);
let restore; let root; let before;
beforeEach(() => { restore = installMiniDom(); root = document.createElement("div"); before = store.get(); });
afterEach(() => { render(null, root); setState({ sessions: before.sessions, tasks: before.tasks }); restore(); });

test("a report reaches the transcript as its row, an unknown one as its text", async () => {
  const [known, unknown] = project(
    reportMessage(batch(entry(A, "Waiting list", { said: "The list works." })), [{ id: A, title: "Waiting list", status: "done" }], { msg_id: "1" }),
    reportMessage("A format of tomorrow.", [{ id: A, title: "Waiting list", status: "done" }], { msg_id: "2" }),
  );
  render(h(StreamBlock, { block: known }), root);
  expect(root.byClass("rpt-row")).toHaveLength(1);
  expect(root.textContent).toContain("Finished · The list works.");
  render(h(StreamBlock, { block: unknown }), root);
  expect(root.byClass("rpt-row")).toHaveLength(0);
  expect(root.byClass("evb-title")[0].textContent).toBe("Waiting list");
  root.byClass("evb-head")[0].dispatch("click");
  await until(() => root.byClass("evb-body").length > 0);
  const shown = root.byClass("evb-body")[0];
  expect([shown.textContent, ...shown.all((n) => n.innerHTML).map((n) => n.innerHTML)].join(" ")).toContain("A format of tomorrow.");
});

test("a heartbeat reaches the transcript in plain words", () => {
  const text = "Heartbeat. Nobody is talking to you; these are new since the last beat:\n\n- work/spring-menu.md has not moved in 8 days\n\nCheck the state of the project (sessions list, work/).";
  const [beat] = project({ role: "user", msg_id: "1", content: [{ type: "text", text }], custom: { source: "heartbeat", facts: 1 } });
  render(h(StreamBlock, { block: beat }), root);
  expect(root.byClass("rpt-row")).toHaveLength(1);
  expect(root.textContent).toBe("Spring menuNo progress in 8 days");
});

test("a row names its session and its task by their titles of now", () => {
  setState({ sessions: { [A]: { id: A, title: "Waiting list renamed" } }, tasks: { ...before.tasks, list: [{ id: 7, title: "Menu renamed" }] } });
  draw(
    call("sessions", { action: "close", session_id: A }, `Closed session ${A}. It stays saved; the user can reopen it.`, "done", "a"),
    call("tasks", { action: "comment", id: 7, body: "It is **done**." }, "Commented on task #7. The other side hears it; you will hear their answer.", "done", "b"),
  );
  const [close, comment] = root.byClass("zl-lg-row").map((n) => n.textContent);
  expect(close).toContain("Closed sessionWaiting list renamed");
  expect(comment).toContain("Commented onMenu renamed · It is done.");
});

test("a note is on the row, whole when it opens, and a row that did not do it has no check", async () => {
  const LEFT = "Task #7 was its work and nobody is working on it now: send it to another session with task=7.";
  draw(
    call("sessions", { action: "close", session_id: A }, `Closed session ${A}. It stays saved; the user can reopen it. ${LEFT}`, "done", "a"),
    call("ask_user", { action: "reply", question_id: "q", text: "x" }, "Question q is already answered, so the reply was not posted.", "done", "b"),
  );
  const [close, reply] = root.byClass("zl-lg-row");
  expect(close.byClass("is-note")[0].textContent).toBe(LEFT);
  expect(close.byClass("zl-lg-mark")).toHaveLength(1);
  expect(reply.byClass("is-note")[0].textContent).toContain("already answered");
  expect(reply.byClass("zl-lg-mark")).toHaveLength(0);
  close.dispatch("click");
  await until(() => root.byClass("zl-lg-note").length > 0);
  expect(root.byClass("zl-lg-note")[0].textContent).toBe(LEFT);
});

test("a message card says it was queued, even one too short to open", () => {
  draw(call("sessions", { action: "send", session_id: A, text: "Go on." }, `Skipped the pending question (ask_id q_1) and queued your message for ${A}.`));
  expect(root.byClass("smsg-note")[0].textContent).toBe("Question skipped · Queued");
  expect(root.textContent).not.toContain("ask_id");
  draw(call("sessions", { action: "send", session_id: A, text: "Go on." }, `Sent to ${A} (m1). Something new.`));
  expect(root.byClass("smsg-result")[0].textContent).toBe("Something new.");
});

test("a subagent's result opens as markdown, its error as it came", async () => {
  for (const [status, html] of [["done", "<md>**Fine**</md>"], ["error", undefined]]) {
    render(null, root);
    draw({ ...call("subagent", { task: "Check it" }, "**Fine**", status, "subagent-j1") });
    root.byClass("dlg-outcome-summary")[0].dispatch("click");
    await until(() => root.byClass("dlg-result-body").length > 0);
    const text = root.byClass("dlg-result-text")[0];
    expect(text?.innerHTML).toBe(html);
    if (!html) expect(root.byClass("dlg-result-body")[0].textContent).toContain("**Fine**");
  }
});

test("a call that names its task by number is checked with the title the store has", async () => {
  const resumed = "Resumed scheduled task #8: Check the oven. Next run: Mon 4 Jan 2027, 09:00 Europe/Madrid.";
  const plain = "Updated task #9: Buy bread";
  setState({ tasks: { ...before.tasks, list: [] } });
  draw(call("tasks", { action: "resume", id: 8 }, resumed, "done", "a"), call("tasks", { action: "update", id: 9, status: "in_progress" }, plain, "done", "b"));
  const notes = () => root.byClass("is-note").map((n) => n.textContent);
  expect(notes()).toEqual([resumed, plain]);
  await new Promise((r) => setTimeout(r, 0));
  setState({ tasks: { ...before.tasks, list: [{ id: 8, title: "Check the oven" }, { id: 9, title: "Buy bread" }] } });
  await until(() => notes().length === 1);
  expect(notes()).toEqual(["Next run: Mon 4 Jan 2027, 09:00 Europe/Madrid."]);
  const [resume, update] = root.byClass("zl-lg-row");
  expect(resume.textContent).toContain("Resumed taskCheck the oven");
  // Nothing left to read: it does not open.
  expect(resume.nodeName.toLowerCase()).toBe("button");
  expect(update.nodeName.toLowerCase()).toBe("div");
});
