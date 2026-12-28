import { expect, test } from "bun:test";
import { projectStream } from "./stream-model.js";
import { findMessageNode } from "./stream-message-jump.js";

const project = (messages, extra = {}) => {
  const out = projectStream({ id: "s", state: "idle", messages, subagents: {}, ...extra });
  return Array.isArray(out) ? out : out.blocks;
};
// As sessions saved before the line existed have them.
const asked = (id, message, custom = {}) => ({ role: "user", msg_id: `m-${id}-${message}`, content: [{ type: "text", text: "<question_message/>" }], custom: { source: "event", event_source: "tasks", kind: "question_message", question_id: id, question: `¿${id}?`, message, autorun: true, ...custom }, timestamp: 1 });
const replied = (id, result = `Replied on question ${id}. It is still open.`) => ({ _type: "tool_start", tool_call_id: `t-${id}`, tool_name: "ask_user", args: { action: "reply", question_id: id, text: "Dos horas." }, status: "done", result });
const says = (text, id = text) => ({ role: "assistant", msg_id: id, content: [{ type: "text", text }], timestamp: 2 });
const tool = (name) => ({ _type: "tool_start", tool_call_id: name, tool_name: name, args: {}, status: "done", result: "" });
const user = (text) => ({ role: "user", msg_id: text, content: [{ type: "text", text }], timestamp: 3 });
const prose = (blocks) => blocks.flatMap((b) => b.blocks || []).filter((b) => b.type === "prose").map((b) => b.text);

test("what was said about a question is one line of the chat, where it last went on", () => {
  const blocks = project([
    asked("q1", "uno"), replied("q1"), says("Te he contestado."),
    user("Otra cosa"), says("Vale."),
    asked("q2", "dos"), replied("q2"),
    asked("q1", "tres"), replied("q1"), says("Te he contestado otra vez."),
  ]);
  expect(blocks.map((b) => (b.kind === "talk" ? b.questionId : b.kind === "waypoint" ? "user" : "doc"))).toEqual(["user", "doc", "q2", "q1"]);
  expect(blocks.at(-1)).toMatchObject({ id: "talk-q1", question: "¿q1?", message: "tres" });
  expect(prose(blocks)).toEqual(["Vale."]);
});

test("only the text that says it answered goes with it: work done meanwhile stays", () => {
  expect(prose(project([asked("q1", "a"), replied("q1"), tool("bash"), says("He lanzado las pruebas.")]))).toEqual(["He lanzado las pruebas."]);
  expect(prose(project([asked("q1", "a"), says("No puedo contestar eso.")]))).toEqual(["No puedo contestar eso."]);
  // It reached a turn that was about something else.
  expect(prose(project([user("Haz X"), tool("bash"), asked("q1", "a", { steer: true }), replied("q1"), says("X está hecho.")]))).toEqual(["X está hecho."]);
  // The text being written follows the same rule, so none shows up to vanish.
  expect(prose(project([asked("q1", "a"), replied("q1")], { state: "running", streamingText: "Te he con" }))).toEqual([]);
});

test("an answer that was not posted keeps its row and what was said about it", () => {
  const blocks = project([asked("q1", "a"), replied("q1", "Question q1 is already answered, so the reply was not posted."), says("Ya estaba contestada.")]);
  expect(prose(blocks)).toEqual(["Ya estaba contestada."]);
  expect(blocks.flatMap((b) => b.blocks || []).some((b) => b.type === "ledger")).toBe(true);
});

test("a search that finds a message kept in the line lands on it", () => {
  const messages = [user("Hola"), asked("q1", "a"), replied("q1"), says("Te he contestado.", "m9"), user("Sigue")];
  const node = { dataset: { streamAnchor: "talk-q1" } };
  const content = { querySelectorAll: (s) => (s === "[data-stream-anchor]" ? [node] : []) };
  expect(findMessageNode(content, project(messages), messages, "m9")).toBe(node);
});
