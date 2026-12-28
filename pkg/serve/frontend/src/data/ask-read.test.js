import { beforeEach, expect, test } from "bun:test";
import { __resetAskReadForTests, askRead, freshReply, markAskRead, talkOf } from "./ask-read.js";
import { setState, store } from "./store.js";

const reply = (id) => ({ id, role: "agent", text: "Dos horas." });
const mine = (id) => ({ id, role: "user", text: "¿Cuánto?" });
beforeEach(() => { __resetAskReadForTests(); setState({ askRead: {} }); });

test("an answer is new until it is read, and the next one is new again", () => {
  const item = { kind: "question", id: "q1", thread: [mine(1), reply(2)] };
  expect(talkOf(item, {})).toBe("new");
  markAskRead(["q1"], item.thread[1]);
  const read = askRead(store.get());
  expect(talkOf(item, read)).toBe(null);
  expect(talkOf({ ...item, thread: [...item.thread, mine(3)], thread_waiting: true }, read)).toBe("waiting");
  expect(talkOf({ ...item, thread: [...item.thread, mine(3), reply(4)] }, read)).toBe("new");
});

test("what was read of a question stays read in the version that replaces it", () => {
  expect(freshReply([mine(1), reply(2)], ["q2", "q1"], { q1: 2 })).toBe(null);
});

test("an answer already written back to is read, wherever it was", () => {
  expect(freshReply([mine(1), reply(2), mine(3)], ["q1"], {})).toBe(null);
});

test("a question nobody asked about says nothing", () => {
  expect(talkOf({ kind: "question", id: "q1" }, {})).toBe(null);
  expect(talkOf({ kind: "permission", id: "p" }, {})).toBe(null);
});
