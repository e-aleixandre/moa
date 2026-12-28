import { expect, test } from "bun:test";
import {
  answerOf, caseFromRow, caseSignature, closedText, findCase, countReview, keepUnits, nextBlank, NO_CHOICE, pick, questionKey, resumeReview, reviewOrder, settleReview, startReview, writeOwn,
} from "./decision-case.js";

test("a figure never loses its unit at the end of a line", () => {
  expect(keepUnits("subió al 41 % y cuesta 640 €/mes")).toBe("subió al 41\u00a0% y cuesta 640\u00a0€/\u2060mes");
  expect(keepUnits("38 ms, 8,4 GB, 1,5 días")).toBe("38\u00a0ms, 8,4\u00a0GB, 1,5\u00a0días");
  // Words that only start like a unit are left alone, and so are paths.
  expect(keepUnits("3 pasos, 6 sesiones, 4 horarios")).toBe("3 pasos, 6 sesiones, 4 horarios");
  expect(keepUnits("pkg/sync/merge.go")).toBe("pkg/sync/merge.go");
  expect(keepUnits(undefined)).toBe("");
});

const row = (id, project, stopped, extra = {}, item = {}) => ({
  session: `Session ${id}`, owner: { name: project }, stopped,
  item: { kind: "question", async: true, id, session_id: `s-${id}`, questions: [{ question: `${id}?`, context: "Why.", options: ["Yes", "No"], case: { recommended: "Yes", why: "Cheaper", ...extra } }], ...item },
});

test("who is asked about a question is the conversation that posted it", () => {
  const item = { kind: "question", id: "q", session_id: "s", async: true, questions: [{ question: "Ship?" }] };
  const owner = { name: "Norte", session_id: "o" };
  // The owner's own, also when it raised a session's: the owner answers.
  expect(caseFromRow({ session: "Norte", owner, ownConversation: true, item }).asker).toEqual({ name: "Norte", owner });
  // A session's own question that reached the user: its owner is not in it.
  expect(caseFromRow({ session: "Etiquetas", owner, ownConversation: false, item }).asker).toEqual({ name: "Etiquetas", owner: null });
});

test("every question reads whole, with or without a brief, and nothing the agent left out is made up", () => {
  const plain = caseFromRow({ session: "Web", item: { kind: "question", id: "q", session_id: "s", async: true, questions: [{ question: "Ship?" }] } });
  expect(plain).toMatchObject({ id: "q", askId: "q", async: true, detailed: false, project: "Web", facts: [], attachments: [], thread: [], ifNoAnswer: "" });
  expect(plain.questions).toEqual([{ question: "Ship?", summary: "", multiple: false, options: [] }]);
  expect(caseFromRow({ item: { kind: "permission", id: "p" } })).toBeNull();
  const c = caseFromRow(row("a", "Norte", true));
  expect(c).toMatchObject({ askId: "a", detailed: true, project: "Norte", stopped: true, facts: [], attachments: [], thread: [], threadWaiting: false, ifNoAnswer: "" });
  expect(c.questions[0].summary).toBe("Why.");
  expect(c.questions[0].options).toEqual([
    { label: "Yes", consequence: "", recommended: true, why: "Cheaper" },
    { label: "No", consequence: "", recommended: false, why: "" },
  ]);
});

test("several questions asked together are one case, each with its own options", () => {
  const c = caseFromRow({ item: { kind: "question", id: "q", async: true, questions: [{ question: "A?", options: ["1"] }, { question: "B?", context: "Because.", options: ["2", "3"], multiple: true }] } });
  expect(c.questions.map((q) => [q.question, q.summary, q.multiple, q.options.map((o) => o.label)])).toEqual([["A?", "", false, ["1"]], ["B?", "Because.", true, ["2", "3"]]]);
});

test("blocking questions of two sessions share an id and are still told apart; each is answered by its own", () => {
  const ask = (session) => ({ kind: "question", id: "ask_1", session_id: session, since: "2026-12-23T10:00:00Z", questions: [{ question: `${session}?` }] });
  const cases = [ask("s1"), ask("s2")].map((item) => caseFromRow({ item }));
  expect(findCase(cases, questionKey(ask("s2"))).questions[0].question).toBe("s2?");
  expect(cases.map((c) => c.askId)).toEqual(["ask_1", "ask_1"]);
});

test("the material is drawn from the server's copies, and a comparison knows its better column", () => {
  const c = caseFromRow(row("a", "Norte", true, { consequences: ["45", "480"], material: [
    { kind: "images", title: "Shots", images: [{ url: "/i", name: "one" }] },
    { kind: "page", title: "Costs", url: "/p" },
    { kind: "comparison", title: "Side", columns: ["Yes", "No"], rows: [{ label: "Cost", values: ["1", "2"], better: "No" }, { label: "Time", values: ["1", "1"] }] },
    { kind: "hologram", title: "From a newer server" },
  ] }));
  expect(c.attachments.map((a) => a.kind)).toEqual(["images", "page", "comparison"]);
  expect(c.attachments[1].url).toBe("/p");
  expect(c.attachments[2].rows.map((r) => r.best)).toEqual([1, -1]);
  expect(c.questions[0].options[1].consequence).toBe("480");
});

