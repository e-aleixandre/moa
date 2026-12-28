import { expect, test } from "bun:test";
import { byProject, dueWords, recurrenceWords, runState, runTotals, scheduledView } from "./scheduled-visible.js";

// Reviewer's reproductions of 50c0ce71 (tmp/scheduled-visible/REVIEW-50c0ce71.md, P2-2 and P2-3).
const ny = "America/New_York";
const rep = (rule, next, tz = "UTC") => ({ id: 1, status: "pending", place: "you", schedule_state: "scheduled", tz, when: { kind: "repeat", rule }, next: Date.parse(next) });

test("a weekly run says the viewer's day together with the viewer's time", () => {
  expect(recurrenceWords(rep({ freq: "weekly", dow: 1, h: 0, mi: 30 }, "2026-10-26T00:30:00Z"), ny)).toBe("Every Sunday at 20:30");
  expect(recurrenceWords(rep({ freq: "weekly", dow: 1, h: 9, mi: 0 }, "2026-10-26T09:00:00Z"), "Europe/Madrid")).toBe("Every Monday at 10:00");
});

test("weekdays that land on other days locally name those days", () => {
  expect(recurrenceWords(rep({ freq: "weekdays", h: 0, mi: 30 }, "2026-10-26T00:30:00Z"), ny)).toBe("Sunday to Thursday at 20:30");
  expect(recurrenceWords(rep({ freq: "weekdays", h: 9, mi: 0 }, "2026-10-26T09:00:00Z"), "Europe/Madrid")).toBe("Weekdays at 10:00");
});

test("a monthly day never pairs the template's day with the viewer's time", () => {
  const shifted = recurrenceWords(rep({ freq: "monthly", dom: 1, h: 0, mi: 30 }, "2026-11-01T00:30:00Z"), ny);
  expect(shifted).not.toBe("Every month on day 1 at 20:30");
  expect(shifted).toBe("Every month on day 1 at 00:30 UTC");
  expect(recurrenceWords(rep({ freq: "monthly", dom: 15, h: 9, mi: 0 }, "2026-11-15T09:00:00Z"), "Europe/Madrid")).toBe("Every month on day 15 at 10:00");
});

test("projects with the same folder name stay apart and are told apart", () => {
  const base = rep({ freq: "daily", h: 9, mi: 0 }, "2026-10-26T09:00:00Z");
  const groups = byProject([
    { ...base, project_key: "customer-a", project_cwd: "/projects/customer-a/api" },
    { ...base, id: 2, project_key: "customer-b", project_cwd: "/projects/customer-b/api" },
    { ...base, id: 3, project_key: "moa", project_cwd: "/dev/moa" },
  ]);
  expect(groups.map((g) => [g.name, g.rows.map((t) => t.project_key)])).toEqual([
    ["customer-a/api", ["customer-a"]], ["customer-b/api", ["customer-b"]], ["moa", ["moa"]],
  ]);
});

// ── What Scheduled shows short ─────────────────────────────────────────────

const now = Date.parse("2026-12-28T10:00:00Z");
const HOUR = 3600000;
const row = (id, over = {}) => ({
  id, status: "pending", place: "you", tz: "UTC", schedule_state: "scheduled", project_key: "a", project_cwd: "/dev/a",
  when: { kind: "repeat", rule: { freq: "daily", h: 9, mi: 0 } }, next: now + id * HOUR, ...over,
});
const once = (id, over = {}) => row(id, { when: { kind: "once", at: now + id * HOUR }, ...over });
const late = (id) => row(id, { schedule_state: "late", late_count: 1 });
const lastMissed = (id, ago = 1) => row(id, { schedule_state: "failed", run_stats: { ran: 3, first_at: 1, last: { due_at: now - ago * HOUR, state: "failed" } } });
const neverSent = (id, ago = 1) => once(id, { when: { kind: "once", at: now - ago * HOUR }, next: 0, schedule_state: "failed" });
const neverFinished = (id, ago = 1) => once(id, { when: { kind: "once", at: now - ago * HOUR }, next: 0 });
const paused = (id) => row(id, { schedule_state: "paused", next: 0 });
const ids = (rows) => rows.map((t) => t.id);

test("what fires next comes first, soonest on top, up to the limit", () => {
  const v = scheduledView([row(9), once(2), row(5), row(1), once(7), row(3), row(8)], { limit: 4 });
  expect(ids(v.short)).toEqual([1, 2, 3, 5]);
  expect(v.hidden).toBe(3);
  expect(v.order).toEqual(v.short);
});

test("what waits for the user or was not sent goes first and is never behind Show more", () => {
  const needs = [late(20), late(21), lastMissed(22, 2), neverSent(23, 1), neverSent(24, 50), lastMissed(25, 30)];
  const v = scheduledView([row(1), row(2), row(3), ...needs], { limit: 4 });
  expect(ids(v.short)).toEqual([20, 21, 23, 22, 25, 24]);
  expect(v.waiting).toBe(2);
  expect(v.hidden).toBe(3);
});

test("a recurring task whose last run is unsent needs the user even when the template looks scheduled", () => {
  const t = { ...lastMissed(30), schedule_state: "scheduled" };
  expect(ids(scheduledView([row(1), row(2), row(3), t], { limit: 1 }).short)).toEqual([30]);
});

const pausedFailed = (id) => ({ ...paused(id), run_stats: { ran: 1, first_at: 1, last: { due_at: now - HOUR, state: "failed" } } });

test("pausing a task does not settle what it needs: a waiting run and an unsent one stay on top", () => {
  const waits = { ...paused(40), late_count: 1 };
  const v = scheduledView([pausedFailed(41), row(1), row(2), row(3), waits], { limit: 2 });
  expect(ids(v.short)).toEqual([40, 41]);
  expect(v.waiting).toBe(1);
  expect(v.hiddenPaused).toBe(0);
});

