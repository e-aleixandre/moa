import { describe, expect, test } from "bun:test";
import { followOffer, hooksValue, lastEventLine, nameProblem, problemText, projectChoices, sortHooks } from "./event-hooks-model.js";

const hook = (over = {}) => ({ name: "orders", target: { kind: "owner", id: "own_1", name: "Bakery" }, ...over });

describe("what a hook says", () => {
  test("a missing owner is named when the file names it, never by its ID", () => {
    expect(problemText(hook())).toBe("");
    expect(problemText(hook({ problem: "owner_missing", target: { kind: "owner", name: "Old Shop" } }))).toBe("There is no owner called Old Shop");
    expect(problemText(hook({ problem: "owner_missing", target: { kind: "owner", name: "own_99" } }))).toBe("Its owner no longer exists");
    // A reason from a newer server still reads as broken.
    expect(problemText(hook({ problem: "future" }))).not.toBe("");
  });

  test("the broken ones lead the list and the Settings row", () => {
    const hooks = [hook({ name: "a" }), hook({ name: "b", problem: "session_closed" })];
    expect(sortHooks(hooks).map((h) => h.name)).toEqual(["b", "a"]);
    expect(hooksValue({ loaded: true, hooks })).toBe("1 to fix");
    expect(hooksValue({ loaded: true, hooks: [] })).toBe("None");
    expect(hooksValue({ loaded: false, hooks: [] })).toBe("…");
  });

  test("the last event is an age, and its absence is not a claim about ever", () => {
    const now = Date.parse("2026-01-02T12:00:00Z");
    expect(lastEventLine("2026-01-02T09:00:00Z", now)).toBe("Last event 3h ago");
    expect(lastEventLine(undefined, now)).toBe("No recent events");
  });
});

describe("sending the next events there too", () => {
  const waiting = (reason) => ({ source: "orders", pending_reason: reason });

  test("a broken hook offers it switched on", () => {
    expect(followOffer(waiting("owner_unavailable"), [hook({ problem: "owner_missing" })])).toMatchObject({ on: true });
  });

  test("a hook that waits by choice offers it switched off", () => {
    expect(followOffer(waiting("inbox"), [hook({ target: { kind: "inbox" } })])).toMatchObject({ on: false });
    expect(followOffer(waiting("many_sessions"), [hook({ target: { kind: "project" } })])).toMatchObject({ on: false });
  });

  test("it is not offered when the destination is right or there is no hook", () => {
    expect(followOffer(waiting("session_busy"), [hook({ target: { kind: "session" } })])).toBeNull();
    // An old event of a hook that was repaired since.
    expect(followOffer(waiting("owner_unavailable"), [hook()])).toBeNull();
    expect(followOffer(waiting("owner_unavailable"), [])).toBeNull();
  });
});

test("a name that can't be part of a URL says how to write it", () => {
  expect(nameProblem("", [])).toBe("");
  expect(nameProblem("sentry-web.2", [])).toBe("");
  expect(nameProblem("my hook", [])).toContain("without spaces");
  expect(nameProblem("-x", [])).not.toBe("");
  expect(nameProblem("orders", [hook()])).toContain("already");
});

test("known folders come once, by name", () => {
  expect(projectChoices([{ root: "/w/zeta" }, {}], [{ cwd: "/x/alpha" }, { cwd: "/w/zeta" }])).toEqual(["/x/alpha", "/w/zeta"]);
});