test("a repeated option is recommended once", () => {
  const c = caseFromRow(row("a", "Norte", true, {}, { questions: [{ question: "?", options: ["Yes", "Yes", "No"], case: { recommended: "Yes" } }] }));
  expect(c.questions[0].options.map((o) => o.recommended)).toEqual([true, false, false]);
});

test("a new version is found by the id of the one it replaced, and always reads as changed", () => {
  const old = caseFromRow(row("a", "Norte", true));
  const next = caseFromRow(row("b", "Norte", true, {}, { replaces: ["z", "a"], questions: [{ ...row("a", "Norte", true).item.questions[0] }] }));
  expect(findCase([next], "a")).toBe(next);
  expect(findCase([next], "x")).toBeNull();
  expect(caseSignature(next)).not.toBe(caseSignature(old));
});

test("a question that closed says how", () => {
  expect(closedText({ state: "answered", by: "user", answers: ["Yes"] }, "Norte")).toBe("Already answered: “Yes”");
  expect(closedText({ state: "answered", by: "owner", name: "Moa", answers: ["Yes"] }, "Norte")).toBe("Already answered by Moa: “Yes”");
  expect(closedText({ state: "withdrawn", reason: "No longer needed." }, "Norte")).toBe("Norte withdrew this question: No longer needed.");
  expect(closedText({ state: "dismissed" })).toBe("This question was dismissed.");
  expect(closedText({ state: "invalidated", reason: "rewound" })).toContain("went back to before");
  expect(closedText(null)).toBe("This question is closed.");
});

const q = (labels, multiple = false) => ({ multiple, options: labels.map((label) => ({ label })) });

test("the answer is the original label, or the user's own words; nothing without a choice", () => {
  const one = q(["Pasar a 45 €/mes", "No"]);
  expect(answerOf(one, NO_CHOICE, "typed")).toBe("");
  expect(answerOf(one, pick(one, NO_CHOICE, 0), "typed")).toBe("Pasar a 45 €/mes");
  expect(answerOf(one, pick(one, pick(one, NO_CHOICE, 0), 1), "")).toBe("No");
  expect(answerOf(one, writeOwn(one, pick(one, NO_CHOICE, 0)), "  typed ")).toBe("typed");
  expect(answerOf(one, writeOwn(one, NO_CHOICE), "   ")).toBe("");
});

test("where several fit, taps join and leave, and the answer goes in the options' order with the words last", () => {
  const many = q(["a", "b", "c"], true);
  const choice = [2, 0, 1, 1].reduce((c, i) => pick(many, c, i), NO_CHOICE);
  expect(answerOf(many, choice, "")).toBe("a; c");
  expect(answerOf(many, writeOwn(many, choice), " and d ")).toBe("a; c; and d");
  expect(answerOf(many, NO_CHOICE, "only d")).toBe("only d");
});

test("the next question is the first one without an answer from here, then from the top", () => {
  expect(nextBlank(["x", "", ""], 0)).toBe(1);
  expect(nextBlank(["", "x", "x"], 2)).toBe(0);
  expect(nextBlank(["", "x"], 0)).toBe(-1);
  expect(nextBlank([""], 0)).toBe(-1);
});

test("the signature follows what is decided on, not the thread or the clock", () => {
  const base = caseFromRow(row("a", "Norte", true));
  expect(caseSignature({ ...base, thread: [{ id: "m" }], since: "x" })).toBe(caseSignature(base));
  expect(caseSignature({ ...base, questions: [{ ...base.questions[0], summary: "other" }] })).not.toBe(caseSignature(base));
});

const cases = [row("a", "Alba", false), row("n1", "Norte", false), row("t", "Talaia", false), row("n2", "Norte", true), row("a2", "Alba", false)].map(caseFromRow);

test("one by one keeps projects together, the stopped ones first", () => {
  expect(reviewOrder(cases).map((c) => c.id)).toEqual(["n2", "n1", "a", "a2", "t"]);
});

test("Later keeps a case open and comes back to it only when asked", () => {
  let r = startReview(cases);
  r = settleReview(r, "done");
  r = settleReview(r, "later");
  r = settleReview(r, "done");
  r = settleReview(r, "gone");
  expect(r.queue[r.at].id).toBe("t");
  r = settleReview(r, "done");
  expect(r.at).toBe(-1);
  expect([countReview(r, "done"), countReview(r, "later"), countReview(r, "gone")]).toEqual([3, 1, 1]);
  r = resumeReview(r);
  expect(r.queue[r.at].id).toBe("n1");
  expect(settleReview(r, "done").at).toBe(-1);
});

test("an empty review is over at once", () => {
  const r = startReview([]);
  expect(r.at).toBe(-1);
  expect(settleReview(r, "done")).toBe(r);
});
