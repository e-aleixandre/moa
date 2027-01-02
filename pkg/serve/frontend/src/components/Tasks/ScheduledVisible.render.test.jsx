import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { readFileSync } from "node:fs";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";

// Real render with the real hooks (see Requests.render.test.jsx for why they
// are reloaded from the package file).
const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const { setState, store } = await import("../../data/store.js");
const { AgendaRow, RecurringWatch, ScheduledSection, useScheduledView, __resetScheduledFoldForTests } = await import("./ScheduledVisible.jsx?real-hooks");

const DAY = 86400000;
const now = Date.parse("2026-10-20T10:00:00Z");
const daily = (over = {}) => ({
  id: 39, revision: 3, title: "Count new delivery notes", status: "pending", place: "you",
  project_key: "w", project_cwd: "/dev/winerim-backend", created_by_session_id: "s-old",
  when: { kind: "repeat", rule: { freq: "daily", h: 9, mi: 0 } }, tz: "UTC", next: now + 23 * 3600000, schedule_state: "scheduled",
  run_stats: { ran: 17, first_at: now - 16 * DAY - 3600000, last: { due_at: now - 3600000, state: "done" }, cost_usd: null },
  ...over,
});
const once = (id, over = {}) => ({
  id, revision: 1, title: `Once ${id}`, status: "pending", place: "you", project_key: "w", project_cwd: "/dev/winerim-backend",
  when: { kind: "once", at: now + id * 3600000 }, tz: "UTC", next: now + id * 3600000, schedule_state: "scheduled", ...over,
});

