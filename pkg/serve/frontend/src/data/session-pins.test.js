import { waitingByOwner } from "./for-you-session.js";
import { sessionRowReason } from "../layout/Sidebar/sessions.js";
import { ownerRows, ownerSignal } from "./owners-model.js";
import { originOf } from "./question-origin.js";
import { waitsForYou } from "./util/format.js";
import { expect, test } from "bun:test";
import { foldRows, pinsSpoken, pinsTally, questionLine, sessionPins, untilShort, waitingOn } from "./session-pins.js";

const NOW = Date.parse("2026-12-22T15:00:00Z");
const MIN = 60000;
const ask = (n = 1, extra = {}) => ({ id: "q1", kind: "question", async: true, questions: Array.from({ length: n }, (_, i) => ({ question: `Q${i}` })), ...extra });
const run = (id, mins, extra = {}) => ({ id, title: `run ${id}`, status: "pending", place: "you", when: { kind: "once", at: NOW + mins * MIN }, next: NOW + mins * MIN, schedule_state: "scheduled", ...extra });
const request = (id) => ({ id, title: `r${id}`, status: "pending", created_at: id });

test("nothing held is null; a blocking question is not held here, it keeps its card", () => {
  expect(sessionPins({})).toBeNull();
  expect(sessionPins({ ask: { ...ask(), async: false } })).toBeNull();
  expect(sessionPins({ tasks: { requests: [], checklist: [{ id: 1, status: "pending" }], scheduled: [run(1, 5, { schedule_state: "paused" })] } })).toBeNull();
});

test("amber counts what waits for an answer; late runs, requests and the next run are said apart", () => {
  const all = sessionPins({ waiting: [ask(2), ask()], tasks: { requests: [request(1)], scheduled: [run(1, 49), run(2, 300), run(3, -60, { schedule_state: "late" })] } });
  const tally = pinsTally(all, NOW);
  expect(tally.waiting).toEqual({ n: 2, word: "questions" });
  expect(tally.late).toEqual({ n: 1, word: "late run" });
  expect(tally.requests).toEqual({ n: 1, word: "request" });
  expect(tally.next).toEqual({ short: "49m", long: "in 49 min" });
  expect(pinsSpoken(tally)).toEqual(["2 questions for you", "1 late run for you", "1 request", "next scheduled run in 49 min"]);
});

test("only questions are called questions, and only what is there is said", () => {
  expect(pinsTally(sessionPins({ waiting: [ask()] }), NOW)).toEqual({ waiting: { n: 1, word: "question" }, late: null, held: null, requests: null, next: null });
  expect(pinsTally(sessionPins({ waiting: [ask(3), ask()] }), NOW).waiting.word).toBe("questions");
  expect(pinsSpoken(pinsTally(sessionPins({ waiting: [ask(3), ask()] }), NOW))).toEqual(["2 questions for you"]);
  expect(pinsTally(sessionPins({ tasks: { scheduled: [run(1, 49)] } }), NOW).waiting).toBeNull();
  expect(pinsTally(null, NOW)).toBeNull();
});

