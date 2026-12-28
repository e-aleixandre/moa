import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";
import { A, B, batch, entry, reportMessage } from "../../testing/owner-reports.js";

const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
// No sanitizer runs without a browser; scripts/markdown-security.test.mjs
// opens a hostile report in a real one.
const markdown = await import("../../data/util/markdown.js");
mock.module("../../data/util/markdown.js", () => ({ ...markdown, renderMarkdown: (t) => `<p>${t}</p>` }));
const { ReportRows, reportBody, stateOf } = await import("./ReportRows.jsx?real-hooks");
const { projectStream } = await import("../../data/stream-model.js");
const { store, setState } = await import("../../data/store.js");

const flush = () => new Promise((r) => setTimeout(r, 0));
const until = async (done) => { for (let i = 0; i < 300 && !done(); i++) await new Promise((r) => setTimeout(r, 10)); };
let restore; let root; let before;
beforeEach(() => { restore = installMiniDom(); root = document.createElement("div"); before = store.get().sessions; });
afterEach(() => { render(null, root); setState({ sessions: before }); restore(); });

const project = (...messages) => projectStream({ id: "o", messages });
const ask = entry(A, "Waiting list", { status: "needs_input", now: "now: waiting for the answer above — nothing else is running", before: ["  asking (ask_id q_1): Mail or SMS?"] });
const meta = (id, status) => ({ id, title: "", status });
const shown = () => root.byClass("rpt").map((n) => n.className);

test("the colour leaves when the question is answered", async () => {
  setState({ sessions: { [A]: { id: A, title: "Waiting list", state: "idle", questionIds: ["q_1"] } } });
  const [block] = project(reportMessage(batch(ask), [meta(A, "needs_input")]));
  render(h(ReportRows, block), root);
  expect(shown()).toEqual(["rpt is-yellow"]);
  expect(root.textContent).toContain("Needs your answer");
  await flush();
  setState({ sessions: { [A]: { id: A, title: "Waiting list", state: "running", questionIds: [] } } });
  await until(() => shown()[0] === "rpt");
  expect(shown()).toEqual(["rpt"]);
  expect(root.textContent).toContain("Asked a question");
});

test("only the question still open is waiting, whatever was asked before or reported after", () => {
  setState({ sessions: { [A]: { id: A, title: "Waiting list", state: "idle", questionIds: ["q_1"] } } });
  const blocks = project(
    reportMessage(batch(ask.replace("q_1", "q_0")), [meta(A, "needs_input")], { msg_id: "1" }),
    reportMessage(batch(ask), [meta(A, "needs_input")], { msg_id: "2" }),
    reportMessage(batch(entry(A, "Waiting list", { said: "Meanwhile." })), [meta(A, "done")], { msg_id: "3" }),
  );
  const tones = (session) => blocks.map((b) => stateOf(b.reports[0], session, b.latest[0]).tone);
  expect(tones(store.get().sessions[A])).toEqual(["", "yellow", ""]);
  // The older one is the open one, or a question nobody reported yet is.
  expect(tones({ state: "idle", questionIds: ["q_0"] })).toEqual(["yellow", "", ""]);
  expect(tones({ state: "permission", questionIds: ["q_9"] })).toEqual(["", "", ""]);
  expect(tones({ state: "permission", pendingAsk: { id: "q_1" } })).toEqual(["", "yellow", ""]);
});

test("an error is red while the session is still in it, also when its owner launched it", () => {
  const failed = { waits: "error", word: "Stopped with an error" };
  const child = { origin: "owner", state: "error" };
  expect(stateOf(failed, child).tone).toBe("red");
  expect(stateOf(failed, { ...child, state: "running" }).tone).toBe("");
  // A question asked since is not what this report was about.
  expect(stateOf(failed, { ...child, state: "idle", questionIds: ["q"] }).tone).toBe("");
  expect(stateOf(failed, null).tone).toBe("");
});

test("each report of a batch has its row, and opens on its own report and session", async () => {
  setState({ sessions: { [B]: { id: B, title: "Wine list renamed", state: "idle" } } });
  const [block] = project(reportMessage(batch(entry(A, "Waiting list", { said: "First done." }), entry(B, "Wine list", { said: "Second done.\n\n## Book delta\n- secret.md" })), [meta(A, "done"), meta(B, "done")]));
  const opened = [];
  render(h(ReportRows, { ...block, onOpenSession: (id) => opened.push(id) }), root);
  const rows = root.byClass("rpt-row");
  expect(rows.map((r) => r.byClass("rpt-title")[0].textContent)).toEqual(["Waiting list", "Wine list renamed"]);
  rows[1].dispatch("click");
  await until(() => root.byClass("rpt-detail").length > 0);
  expect(root.byClass("rpt-prose").map((n) => n.dangerouslySetInnerHTML?.__html ?? n.innerHTML)).toEqual(["<p>Second done.\n\n</p>"]);
  root.byClass("rpt-act")[0].dispatch("click");
  expect(opened).toEqual([B]);
});

test("a report in no known shape keeps its text and never shows an empty row", () => {
  const [block] = project(reportMessage("A format of tomorrow.", [{ id: A, title: "Waiting list", status: "done" }]));
  expect(block.reports).toEqual([]);
  expect(block).toMatchObject({ kind: "event", source: "reports", title: "Waiting list", body: "A format of tomorrow." });
  expect(project(reportMessage("x", []))[0].title).toBe("Report from a session");
});

test("the section for the book stays out of the report, a mention of it does not", () => {
  expect(reportBody("Done.\n\n## Book delta\n- a.md")).toBe("Done.\n\n");
  expect(reportBody("The ## Book delta heading works.")).toBe("The ## Book delta heading works.");
});

// The transcript is projected on every streamed frame.
test("streaming does not read the reports again", () => {
  const text = batch(entry(A, "Waiting list", { said: "Done." }));
  const messages = Array.from({ length: 300 }, (_, i) => reportMessage(text, [meta(A, "done")], { msg_id: `m${i}` }));
  const first = projectStream({ id: "o", messages });
  const next = projectStream({ id: "o", messages, streamingText: "a" });
  expect(next.slice(0, 300).every((b, i) => b.reports === first[i].reports)).toBe(true);
});
