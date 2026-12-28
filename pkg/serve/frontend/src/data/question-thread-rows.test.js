import { expect, test } from "bun:test";
import { projectStream } from "./stream-model.js";

const project = (messages, extra = {}) => {
  const out = projectStream({ id: "s", state: "idle", messages, subagents: {}, ...extra });
  return Array.isArray(out) ? out : out.blocks;
};
// As sessions saved before the line existed have them.
const asked = (id, message, custom = {}) => ({ role: "user", msg_id: `m-${id}-${message}`, content: [{ type: "text", text: "<question_message/>" }], custom: { source: "event", event_source: "tasks", kind: "question_message", question_id: id, question: `¿${id}?`, message, autorun: true, ...custom }, timestamp: 1 });
const replied = (id, result = `Replied on question ${id}. It is still open.`) => ({ _type: "tool_start", tool_call_id: `t-${id}`, tool_name: "ask_user", args: { action: "reply", question_id: id, text: "Dos horas." }, status: "done", result });
const says = (text, id = text) => ({ role: "assistant", msg_id: id, content: [{ type: "text", text }], timestamp: 2 });
const user = (text) => ({ role: "user", msg_id: text, content: [{ type: "text", text }], timestamp: 3 });
const prose = (blocks) => blocks.flatMap((b) => b.blocks || []).filter((b) => b.type === "prose").map((b) => b.text);

test("what was asked about a question is one line of the chat, where it last went on", () => {
  const blocks = project([
    asked("q1", "uno"), replied("q1"), says("Te he contestado."),
    user("Otra cosa"), says("Vale."),
    asked("q2", "dos"), replied("q2"),
    asked("q1", "tres"), replied("q1"),
  ]);
  expect(blocks.filter((b) => b.kind === "talk").map((b) => b.questionId)).toEqual(["q2", "q1"]);
  expect(blocks.find((b) => b.id === "talk-q1")).toMatchObject({ question: "¿q1?", message: "tres" });
});

test("nothing the agent does or says is hidden with it", () => {
  const messages = [
    asked("q1", "a"), replied("q1"), says("Te he contestado."),
    // Another question's, inside the same turn.
    replied("q9"), says("Y también aquello otro."),
    user("Sigue"), replied("q1", "Question q1 is already answered, so the reply was not posted."), says("Ya estaba contestada."),
  ];
  const blocks = project(messages);
  expect(prose(blocks)).toEqual(["Te he contestado.", "Y también aquello otro.", "Ya estaba contestada."]);
  expect(blocks.flatMap((b) => b.blocks || []).filter((b) => b.type === "ledger").flatMap((b) => b.rows).length).toBe(3);
  // Nor what it is writing.
  const live = project([asked("q1", "a"), replied("q1")], { state: "running", streamingText: "Te he con" });
  expect(live.some((b) => b.textLive)).toBe(true);
});
