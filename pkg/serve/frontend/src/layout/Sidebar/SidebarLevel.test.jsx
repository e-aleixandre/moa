import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";
import { setState } from "../../data/store.js";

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

test("a saved session with an open question stays in the list", () => {
  show({ saved: [parked("q", { state: "permission" }), parked("b")] });
  expect(rows("sl-root")).toEqual(["Title q, requires permission"]);
  expect(doors()).toEqual(["Saved sessions, 1"]);
});

test("a closed owner with a session that needs you says so on the door, and comes first", async () => {
  const child = { id: "k", state: "permission", updated: 1 };
  show({ owners: [owner("bodega", { updated: 9 }), owner("cocina", { children: [child], waitingCount: 1 })] });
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

/* ── What needs you is still said inside ─────────────────────────────────── */

const back = () => root.byClass("sl-back")[0].getAttribute("aria-label");
const stopped = () => root.byClass("sl-stopped").map((n) => n.textContent);

test("inside a level, an error elsewhere stays in the head, apart from For you's number", async () => {
  const roster = { active: [session("a"), session("b")], saved: [parked("c")], owners: [owner("bodega")] };
  show(roster);
  await open("Saved sessions, 1");
  expect(back()).toBe("Back");
  expect(stopped()).toEqual([]);
  const failed = session("b", { state: "error", brief: "Stopped with an error", briefTone: "red" });
  show({ ...roster, active: [session("a"), failed] });
  expect(stopped()).toEqual(["1 stopped with an error"]);
  expect(back()).toBe("Back, 1 stopped with an error");
  expect(root.byClass("sl-back-n")).toHaveLength(0);
  // One of a closed owner's sessions, which the list only says on the door.
  show({ ...roster, active: [session("a"), failed], owners: [owner("bodega", { children: [{ id: "k", state: "error", updated: 1 }] })] });
  expect(stopped()).toEqual(["2 stopped with an error"]);
  show(roster);
  expect(stopped()).toEqual([]);
});

test("an error that also asks counts once, in For you; an owner's own error stands for its sessions'", async () => {
  setState({ forYou: { items: [{ id: "q", kind: "ask" }], news: [], loaded: true } });
  try {
    show({
      active: [session("a", { state: "error", brief: "Needs your answer", briefTone: "yellow" })],
      saved: [parked("c")],
      owners: [owner("bodega", { session_state: "error", children: [{ id: "k", state: "error", updated: 1 }] })],
    });
    await open("Saved sessions, 1");
    expect(back()).toBe("Back, 1 waiting on you, 1 stopped with an error");
  } finally {
    setState({ forYou: { items: [], news: [], loaded: false } });
  }
});

/* ── The long list ───────────────────────────────────────────────────────── */

// layout — the geometry and the focus mini-dom leaves out: rows of 54px in a
// 540px list, an end that is seen when it is near, and an active element that
// falls to the body when it leaves the page, as in a browser.
function layout() {
  const proto = Object.getPrototypeOf(root);
  const old = Object.getOwnPropertyDescriptors(proto);
  const observers = new Set();
  let active = null;
  const list = () => root.byClass("sl-list")[0];
  Object.defineProperties(proto, {
    isConnected: { configurable: true, get() { return document.body.contains(this); } },
    focus: { configurable: true, writable: true, value() { active = this; } },
    getBoundingClientRect: {
      configurable: true, writable: true,
      value() {
        if (this === list()) return { top: 0, bottom: 540 };
        if (!list()?.contains(this)) return { top: 0, left: 0, right: 0, bottom: 0, width: 0, height: 0 };
        const top = list().byClass("zl-session").indexOf(this) * 54 - list().scrollTop;
        return { top, bottom: top + 54 };
      },
    },
  });
  Object.defineProperty(document, "activeElement", { configurable: true, get: () => (active?.isConnected ? active : document.body) });
  const observer = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver = class {
    constructor(fn) { this.fn = fn; }
    observe() { observers.add(this); }
    disconnect() { observers.delete(this); }
  };
  return {
    list,
    titles: () => list().byClass("zl-row").map((n) => n.getAttribute("aria-label")),
    rowOf: (title) => list().byClass("zl-row").find((n) => n.getAttribute("aria-label") === title),
    top: (title) => list().byClass("zl-session").findIndex((n) => n.byClass("zl-row")[0].getAttribute("aria-label") === title) * 54 - list().scrollTop,
    nearEnd: async () => { for (const o of [...observers]) o.fn([{ isIntersecting: true }]); await tick(); },
    restore() {
      for (const k of ["isConnected", "focus", "getBoundingClientRect"]) {
        if (old[k]) Object.defineProperty(proto, k, old[k]); else delete proto[k];
      }
      if (observer) globalThis.IntersectionObserver = observer; else delete globalThis.IntersectionObserver;
    },
  };
}

const many = (n) => Array.from({ length: n }, (_, i) => parked(`s${i}`));
const menus = { onCloseSession() {}, onReopenSession() {}, onDeleteSession() {} };

test("a long list draws a page, grows at its end and never takes a row away", async () => {
  const page = layout();
  try {
    show({ saved: many(4785) });
    await open("Saved sessions, 4,785");
    const first = page.list().byClass("zl-session")[0];
    expect(page.titles()).toHaveLength(48);
    expect(first.getAttribute("aria-setsize")).toBe("4785");
    await page.nearEnd();
    await page.nearEnd();
    expect(page.titles()).toHaveLength(144);
    page.list().scrollTop = 5000;
    page.list().dispatch("scroll");
    await tick(20);
    expect(first.isConnected).toBe(true);
    // One more above pushes the last one down, not out.
    show({ saved: [parked("new"), ...many(4785)] });
    expect(page.titles()).toHaveLength(145);
    expect(page.titles().at(-1)).toBe("Title s143");
  } finally { page.restore(); }
});

test("a row that arrives above does not move what is on screen; at the top it is seen", async () => {
  const page = layout();
  try {
    show({ saved: many(100) });
    await open("Saved sessions, 100");
    page.list().scrollTop = 1000;
    const was = page.top("Title s20");
    show({ saved: [parked("new"), ...many(100)] });
    expect(page.top("Title s20")).toBe(was);
    // One that only changes place does not take the scroll along.
    const moved = many(100);
    moved.unshift(...moved.splice(19, 1));
    show({ saved: [parked("new"), ...moved] });
    expect(page.top("Title s22")).toBe(was + 2 * 54);
    page.list().scrollTop = 0;
    show({ saved: [parked("newer"), parked("new"), ...moved] });
    expect(page.list().scrollTop).toBe(0);
    expect(page.top("Title newer")).toBe(0);
  } finally { page.restore(); }
});

test("when the focused row goes, the next one takes the focus; with none, the filter", async () => {
  const page = layout();
  try {
    const all = many(4);
    show({ ...menus, saved: all });
    await open("Saved sessions, 4");
    page.list().byClass("session-card-menu-button")[1].focus();
    show({ ...menus, saved: all.filter((s) => s.id !== "s1") });
    expect(document.activeElement).toBe(page.rowOf("Title s2"));
    page.rowOf("Title s3").focus();
    show({ ...menus, saved: [all[0]] });
    expect(document.activeElement).toBe(page.rowOf("Title s0"));
    show({ ...menus, saved: [] });
    expect(document.activeElement).toBe(root.byClass("field-input")[0]);
  } finally { page.restore(); }
});

test("the menu gives the focus back to its row before it goes", async () => {
  const page = layout();
  try {
    show({ ...menus, saved: many(2) });
    await open("Saved sessions, 2");
    const button = page.list().byClass("session-card-menu-button")[0];
    button.dispatch("click");
    await tick(60);
    const copy = page.list().byClass("action-menu-item")[1];
    copy.focus();
    copy.dispatch("click");
    expect(document.activeElement).toBe(button);
  } finally { page.restore(); }
});

test("a press on nothing keeps the focus in the level, where Escape works", async () => {
  show({ saved: [parked("a")] });
  await open("Saved sessions, 1");
  expect(root.byClass("sl-level")[0].getAttribute("tabIndex")).toBe("-1");
});

test("on the phone, the finger that held a row no longer drags the level", async () => {
  show({ ...menus, density: "phone", saved: many(3) });
  await open("Saved sessions, 3");
  const level = root.byClass("sl-level")[0];
  const fire = (node, type, event) => {
    for (const [t, fns] of Object.entries(node.listeners)) if (t.toLowerCase() === type) fns.forEach((fn) => fn.call(node, { type: t, target: node, ...event }));
  };
  const touch = (x) => ({ touches: [{ clientX: x, clientY: 200 }] });
  const held = level.byClass("zl-session")[0];
  fire(level, "touchstart", touch(60));
  fire(level, "touchmove", touch(110));
  expect(level.style.transform).toBe("translateX(50px)");
  fire(level, "touchcancel", {});
  await tick(320);
  fire(level, "touchstart", touch(60));
  fire(held, "contextmenu", { preventDefault() {} });
  fire(level, "touchmove", touch(260));
  expect(level.style.transform).toBe("");
});
