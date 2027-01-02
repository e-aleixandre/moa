import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";

const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);

const { setState, store, TASKS_INITIAL } = await import("../../data/store.js");
const { endListVisit } = await import("../../data/tasks.js");
const { TasksScreen } = await import("./TasksScreen.jsx?seen-test");
const { MobileTasksView } = await import("./MobileTasksView.jsx?seen-test");

let restore;
let root;
let saved;
let origFetch;
let origStorage;
const storageMap = new Map();

const flush = () => new Promise((r) => setTimeout(r, 50));

beforeEach(() => {
  restore = installMiniDom();
  root = document.createElement("div");
  saved = { tasks: store.get().tasks, owners: store.get().owners, sessions: store.get().sessions };
  origFetch = globalThis.fetch;
  origStorage = globalThis.localStorage;
  storageMap.clear();
  globalThis.localStorage = {
    getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
    setItem: (k, v) => storageMap.set(k, String(v)),
    removeItem: (k) => storageMap.delete(k),
  };
  // Keep initial ensureTasksLoaded / loadTaskProjects pending so loaded stays false.
  globalThis.fetch = () => new Promise(() => {});
  setState({
    owners: { list: [] },
    sessions: {},
    tasks: { ...TASKS_INITIAL, loaded: false, summaryLoaded: true },
  });
});

afterEach(async () => {
  render(null, root);
  await flush();
  endListVisit("");
  globalThis.fetch = origFetch;
  globalThis.localStorage = origStorage;
  setState(saved);
  restore();
});

test("Regression 8: TasksScreen does not call markListSeen before tasks.loaded becomes true", async () => {
  render(h(TasksScreen, {}), root);
  await flush();
  expect(storageMap.get("moa-tasks-seen-at")).toBeUndefined();
  expect(store.get().tasks.marks?.[""]).toBeUndefined();

  setState((s) => ({ tasks: { ...s.tasks, loaded: true } }));
  render(h(TasksScreen, {}), root);
  await flush();
  expect(Number(storageMap.get("moa-tasks-seen-at"))).toBeGreaterThan(0);
  expect(store.get().tasks.marks?.[""]).toBeGreaterThan(0);
});

test("Regression 8: MobileTasksView does not call markListSeen before tasks.loaded becomes true", async () => {
  render(h(MobileTasksView, { onBack: () => {} }), root);
  await flush();
  expect(storageMap.get("moa-tasks-seen-at")).toBeUndefined();
  expect(store.get().tasks.marks?.[""]).toBeUndefined();

  setState((s) => ({ tasks: { ...s.tasks, loaded: true } }));
  render(h(MobileTasksView, { onBack: () => {} }), root);
  await flush();
  expect(Number(storageMap.get("moa-tasks-seen-at"))).toBeGreaterThan(0);
  expect(store.get().tasks.marks?.[""]).toBeGreaterThan(0);
});
