import { expect, test } from "bun:test";
import { projectStream } from "./stream-model.js";

const project = (messages) => projectStream({ id: "s", state: "idle", messages, subagents: {} });
const blocksOf = (out) => (Array.isArray(out) ? out : out.blocks);

test("what the user asked about a question reads as their words, not as a Tasks notice", () => {
  const row = blocksOf(project([
    { role: "user", content: [{ type: "text", text: "<question_message/>" }], custom: { source: "event", event_source: "tasks", kind: "question_message", question: "Which maps?", message: "How long\nto undo?" }, timestamp: 1 },
  ])).find((b) => b.source === "asked");
  expect(row).toMatchObject({ kind: "event", title: "You asked: How long to undo?" });
  expect(row.body).toContain("Which maps?");
});
