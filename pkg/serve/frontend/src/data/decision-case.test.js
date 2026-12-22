import { expect, test } from "bun:test";
import {
  answerOf, caseFromRow, caseSignature, closedText, findCase, countReview, keepUnits, resumeReview, reviewOrder, settleReview, startReview,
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
  item: { kind: "question", id, session_id: `s-${id}`, questions: [{ question: `${id}?`, context: "Why.", options: ["Yes", "No"], case: { recommended: "Yes", why: "Cheaper", ...extra } }], ...item },
});

test("a plain question is not a case; a case reads whole even with everything optional missing", () => {
  expect(caseFromRow({ item: { kind: "question", id: "q", questions: [{ question: "?" }] } })).toBeNull();
  const c = caseFromRow(row("a", "Norte", true));
  expect(c).toMatchObject({ id: "a", project: "Norte", stopped: true, summary: "Why.", facts: [], attachments: [], thread: [], threadWaiting: false, ifNoAnswer: "" });
  expect(c.options).toEqual([
    { label: "Yes", consequence: "", recommended: true, why: "Cheaper" },
    { label: "No", consequence: "", recommended: false, why: "" },
  ]);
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
  expect(c.options[1].consequence).toBe("480");
});

test("a repeated option is recommended once", () => {
  const c = caseFromRow(row("a", "Norte", true, {}, { questions: [{ question: "?", options: ["Yes", "Yes", "No"], case: { recommended: "Yes" } }] }));
  expect(c.options.map((o) => o.recommended)).toEqual([true, false, false]);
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

test("the answer is the original label, or the user's own words; nothing without a choice", () => {
  const options = [{ label: "Pasar a 45 €/mes" }];
  expect(answerOf(null, options, "typed")).toBe("");
  expect(answerOf({ option: 0 }, options, "typed")).toBe("Pasar a 45 €/mes");
  expect(answerOf({ own: true }, options, "  typed ")).toBe("typed");
  expect(answerOf({ own: true }, options, "   ")).toBe("");
});

test("the signature follows what is decided on, not the thread or the clock", () => {
  const base = caseFromRow(row("a", "Norte", true));
  expect(caseSignature({ ...base, thread: [{ id: "m" }], since: "x" })).toBe(caseSignature(base));
  expect(caseSignature({ ...base, options: [{ ...base.options[0], consequence: "other" }] })).not.toBe(caseSignature(base));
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
