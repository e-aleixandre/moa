import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";

const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const { setState, store } = await import("../../data/store.js");
const { TasksScreen } = await import("./TasksScreen.jsx?real-hooks");
const { __resetScheduledFoldForTests } = await import("./ScheduledVisible.jsx?real-hooks");
const SA = await import("../../data/session-actions.js");
const TK = await import("../../data/tasks.js?scheduled-delta-live");

const tick = (ms = 20) => new Promise((r) => setTimeout(r, ms));

let restoreDom;
let root;
let savedState;
let savedGlobals;

beforeEach(() => {
  restoreDom = installMiniDom();
  root = document.createElement("div");
  savedState = {
    tasks: store.get().tasks,
    owners: store.get().owners,
    sessions: store.get().sessions,
    activeSession: store.get().activeSession,
  };
  savedGlobals = {
    fetch: globalThis.fetch,
    WebSocket: globalThis.WebSocket,
    location: globalThis.location,
    localStorage: globalThis.localStorage,
    raf: globalThis.requestAnimationFrame,
    caf: globalThis.cancelAnimationFrame,
    win: globalThis.window,
  };
  globalThis.window ??= { innerHeight: 844 };
  globalThis.requestAnimationFrame ??= (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame ??= (id) => clearTimeout(id);
  globalThis.location = { protocol: "http:", host: "moa.test" };
  globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {}, length: 0, key: () => null };
});

afterEach(() => {
  SA.stopPolling();
  render(null, root);
  __resetScheduledFoldForTests();
  setState(savedState);
  globalThis.fetch = savedGlobals.fetch;
  globalThis.WebSocket = savedGlobals.WebSocket;
  globalThis.location = savedGlobals.location;
  globalThis.localStorage = savedGlobals.localStorage;
  globalThis.requestAnimationFrame = savedGlobals.raf;
  globalThis.cancelAnimationFrame = savedGlobals.caf;
  if (savedGlobals.win === undefined) delete globalThis.window;
  restoreDom();
});