test("a task paused in sight keeps its place only among what fires next, and never hides one that needs the user", () => {
  const before = [row(1), row(2), row(3), row(4), row(5), row(6)];
  const seen = new Map([...before, late(9)].map((t) => [t.id, t]));
  // Paused with nothing pending: where it was.
  expect(ids(scheduledView([row(1), paused(2), row(3), row(4), row(5), row(6)], { limit: 3, seen }).short)).toEqual([1, 2, 3]);
  // Paused, and a run of it now waits: on top, with the count that says so.
  const v = scheduledView([row(1), row(2), row(3), row(4), row(5), { ...paused(6), late_count: 1 }], { limit: 3, seen });
  expect(ids(v.short)).toEqual([6, 1, 2]);
  expect(v.waiting).toBe(1);
  // Its waiting run was skipped before pausing it: no longer above what needs the user.
  const w = scheduledView([row(1), { ...paused(9) }, late(20), late(21)], { limit: 2, seen });
  expect(ids(w.short)).toEqual([20, 21]);
});

test("paused tasks go after what fires, and are counted when hidden", () => {
  const v = scheduledView([paused(1), row(5), paused(2), row(4), row(3)], { limit: 3 });
  expect(ids(v.short)).toEqual([3, 4, 5]);
  expect(v.hiddenPaused).toBe(2);
  expect(dueWords(paused(1), now, "UTC")).toBe("Paused");
});

const sent = (id, last) => once(id, { when: { kind: "once", at: now - HOUR }, next: 0, run_stats: { ran: 1, first_at: 1, last: { due_at: now - HOUR, ...last } } });
const inside = { state: "assigned", session_id: "s", admitted_at: 1 };

test("a once task that fired is going on until its session stops: in sight, never history", () => {
  const list = [row(1), row(2), row(3), sent(60, inside), sent(61, { state: "ready" }), sent(62, { state: "assigned", session_id: "s" }), neverSent(63)];
  const v = scheduledView(list, { limit: 1, sessions: { s: { state: "running" } } });
  expect(ids(v.short)).toEqual([63, 60, 61, 62]);
  expect(v.past).toEqual([]);
  expect(["running", "permission", "idle", "saved"].map((state) => runState(sent(60, inside), { s: { state } }))).toEqual(["running", "running", "", ""]);
  // Not in its session yet: that session's own work is not this run's.
  expect(runState(sent(62, { state: "assigned", session_id: "s" }), { s: { state: "running" } })).toBe("waiting");
  expect(ids(scheduledView(list, { limit: 1, sessions: { s: { state: "idle" } } }).past)).toEqual([60]);
  // A delivery that was called off is not on its way, whatever its session does.
  expect(runState(sent(64, { state: "assigned", session_id: "s", withdrawn: true }), { s: { state: "running" } })).toBe("");
});

test("a once task sent and never finished is history: last, apart, and not among what needs the user", () => {
  const v = scheduledView([neverFinished(50, 9), neverFinished(51, 2), row(1)], { limit: 4 });
  expect(ids(v.short)).toEqual([1]);
  expect(ids(v.past)).toEqual([51, 50]);
  expect(v.hidden).toBe(2);
  expect(ids(scheduledView([neverFinished(50), row(1)], { all: true }).order)).toEqual([1, 50]);
});

test("one task shows alone, none shows nothing, and one row over the limit is not hidden", () => {
  expect(scheduledView([row(1)], { limit: 4 })).toMatchObject({ total: 1, hidden: 0 });
  expect(scheduledView([], { limit: 4 })).toMatchObject({ total: 0, short: [], hidden: 0 });
  expect(scheduledView([row(1, { status: "done" })])).toMatchObject({ total: 0 });
  expect(ids(scheduledView([1, 2, 3, 4, 5].map((i) => row(i)), { limit: 4 }).short)).toEqual([1, 2, 3, 4, 5]);
});

test("everything, by project: every task once, what needs the user first in its own", () => {
  const b = { project_key: "b", project_cwd: "/dev/b" };
  const list = [once(1), row(2), paused(3), neverSent(4), { ...row(5), ...b }, { ...late(6), ...b }, neverFinished(7)];
  const v = scheduledView(list, { all: true, limit: 1 });
  expect(v.groups.map((g) => [g.name, ids(g.rows)])).toEqual([["a", [4, 2, 1, 3]], ["b", [6, 5]]]);
  expect(ids(v.order).sort()).toEqual([1, 2, 3, 4, 5, 6, 7]);
});

test("the next run reads in words within the hour and by the clock after", () => {
  expect(dueWords(once(1, { next: now + 26 * 60000 }), now, "UTC")).toBe("in 26 min");
  expect(dueWords(once(1, { next: now + 2 * HOUR }), now, "UTC")).toBe("Today 12:00");
  expect(dueWords(row(1, { next: now + 23 * HOUR }), now, "UTC")).toBe("Tomorrow 09:00");
});

test("the detail counts one run as one, and shows a cost only when it was measured", () => {
  const stats = { ran: 1, first_at: now, cost_usd: null };
  expect(runTotals(row(1, { run_stats: stats }), "UTC")).toBe("1 run since 28 Dec");
  expect(runTotals(row(1, { run_stats: { ...stats, ran: 2, cost_usd: 1.5 } }), "UTC")).toBe("2 runs since 28 Dec · $1.50");
  expect(runTotals(row(1), "UTC")).toBe("");
});

test("a paused rule names its zone only when it is not the viewer's", () => {
  expect(recurrenceWords(paused(1), "UTC")).toBe("Every day at 09:00");
  expect(recurrenceWords(paused(1), "Europe/Madrid")).toBe("Every day at 09:00 UTC");
});