test("late runs on their own are called what they are", () => {
  const late = sessionPins({ tasks: { scheduled: [run(3, -60, { schedule_state: "late" })] } });
  expect(pinsTally(late, NOW)).toMatchObject({ waiting: null, late: { n: 1, word: "late run" } });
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

const team = {
  owners: [{ id: "o1", session_id: "own" }],
  sessions: { own: { id: "own", kind: "owner" }, kid: { id: "kid", ownerId: "o1", title: "Billing export" }, other: { id: "other" } },
  items: [
    { id: "a", kind: "question", async: true, session_id: "own", since: "2026-12-24T09:00:00Z", questions: [{ question: "A?" }] },
    { id: "b", kind: "question", async: true, session_id: "own", since: "2026-12-24T10:00:00Z", questions: [{ question: "B?" }] },
    { id: "p", kind: "permission", session_id: "kid", since: "2026-12-24T11:00:00Z", tool: "bash", args: { command: "make" } },
    { id: "x", kind: "permission", session_id: "other", since: "2026-12-24T11:00:00Z", tool: "bash" },
  ],
};

test("an owner's bar says For you's number for its whole team, and which session asks", () => {
  const waiting = waitingOn({ session: { id: "own" }, ...team });
  expect(waiting.map((it) => it.id).sort()).toEqual(["a", "b", "p"]);
  expect(waiting.find((it) => it.id === "p").from).toBe("Billing export");
  expect(pinsTally(sessionPins({ waiting }), NOW).waiting).toEqual({ n: 3, word: "waiting" });
  // This client still remembers a permission another device answered: only For
  // you's list counts.
  const sessions = { ...team.sessions, gone: { id: "gone", ownerId: "o1", state: "idle", pendingPerm: { id: "old" } } };
  const row = ownerRows(team.owners, sessions, NOW, null, waitingByOwner(team.items, sessions, team.owners))[0];
  expect(row.waitingCount).toBe(3);
  expect(ownerSignal(row)).toEqual({ text: "3 need you", tone: "yellow" });
});

test("an ordinary conversation keeps its permission in its card", () => {
  expect(waitingOn({ session: { id: "other" }, ...team })).toEqual([]);
});

test("a question just asked is there before For you has it, once; one its owner has asks nothing", () => {
  const fresh = { id: "n", async: true, questions: [{ question: "New?" }] };
  expect(waitingOn({ session: { id: "s", pendingAsk: fresh }, items: [], sessions: {}, owners: [] })).toHaveLength(1);
  const listed = [{ ...fresh, id: "n2", replaces: ["n"], kind: "question", session_id: "s", since: "2026-12-24T09:00:00Z" }];
  expect(waitingOn({ session: { id: "s", pendingAsk: fresh }, items: listed, sessions: {}, owners: [] }).map((it) => it.id)).toEqual(["n2"]);
  const held = { ...fresh, with_owner: "Atlas", owner_due: 1 };
  expect(waitingOn({ session: { id: "s", pendingAsk: held }, items: [], sessions: {}, owners: [] })).toEqual([]);
  const tally = pinsTally(sessionPins({ held }), NOW);
  expect(tally.waiting).toBeNull();
  expect(pinsSpoken(tally)).toEqual(["a question with Atlas"]);
});

test("a session waiting for its owner says so quietly", () => {
  const sess = { id: "kid", state: "idle", unseen: true, ownerQuestion: { id: "q", owner: "Atlas" } };
  expect(waitsForYou(sess)).toBe(false);
  expect(sessionRowReason(sess)).toEqual({ text: "Waiting for Atlas", tone: "neutral" });
});

test("a question that reached the user says why; a raised one quotes the original", () => {
  expect(originOf({ session_id: "kid", missed: { owner: "Atlas", reason: "timeout", task_id: 42, work: "Monthly export" } })).toMatchObject({
    lead: "Atlas did not answer in time. The session wrote this for Atlas, not for you.", work: "Working on: #42 Monthly export" });
  expect(originOf({ original: { session_id: "kid", title: "Billing export", questions: ["Truncate?"] } })).toMatchObject({ sessionId: "kid", link: "Billing export", quote: "Truncate?" });
  expect(originOf({})).toBeNull();
});

test("a session that failed with a question for the user open waits for the user", () => {
  const sessions = { own: { id: "own", kind: "owner", state: "idle" }, kid: { id: "kid", ownerId: "o1", state: "error", questionIds: ["q"] } };
  const items = [{ id: "q", kind: "question", async: true, session_id: "kid", questions: [{ question: "Q?" }] }];
  expect(ownerSignal(ownerRows(team.owners, sessions, NOW, null, waitingByOwner(items, sessions, team.owners))[0])).toEqual({ text: "1 needs you", tone: "yellow" });
});