test("Tasks moves a once scheduled task from upcoming -> Waiting to start -> Running -> history (Never finished) over incremental deltas without reloading", async () => {
  const now = Date.now();
  const sockets = [];
  globalThis.WebSocket = class {
    constructor(url) {
      this.url = url;
      this.readyState = 1;
      sockets.push(this);
    }
    push(msg) {
      this.onmessage?.({ data: JSON.stringify(msg) });
    }
    close() {
      this.readyState = 3;
    }
  };

  let sessRev = 1;
  const sessEntries = new Map();
  const putSession = (info) => {
    sessRev++;
    sessEntries.set(info.id, { info: { id: info.id, title: info.id, cwd: "/dev/moa", server_instance: "inst", ...info }, at: sessRev });
  };

  let taskSyncRev = 1;
  let dbRev = 1;
  const taskEntries = new Map();
  const putTask = (rec) => {
    taskSyncRev++;
    dbRev++;
    taskEntries.set(rec.id, { rec, at: taskSyncRev });
  };

  const sessionReqs = [];
  const taskReqs = [];

  globalThis.fetch = async (url, opts = {}) => {
    const u = String(url);
    if (u.startsWith("/api/sessions?")) {
      const since = opts?.headers?.["X-Moa-Sessions-Since"] || "";
      sessionReqs.push(since ? "delta" : "full");
      const sinceNum = Number(since.split(":").pop() || 0);
      const all = [...sessEntries.values()];
      const body = sinceNum
        ? { delta: true, revision: `inst:owners:${sessRev}`, upserted: all.filter((e) => e.at > sinceNum).map((e) => e.info), deleted: [] }
        : all.map((e) => e.info);
      return new Response(JSON.stringify(body), { headers: { "X-Moa-Sessions-Rev": `inst:owners:${sessRev}` } });
    }
    if (u.startsWith("/api/tasks?")) {
      const since = opts?.headers?.["X-Moa-Tasks-Since"] || "";
      taskReqs.push(since ? "delta" : "full");
      const sinceNum = Number(since.split(":").pop() || 0);
      const all = [...taskEntries.values()];
      const body = sinceNum
        ? { delta: true, sync_rev: `inst:owners:${taskSyncRev}`, revision: dbRev, counts: {}, upserted: all.filter((e) => e.at > sinceNum).map((e) => e.rec), deleted: [] }
        : { tasks: all.map((e) => e.rec), revision: dbRev, counts: {} };
      return new Response(JSON.stringify(body), { headers: { "X-Moa-Tasks-Rev": `inst:owners:${taskSyncRev}` } });
    }
    if (u === "/api/tasks/projects") return Response.json({ projects: [] });
    if (u === "/api/owners") return Response.json([]);
    if (u === "/api/for-you") return Response.json({ items: [], news: [] });
    return Response.json({});
  };

  putSession({ id: "s1", title: "Worker s1", state: "idle" });
  const baseOnce = (id, title, over = {}) => ({
    id,
    revision: 1,
    title,
    status: "pending",
    place: "you",
    project_key: "moa",
    project_cwd: "/dev/moa",
    when: { kind: "once", at: now + 60000 },
    tz: "UTC",
    next: now + 60000,
    schedule_state: "scheduled",
    ...over,
  });
  putTask(baseOnce(1, "Deploy nightly"));
  putTask(baseOnce(2, "Held digest"));

  setState({ sessions: {}, tasks: undefined, owners: { list: [], loaded: true }, activeSession: null, isMobile: false });
  await SA.loadSessions();
  SA.startPolling();
  TK.startTasksSync(SA.invalidateRoster);
  const ws = sockets.find((s) => s.url.includes("/api/tasks/ws"));
  ws.push({ type: "tasks_changed", revision: dbRev });
  await tick(40);

  render(h(TasksScreen, {}), root);
  await tick(20);

  const goingBadges = () => root.byClass("sv-going").map((n) => n.textContent);
  const rowTitles = () => root.byClass("sv-row").map((r) => r.byClass("tk-row-title")[0].textContent);

  expect(rowTitles()).toEqual(["Deploy nightly", "Held digest"]);
  expect(goingBadges()).toEqual([]);

  // 1. Task #1 fires and is assigned to s1, not yet admitted -> delta updates it to "Waiting to start":
  const firedAt = now - 5000;
  putTask(baseOnce(1, "Deploy nightly", {
    when: { kind: "once", at: firedAt },
    next: 0,
    run_stats: { ran: 1, first_at: firedAt, last: { due_at: firedAt, state: "assigned", session_id: "s1" } },
  }));
  ws.push({ type: "tasks_changed", revision: dbRev });
  await tick(320);

  expect(taskReqs.at(-1)).toBe("delta");
  expect(goingBadges()).toEqual(["Waiting to start"]);

  // 2. Run is admitted into s1 (admitted_at set, even without changing task.revision!) AND s1 starts running -> "Running":
  putTask(baseOnce(1, "Deploy nightly", {
    when: { kind: "once", at: firedAt },
    next: 0,
    run_stats: { ran: 1, first_at: firedAt, last: { due_at: firedAt, state: "assigned", session_id: "s1", admitted_at: firedAt + 500 } },
  }));
  putSession({ id: "s1", title: "Worker s1", state: "running" });
  ws.push({ type: "tasks_changed", revision: dbRev });
  await tick(320);

  expect(taskReqs.at(-1)).toBe("delta");
  expect(sessionReqs.at(-1)).toBe("delta");
  expect(goingBadges()).toEqual(["Running"]);

  // 3a. Session s1 finishes its turn to idle without closing the task -> moves from "Running" to history ("Never finished"):
  putSession({ id: "s1", title: "Worker s1", state: "idle" });
  ws.push({ type: "roster_changed" });
  await tick(320);

  expect(sessionReqs.at(-1)).toBe("delta");
  expect(goingBadges()).toEqual([]);
  expect(rowTitles()).toEqual(["Held digest"]);
  expect(root.textContent).toContain("Show 1 more");

  // 3b. Task #2 fires as held ("Waiting to start"), then its held delivery is withdrawn (withdrawn: true) -> moves to history too:
  putTask(baseOnce(2, "Held digest", {
    when: { kind: "once", at: firedAt + 1000 },
    next: 0,
    run_stats: { ran: 1, first_at: firedAt + 1000, last: { due_at: firedAt + 1000, state: "assigned", session_id: "s1" } },
  }));
  ws.push({ type: "tasks_changed", revision: dbRev });
  await tick(200);
  expect(goingBadges()).toEqual(["Waiting to start"]);

  putTask(baseOnce(2, "Held digest", {
    when: { kind: "once", at: firedAt + 1000 },
    next: 0,
    run_stats: { ran: 1, first_at: firedAt + 1000, last: { due_at: firedAt + 1000, state: "assigned", session_id: "s1", withdrawn: true } },
  }));
  ws.push({ type: "tasks_changed", revision: dbRev });
  await tick(200);
  expect(goingBadges()).toEqual([]);

  // Expand "Show 2 more" -> both sit under "Never finished":
  root.byClass("sv-all")[0].dispatch("click");
  await tick(20);
  expect(root.byClass("sv-proj-t").map((n) => n.textContent)).toEqual(["Never finished2"]);
  expect(rowTitles()).toEqual(["Held digest", "Deploy nightly"]);
});