// The store is shared with every other test file in the process: what these
// tests set is put back, and so are the frame globals the real hooks use.
let restore; let root; let saved; let frames;
beforeEach(() => {
  restore = installMiniDom();
  root = document.createElement("div");
  saved = { tasks: store.get().tasks, owners: store.get().owners };
  frames = { raf: globalThis.requestAnimationFrame, caf: globalThis.cancelAnimationFrame, win: globalThis.window };
  // The ⋯ menu measures the room under it.
  globalThis.window ??= { innerHeight: 844 };
  globalThis.requestAnimationFrame ??= (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame ??= (id) => clearTimeout(id);
});
afterEach(() => {
  render(null, root);
  __resetScheduledFoldForTests();
  setState(saved);
  globalThis.requestAnimationFrame = frames.raf;
  globalThis.cancelAnimationFrame = frames.caf;
  if (frames.win === undefined) delete globalThis.window;
  restore();
});
const text = () => root.textContent;
const flush = () => new Promise((r) => setTimeout(r, 0));

const Section = ({ list, phone, single, onSelect }) => h(ScheduledSection, { ...useScheduledView(list, phone), phone, single, onSelect });
const rows = () => root.byClass("sv-row").map((r) => r.byClass("tk-row-title")[0].textContent);
const calls = async (run) => {
  const real = globalThis.fetch;
  const seen = [];
  globalThis.fetch = (url, init = {}) => { seen.push([init.method || "GET", url, init.body ? JSON.parse(init.body) : null]); return Promise.resolve(new Response("{}")); };
  try { await run(); await flush(); await flush(); } finally { globalThis.fetch = real; }
  return seen.filter(([m]) => m !== "GET");
};

test("a row says what, when, how often and where; the rest is in its detail", () => {
  render(h(AgendaRow, { t: daily(), now, tz: "Europe/Madrid" }), root);
  expect(text()).toContain("Count new delivery notes");
  expect(text()).toContain("Tomorrow 11:00");
  expect(text()).toContain("Every day");
  expect(text()).toContain("winerim-backend");
  for (const gone of ["Set by", "runs", "cost", "Last ran"]) expect(text()).not.toContain(gone);
});

test("on the phone a row is the title and one line under it", () => {
  render(h(AgendaRow, { t: daily(), now, tz: "UTC", phone: true }), root);
  expect(root.byClass("tk-row-main")[0].childNodes.length).toBe(2);
  expect(root.byClass("tk-row-meta")[0].textContent).toBe("Tomorrow 09:00·Every day·winerim-backend");
});

test("desktop: Pause and Delete are named buttons, and Delete asks in place first", async () => {
  render(h(AgendaRow, { t: daily(), now, tz: "UTC" }), root);
  expect(root.byClass("sv-act").map((b) => [b.nodeName, b.getAttribute("aria-label")])).toEqual([
    ["button", "Pause Count new delivery notes"], ["button", "Delete Count new delivery notes"],
  ]);
  expect(await calls(() => root.byClass("sv-act")[0].dispatch("click"))).toEqual([["POST", "/api/tasks/39/pause", { revision: 3 }]]);
  expect(await calls(() => root.byClass("is-del")[0].dispatch("click"))).toEqual([]);
  expect(root.byClass("is-del")[0].textContent).toBe("Delete?");
  expect((await calls(() => root.byClass("is-del")[0].dispatch("click"))).map(([m]) => m)).toEqual(["DELETE"]);
});

test("phone: one ⋯ holds Pause and Delete, never opens the task, and Delete asks inside", async () => {
  let opened = 0;
  render(h(AgendaRow, { t: daily(), now, tz: "UTC", phone: true, onSelect: () => { opened++; } }), root);
  const items = () => root.byClass("action-menu-item");
  root.byClass("sv-more-btn")[0].dispatch("click");
  await flush();
  expect(items().map((b) => b.textContent)).toEqual(["Pause", "Delete…"]);
  expect(await calls(() => items()[1].dispatch("click"))).toEqual([]);
  expect(items()[1].textContent).toBe("Delete it for good");
  expect((await calls(() => items()[1].dispatch("click"))).map(([m]) => m)).toEqual(["DELETE"]);
  expect(opened).toBe(0);
});

test("a paused task offers Resume; a once task has nothing to pause", async () => {
  render(h(AgendaRow, { t: daily({ schedule_state: "paused", next: 0 }), now, tz: "UTC" }), root);
  expect(text()).toContain("Paused");
  expect(await calls(() => root.byClass("sv-act")[0].dispatch("click"))).toEqual([["POST", "/api/tasks/39/resume", { revision: 3 }]]);
  render(h(AgendaRow, { t: once(1), now, tz: "UTC" }), root);
  expect(root.byClass("sv-act").length).toBe(1);
});

test("Scheduled shows what needs the user and what fires next; Show more lays out every task by project", async () => {
  setState({ owners: { list: [] } });
  const failed = once(6, { title: "Not sent", when: { kind: "once", at: now - 9 * DAY }, next: 0, schedule_state: "failed" });
  const old = once(7, { title: "Old one", when: { kind: "once", at: now - 9 * DAY }, next: 0 });
  const list = [once(1), once(2), once(3), once(4), once(5), daily({ schedule_state: "late", late_count: 1 }), failed, old];
  render(h(Section, { list, phone: true }), root);
  expect(rows()).toEqual(["Count new delivery notes", "Not sent", "Once 1", "Once 2"]);
  expect(text()).toContain("1 waiting for you");
  expect(text()).toContain("Show 4 more");
  // Amber is only for what needs the user.
  expect(root.byClass("sv-attn").map((n) => n.textContent)).toEqual(["Waiting for you", "Didn't run"]);
  root.byClass("sv-all")[0].dispatch("click");
  await flush();
  expect(rows().sort()).toEqual(list.map((t) => t.title).sort());
  expect(root.byClass("sv-proj-t").map((n) => n.textContent)).toEqual(["winerim-backend7", "Never finished1"]);
  expect(root.byClass("sv-attn").length).toBe(2);
  expect(text()).toContain("Show less");
});

test("one scheduled task has no Show more, none leaves the section out", () => {
  setState({ owners: { list: [] } });
  render(h(Section, { list: [once(1)] }), root);
  expect(rows()).toEqual(["Once 1"]);
  expect(root.byClass("sv-all").length).toBe(0);
  render(h(Section, { list: [] }), root);
  expect(text()).toBe("");
});

test("filtered to a project, rows and groups don't repeat its name", async () => {
  setState({ owners: { list: [] } });
  render(h(Section, { list: Array.from({ length: 9 }, (_, i) => once(i + 1)), single: true }), root);
  expect(text()).not.toContain("winerim-backend");
  root.byClass("sv-all")[0].dispatch("click");
  await flush();
  expect(rows().length).toBe(9);
  expect(text()).not.toContain("winerim-backend");
});

test("For you asks about a recurring task an agent set once it ran 3 times, until it is kept", () => {
  setState({ owners: { list: [] }, tasks: { list: [daily(), daily({ id: 40, title: "Mine", created_by_session_id: "" }), daily({ id: 41, title: "New", run_stats: { ran: 2, first_at: now, cost_usd: null } })], details: {} } });
  render(h(RecurringWatch, {}), root);
  expect(text()).toContain("Running on its own");
  expect(text()).toContain("Count new delivery notes");
  expect(text()).toContain("Keep running");
  expect(text()).not.toContain("Mine");
  expect(text()).not.toContain("New");
  setState({ tasks: { list: [daily({ kept_at: now })], details: {} } });
  render(h(RecurringWatch, {}), root);
  expect(text()).not.toContain("Running on its own");
});

test("B1: RecurringWatch renders from summary recurringWatch on cold start before full list loads", () => {
  setState({ owners: { list: [] }, tasks: { list: [], recurringWatch: [daily()], loaded: false, summaryLoaded: true, details: {} } });
  render(h(RecurringWatch, {}), root);
  expect(text()).toContain("Running on its own");
  expect(text()).toContain("Count new delivery notes");
  expect(text()).toContain("Keep running");
  // Once full list loads, RecurringWatch reads from tasks.list.
  setState({ tasks: { list: [], recurringWatch: [daily()], loaded: true, summaryLoaded: true, details: {} } });
  render(h(RecurringWatch, {}), root);
  expect(text()).not.toContain("Running on its own");
});

test("For you folds Running on its own once more than two ask, and says what to do when opened", async () => {
  setState({ owners: { list: [] }, tasks: { list: [daily(), daily({ id: 42, title: "Second" }), daily({ id: 43, title: "Third" })], details: {} } });
  render(h(RecurringWatch, {}), root);
  expect(text()).toContain("Running on its own · 3");
  expect(text()).toContain("Count new delivery notes · Second · Third");
  expect(text()).not.toContain("Keep running");
  root.byClass("fy-sec-fold")[0].dispatch("click");
  await flush();
  expect(text()).toContain("Keep running");
  expect(text()).toContain("Keep the ones you want; pause or delete the rest.");
  // The cost is shown only when it was measured.
  expect(text()).not.toContain("cost unknown");
});

test("one or two recurring tasks are not folded, and a measured cost is kept", () => {
  setState({ owners: { list: [] }, tasks: { list: [daily({ run_stats: { ran: 5, first_at: now - DAY, cost_usd: 1.5 } })], details: {} } });
  render(h(RecurringWatch, {}), root);
  expect(text()).toContain("Keep running");
  expect(text()).toContain("$1.50");
});

test("a task paused in front of the user stays where it was, with Resume on it", () => {
  setState({ owners: { list: [] } });
  const list = [daily({ next: now + 1 }), ...Array.from({ length: 9 }, (_, i) => once(i + 1))];
  render(h(Section, { list }), root);
  const before = rows();
  expect(before[0]).toBe("Count new delivery notes");
  render(h(Section, { list: [daily({ schedule_state: "paused", next: 0 }), ...list.slice(1)] }), root);
  expect(rows()).toEqual(before);
  expect(root.byClass("sv-act")[0].getAttribute("aria-label")).toBe("Resume Count new delivery notes");
});

test("a paused task whose last run was not sent keeps its amber, and Resume", () => {
  const last = { due_at: now - 3600000, state: "failed" };
  render(h(AgendaRow, { t: daily({ schedule_state: "paused", next: 0, run_stats: { ran: 3, first_at: 1, last } }), now, tz: "UTC" }), root);
  expect(root.byClass("sv-attn").map((n) => n.textContent)).toEqual(["Last run not sent"]);
  expect(root.byClass("sv-due")[0].textContent).toBe("Paused");
  expect(root.byClass("sv-act")[0].getAttribute("aria-label")).toBe("Resume Count new delivery notes");
});

test("a once task going on says so, and says Waiting to start before it gets in", () => {
  const at = now - 60000;
  const t = (last) => once(1, { when: { kind: "once", at }, next: 0, run_stats: { ran: 1, first_at: at, last: { due_at: at, state: "assigned", session_id: "s", ...last } } });
  const row1 = (last, state) => { render(h(AgendaRow, { t: t(last), now, tz: "UTC", sessions: { s: { state } } }), root); return root.byClass("sv-going").map((n) => n.textContent); };
  expect(row1({ admitted_at: at }, "running")).toEqual(["Running"]);
  expect(row1({}, "running")).toEqual(["Waiting to start"]);
  expect(row1({ admitted_at: at }, "idle")).toEqual([]);
});

for (const phone of [false, true]) {
  test(`Delete's question is about the task as it was read${phone ? ", in the phone's menu" : ""}`, async () => {
    const show = (over) => render(h(AgendaRow, { t: daily(over), now, tz: "UTC", phone }), root);
    const button = () => (phone ? root.byClass("action-menu-item")[1] : root.byClass("is-del")[0]);
    const asking = () => /for good|Delete\?/.test(button().textContent);
    show();
    if (phone) { root.byClass("sv-more-btn")[0].dispatch("click"); await flush(); }
    button().dispatch("click");
    await flush();
    expect(asking()).toBe(true);
    show({ revision: 4 });
    expect(asking()).toBe(false);
    expect(await calls(() => button().dispatch("click"))).toEqual([]);
    expect(asking()).toBe(true);
    show({ id: 40, revision: 4 });
    expect(asking()).toBe(false);
  });
}

test("the menu hands the focus back to its ⋯, so a failed action leaves the keyboard on the row", async () => {
  const real = globalThis.fetch;
  render(h(AgendaRow, { t: daily(), now, tz: "UTC", phone: true }), root);
  const more = root.byClass("sv-more-btn")[0];
  let focused = 0;
  more.focus = () => { focused++; };
  more.dispatch("click");
  await flush();
  const pause = root.byClass("action-menu-item")[0];
  const had = document.activeElement;
  document.activeElement = pause;
  globalThis.fetch = () => Promise.resolve(new Response("boom", { status: 500 }));
  try { pause.dispatch("click"); await flush(); await flush(); } finally { globalThis.fetch = real; document.activeElement = had; }
  expect(focused).toBe(1);
});

test("the screens hand the list over unsorted: scheduledView is the only order", () => {
  for (const f of ["TasksScreen", "MobileTasksView"]) {
    expect(readFileSync(new URL(`./${f}.jsx`, import.meta.url), "utf8")).not.toContain("scheduledRows");
  }
});

test("the detail's Skip next and Run now act on the run on screen", async () => {
  const { SchedDetail } = await import("./Scheduled.jsx?real-hooks");
  const t = daily();
  setState((s) => ({ owners: { list: [] }, tasks: { ...s.tasks, list: [t], details: { 39: t } } }));
  const real = globalThis.fetch;
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify(t)));
  try {
    render(h(SchedDetail, { taskId: 39 }), root);
    await flush();
  } finally { globalThis.fetch = real; }
  const press = (label) => calls(() => root.byClass("zl-ask-btn").find((b) => b.textContent === label).dispatch("click"));
  expect(await press("Skip next")).toEqual([["POST", "/api/tasks/39/skip", { revision: 3, due_at: t.next }]]);
  expect(await press("Run now")).toEqual([["POST", "/api/tasks/39/run-now", { revision: 3, due_at: t.next }]]);
});
