import { expect, test } from "bun:test";
import { foldRows, pinsSpoken, pinsTally, questionLine, sessionPins, untilShort } from "./session-pins.js";

const NOW = Date.parse("2026-12-22T15:00:00Z");
const MIN = 60000;
const ask = (n = 1, extra = {}) => ({ id: "q1", async: true, questions: Array.from({ length: n }, (_, i) => ({ question: `Q${i}` })), ...extra });
const run = (id, mins, extra = {}) => ({ id, title: `run ${id}`, status: "pending", place: "you", when: { kind: "once", at: NOW + mins * MIN }, next: NOW + mins * MIN, schedule_state: "scheduled", ...extra });
const request = (id) => ({ id, title: `r${id}`, status: "pending", created_at: id });

test("nothing held is null; a blocking question is not held here, it keeps its card", () => {
  expect(sessionPins({})).toBeNull();
  expect(sessionPins({ ask: { ...ask(), async: false } })).toBeNull();
  expect(sessionPins({ tasks: { requests: [], checklist: [{ id: 1, status: "pending" }], scheduled: [run(1, 5, { schedule_state: "paused" })] } })).toBeNull();
});

test("amber counts questions and late runs; requests and the next run are counted apart", () => {
  const all = sessionPins({ ask: ask(2), tasks: { requests: [request(1)], scheduled: [run(1, 49), run(2, 300), run(3, -60, { schedule_state: "late" })] } });
  const tally = pinsTally(all, NOW);
  expect(tally.waiting).toEqual({ n: 3, word: "waiting", question: true });
  expect(tally.requests).toEqual({ n: 1, word: "request" });
  expect(tally.next).toEqual({ short: "49m", long: "in 49 min" });
  expect(pinsSpoken(tally)).toEqual(["3 waiting for you", "1 request", "next scheduled run in 49 min"]);
});

test("only questions are called questions, and only what is there is said", () => {
  expect(pinsTally(sessionPins({ ask: ask() }), NOW)).toEqual({ waiting: { n: 1, word: "question", question: true }, requests: null, next: null });
  expect(pinsTally(sessionPins({ ask: ask(3) }), NOW).waiting.word).toBe("questions");
  expect(pinsSpoken(pinsTally(sessionPins({ ask: ask(3) }), NOW))).toEqual(["3 questions for you"]);
  expect(pinsTally(sessionPins({ tasks: { scheduled: [run(1, 49)] } }), NOW).waiting).toBeNull();
  expect(pinsTally(null, NOW)).toBeNull();
});

test("late runs on their own are called what they are", () => {
  const late = sessionPins({ tasks: { scheduled: [run(3, -60, { schedule_state: "late" })] } });
  expect(pinsTally(late, NOW).waiting).toEqual({ n: 1, word: "late run", question: false });
  expect(pinsSpoken(pinsTally(late, NOW))).toEqual(["1 late run for you"]);
});

test("the short time to a run", () => {
  expect([0.2, 1, 59, 95, 60 * 35, 60 * 60].map((m) => untilShort(NOW + m * MIN, NOW))).toEqual(["now", "1m", "59m", "2h", "35h", "3d"]);
  expect(untilShort(NOW - 5 * MIN, NOW)).toBe("now");
});

test("a long group opens on two rows; one row more is simply shown", () => {
  expect(foldRows([1, 2, 3], false)).toEqual({ shown: [1, 2, 3], more: 0 });
  expect(foldRows([1, 2, 3, 4, 5], false)).toEqual({ shown: [1, 2], more: 3 });
  expect(foldRows([1, 2, 3, 4, 5], true)).toEqual({ shown: [1, 2, 3, 4, 5], more: 0 });
});

test("a long question is announced by the sentence that asks", () => {
  expect(questionLine("Ship it?")).toBe("Ship it?");
  const long = "The Thursday demo with the restaurant group falls on the image store migration. Do I move the migration to tonight, or the demo? Both are ready.";
  expect(questionLine(long)).toBe("Do I move the migration to tonight, or the demo?");
  const plain = "x".repeat(200);
  expect(questionLine(plain)).toBe(plain);
});
