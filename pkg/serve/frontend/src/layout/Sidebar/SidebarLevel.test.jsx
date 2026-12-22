import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";
import { rowWindow } from "../../hooks/useRowWindow.js?sidebar-level";

// What is put away is one level in: the list keeps only what is open, and a
// door leads to the rest. Rendered with the real hooks (see settings-stack).
const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const { Sidebar } = await import("./Sidebar.jsx?sidebar-level");

const tick = (ms = 120) => new Promise((r) => setTimeout(r, ms));
const saved = {};
let uninstall;
let root;

beforeEach(() => {
  uninstall = installMiniDom();
  for (const k of ["window", "requestAnimationFrame", "cancelAnimationFrame"]) saved[k] = globalThis[k];
  globalThis.window ??= {
    innerWidth: 390, innerHeight: 844,
    setTimeout: (...a) => setTimeout(...a), clearTimeout: (id) => clearTimeout(id),
    addEventListener() {}, removeEventListener() {},
  };
  globalThis.requestAnimationFrame = (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame = (id) => clearTimeout(id);
  root = globalThis.document.createElement("div");
  globalThis.document.body.appendChild(root);
});
afterEach(() => {
  render(null, root);
  for (const [k, v] of Object.entries(saved)) { if (v === undefined) delete globalThis[k]; else globalThis[k] = v; }
  uninstall();
});

const session = (id, over = {}) => ({ id, title: `Title ${id}`, state: "idle", cwd: "/home/ana/dev/bistro", updated: 1, ...over });
const parked = (id, over = {}) => session(id, { state: "saved", saved: true, ...over });
const owner = (id, over = {}) => ({ id, name: `Owner ${id}`, session_id: `s-${id}`, session_state: "saved", root: `/home/ana/dev/${id}`, children: [], updated: 1, ...over });
const show = (props) => render(h(Sidebar, { onNewOwner() {}, onSelectSession() {}, onOpenOwner() {}, ...props }), root);
const doors = () => root.byClass("sl-door").map((n) => n.getAttribute("aria-label"));
const rows = (cls) => root.byClass(cls)[0]?.byClass("zl-row").map((n) => n.getAttribute("aria-label")) || [];
const open = async (label) => {
  root.byClass("sl-door").find((n) => n.getAttribute("aria-label") === label).dispatch("click");
  await tick();
};

test("the list holds what is open; closed owners and saved sessions are one door each", () => {
  show({
    active: [session("a")],
    saved: [parked("b"), parked("c")],
    owners: [owner("bistro", { session_state: "idle", updated: Date.now() }), owner("bodega"), owner("cocina")],
  });
  expect(rows("sl-root")).toEqual(["Owner bistro, project owner", "Title a"]);
  expect(doors()).toEqual(["Closed owners, 2", "Saved sessions, 2"]);
});

test("a level lies over the list, which stays mounted but out of reach", async () => {
  show({ active: [session("a")], owners: [owner("bodega", { updated: 1 }), owner("cocina", { updated: 9 })] });
  const list = root.byClass("sl-root")[0];
  await open("Closed owners, 2");
  expect(root.byClass("sl-title")[0].textContent).toBe("Closed owners");
  // The last one used first.
  expect(rows("sl-level").map((l) => l.split(",")[0])).toEqual(["Owner cocina", "Owner bodega"]);
  expect(list.getAttribute("aria-hidden")).toBe("true");
  root.byClass("sl-back")[0].dispatch("click");
  await tick(360);
  expect(root.byClass("sl-level")).toHaveLength(0);
  expect(root.byClass("sl-root")[0]).toBe(list);
  expect(list.getAttribute("aria-hidden")).toBeNull();
});

test("thousands of saved sessions draw only the rows near the screen", async () => {
  show({ saved: Array.from({ length: 4785 }, (_, i) => parked(`s${i}`)) });
  await open("Saved sessions, 4,785");
  const list = root.byClass("sl-rows")[0];
  expect(list.childNodes.length).toBeLessThan(60);
  expect(list.childNodes[0].getAttribute("aria-setsize")).toBe("4785");
});

test("a saved session with an open question stays in the list", () => {
  show({ saved: [parked("q", { state: "permission" }), parked("b")] });
  expect(rows("sl-root")).toEqual(["Title q, requires permission"]);
  expect(doors()).toEqual(["Saved sessions, 1"]);
});

test("a closed owner with a session that needs you says so on the door, and comes first", async () => {
  const child = { id: "k", state: "permission", updated: 1 };
  show({ owners: [owner("bodega", { updated: 9 }), owner("cocina", { children: [child] })] });
  expect(doors()).toEqual(["Closed owners, 2, 1 needs you"]);
  await open("Closed owners, 2, 1 needs you");
  expect(rows("sl-level")[0]).toBe("Owner cocina, project owner, closed, 1 needs you");
});

test("by project: only projects with something open, each with its own saved door", async () => {
  show({
    mode: "project",
    onToggleProject() {},
    active: [session("a")],
    saved: [parked("b"), parked("c", { cwd: "/home/ana/dev/notas" })],
    owners: [owner("bodega")],
  });
  expect(root.byClass("is-proj").map((n) => n.getAttribute("aria-label"))).toEqual(["dev/bistro, 1 open, 1 saved"]);
  expect(doors()).toEqual(["Saved sessions in bistro, 1", "Closed owners, 1", "Saved sessions, 2"]);
  await open("Saved sessions in bistro, 1");
  expect(root.byClass("sl-title")[0].textContent).toBe("bistro");
  expect(rows("sl-level")).toEqual(["Title b"]);
});

test("choosing a session goes back only once it is open", async () => {
  const props = { active: [session("a")], saved: [parked("b")], activeId: "a" };
  show(props);
  await open("Saved sessions, 1");
  root.byClass("sl-level")[0].byClass("zl-row")[0].dispatch("click");
  show({ ...props, activeId: "b" });
  await tick(360);
  // On screen but still saved: it may never open (its folder is gone).
  expect(root.byClass("sl-level")).toHaveLength(1);
  show({ active: [session("b"), session("a")], saved: [], activeId: "b" });
  await tick(420);
  expect(root.byClass("sl-level")).toHaveLength(0);
});

test("the window covers the screen, moves in steps and never passes the end", () => {
  const at = (top, count = 1000) => rowWindow({ top, height: 580, rowHeight: 58, count });
  expect(at(0)).toEqual({ first: 0, last: 28 });
  expect(at(58)).toEqual(at(2 * 58));
  for (const top of [0, 58 * 100 + 7, 58 * 990]) {
    const { first, last } = at(top);
    expect(first * 58).toBeLessThanOrEqual(top);
    expect(last * 58).toBeGreaterThanOrEqual(Math.min(top + 580, 58 * 1000));
  }
  // A filter that leaves less than was scrolled past.
  expect(at(58 * 500, 3)).toEqual({ first: 3, last: 3 });
});
