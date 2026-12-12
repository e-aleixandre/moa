import { afterEach, beforeEach, expect, mock, spyOn, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../../testing/mini-dom.js";
import * as drawer from "../../../data/drawer.js";
import { setState, store } from "../../../data/store.js";
import { selectMobileChrome } from "./chrome.js";

// Other suites stub the hooks; expanding the list needs a real re-render.
const hooks = { ...(await import("../../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => hooks);
const { MobileEmptyState } = await import("./MobileEmptyState.jsx?real-hooks");

let restore, root;
beforeEach(() => {
  restore = installMiniDom();
  root = document.createElement("div");
});
afterEach(() => { render(null, root); restore(); });

function mount(count, saved = 0) {
  const sessions = {};
  const list = Array.from({ length: count }, (_, i) => {
    const id = `o${i}`;
    sessions[id] = { id, kind: "owner", state: "saved", updated: i + 1 };
    return { id, name: `Owner ${i}`, session_id: id };
  });
  for (let i = 0; i < saved; i++) {
    const id = `s${i}`;
    sessions[id] = { id, title: `Session ${i}`, cwd: "/home/me/dev/moa/main", state: "saved", updated: i + 1 };
  }
  const chrome = selectMobileChrome({ sessions, owners: { list }, isMobile: true });
  const calls = [];
  render(h(MobileEmptyState, {
    chrome,
    onSelect: (id) => calls.push(id),
    onOwner: (o) => calls.push(o.session_id),
    onNew: () => calls.push("new"),
    onQuick: () => calls.push("quick"),
  }), root);
  return calls;
}
const buttons = () => root.all((n) => n.localName === "button");
const button = (label) => buttons().find((n) => (n.getAttribute("aria-label") || n.textContent).trim() === label);
const owners = () => buttons().filter((n) => n.getAttribute("aria-label")?.includes("project owner"));
const toggle = () => buttons().find((n) => n.getAttribute("aria-expanded") !== null);

test("first use: no empty groups, and both New session and Quick terminal work without an owner", () => {
  const calls = mount(0);
  expect(owners()).toHaveLength(0);
  expect(root.textContent).not.toContain("Owners");
  expect(root.textContent).not.toContain("Recent sessions");
  expect(button("Open the sidebar")).toBeDefined();
  button("New session").dispatch("click");
  button("Quick terminal").dispatch("click");
  expect(calls).toEqual(["new", "quick"]);
});

test("four owners but no ordinary sessions: every owner is one tap away, no redundant disclosure", () => {
  const calls = mount(4);
  expect(owners()).toHaveLength(4);
  expect(owners()[0].getAttribute("aria-label")).toBe("Owner 3, project owner, closed");
  expect(toggle()).toBeUndefined();
  expect(root.textContent).not.toContain("Welcome");
  owners()[0].dispatch("click");
  expect(calls).toEqual(["o3"]);
});

test("16 owners: one row in recency order, each of the other twelve reachable inline", async () => {
  const calls = mount(16, 411);
  expect(owners().map((n) => n.textContent)).toEqual(["Owner 15", "Owner 14", "Owner 13", "Owner 12"]);
  expect(toggle().getAttribute("aria-expanded")).toBe("false");
  toggle().dispatch("click");
  await Promise.resolve();
  expect(toggle().getAttribute("aria-expanded")).toBe("true");
  expect(owners()).toHaveLength(16);
  owners()[15].dispatch("click");
  toggle().dispatch("click");
  await Promise.resolve();
  expect(owners()).toHaveLength(4);
  expect(calls).toEqual(["o0"]);
});

test("the three recent sessions resume by id and show projects, not raw paths or owner conversations", () => {
  const calls = mount(16, 411);
  expect(root.byClass("zl-row-title").map((n) => n.textContent)).toEqual(["Session 410", "Session 409", "Session 408"]);
  expect(root.byClass("zl-row-path")[0].textContent).toBe("moa");
  expect(root.textContent).not.toContain("dev/");
  expect(button("All 411 sessions")).toBeDefined();
  root.byClass("zl-row")[1].dispatch("click");
  button("Quick terminal").dispatch("click");
  expect(calls).toEqual(["s409", "quick"]);
});

test("no owners with saved sessions: browse opens the list and search opens the palette", () => {
  const { paletteOpen, paletteStep } = store.get();
  const open = spyOn(drawer, "openDrawer").mockImplementation(() => {});
  try {
    setState({ paletteOpen: false });
    mount(0, 3);
    expect(root.textContent).not.toContain("Welcome");
    expect(root.byClass("zl-row")).toHaveLength(3);
    button("All 3 sessions").dispatch("click");
    expect(open).toHaveBeenCalledWith("list");
    button("Search").dispatch("click");
    expect(store.get()).toMatchObject({ paletteOpen: true, paletteStep: "search" });
  } finally {
    open.mockRestore();
    setState({ paletteOpen, paletteStep });
  }
});
