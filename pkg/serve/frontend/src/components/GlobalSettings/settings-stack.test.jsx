import { test, expect, mock, afterEach, beforeEach } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";

// The phone's Settings is a two-level navigation stack: the page on top slides
// back to reveal the page that pushed it, mounted behind it — the index under a
// group, a group under one of its pages — and never the conversation.
const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const { store, setState } = await import("../../data/store.js");
const { MODEL_CATALOG_IDLE } = await import("../../data/model-catalog.js");
const { GlobalSettings } = await import("./GlobalSettings.jsx?settings-stack");

const origFetch = globalThis.fetch;
const origRaf = globalThis.requestAnimationFrame;
const origCaf = globalThis.cancelAnimationFrame;
// Without a requestAnimationFrame at load, preact/hooks runs effects up to
// 100ms after a render, so every step waits past that.
const tick = (ms = 120) => new Promise((r) => setTimeout(r, ms));
let uninstall = null;
let savedCatalog = null;
let root = null;
let hadWindow = false;

beforeEach(() => {
  uninstall = installMiniDom();
  savedCatalog = store.get().modelCatalog;
  setState({ modelCatalog: MODEL_CATALOG_IDLE });
  globalThis.requestAnimationFrame = (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame = (id) => clearTimeout(id);
  hadWindow = "window" in globalThis;
  globalThis.window ??= { innerWidth: 390 };
  globalThis.fetch = () => Promise.resolve(new Response("{}", { status: 200 }));
  root = globalThis.document.createElement("div");
  globalThis.document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  globalThis.fetch = origFetch;
  globalThis.requestAnimationFrame = origRaf;
  globalThis.cancelAnimationFrame = origCaf;
  setState({ modelCatalog: savedCatalog, placeSub: false });
  if (!hadWindow) delete globalThis.window;
  uninstall();
});

const layers = () => root.byClass("zl-set-layer").map((n) => ({
  page: n.getAttribute("data-page"),
  top: n.className.includes("is-top"),
  node: n,
}));

// The touch handlers preact attached, called with a touch at (x, y).
function touch(node, type, x, y = 300) {
  const [name, fns = []] = Object.entries(node.listeners).find(([t]) => t.toLowerCase() === type) || [];
  const event = { type: name, touches: type === "touchend" ? [] : [{ clientX: x, clientY: y }], cancelable: true, preventDefault() {}, target: node };
  fns.forEach((fn) => fn.call(node, event));
}

function withGeometry(node, width = 390) {
  node.getBoundingClientRect = () => ({ left: 0, top: 0, width, height: 844 });
  node.offsetWidth = width;
}

async function openGroup(label) {
  const row = root.all((n) => n.localName === "button" && n.className.includes("zl-set-group") && n.textContent.includes(label))[0];
  expect(row).toBeTruthy();
  row.dispatch("click");
  await tick();
}

test("the index alone is the root; opening a group mounts the index behind it", async () => {
  render(h(GlobalSettings, { phone: true, onClose: () => {} }), root);
  await tick();
  expect(layers().map((l) => [l.page, l.top])).toEqual([["root", true]]);

  await openGroup("Conversations");
  expect(layers().map((l) => [l.page, l.top])).toEqual([["root", false], ["conversations", true]]);
  const under = layers()[0].node;
  expect(under.className).toContain("is-under");
  expect(under.getAttribute("aria-hidden")).toBe("true");
  expect(layers()[1].node.className).toContain("is-entering");
});

test("swiping back from a group drags only the group and reveals the index under it", async () => {
  render(h(GlobalSettings, { phone: true, onClose: () => {} }), root);
  await tick();
  await openGroup("Conversations");
  const [{ node: index }, { node: page }] = layers();
  withGeometry(index);
  withGeometry(page);

  touch(page, "touchstart", 6);
  touch(page, "touchmove", 30);
  touch(page, "touchmove", 200);
  // Mid-gesture: the page follows the finger, the index is under it moving
  // into place — the Settings place itself does not move.
  expect(page.style.transform).toBe("translateX(194px)");
  // The finger owns the page: a slide-in still running cannot override it.
  expect(page.style.animation).toBe("none");
  expect(index.style.transform).toMatch(/^translateX\(-\d/);
  expect(index.style.filter).toMatch(/^brightness\(0\.\d+\)$/);
  const section = root.byClass("zl-set")[0];
  expect(section.style.transform || "").toBe("");
  expect(layers().map((l) => l.page)).toEqual(["root", "conversations"]);

  touch(page, "touchend", 200);
  await tick(360);
  // The same element that was under is now the index on top: not remounted.
  expect(layers().map((l) => [l.page, l.top])).toEqual([["root", true]]);
  expect(layers()[0].node).toBe(index);
  expect(index.style.transform).toBe("");
  expect(index.className).not.toContain("is-entering");
});

test("a short swipe springs back and leaves the stack as it was", async () => {
  render(h(GlobalSettings, { phone: true, onClose: () => {} }), root);
  await tick();
  await openGroup("Conversations");
  const [{ node: index }, { node: page }] = layers();
  withGeometry(index);
  withGeometry(page);
  touch(page, "touchstart", 6);
  touch(page, "touchmove", 30);
  touch(page, "touchmove", 60);
  await tick(150); // slow: no flick
  touch(page, "touchmove", 61);
  touch(page, "touchend", 61);
  await tick(360);
  expect(layers().map((l) => [l.page, l.top])).toEqual([["root", false], ["conversations", true]]);
  expect(index.style.transform).toBe("");
});

test("the head's ‹ slides the page back to the index the same way", async () => {
  render(h(GlobalSettings, { phone: true, onClose: () => {} }), root);
  await tick();
  await openGroup("Conversations");
  const back = root.all((n) => n.localName === "button" && n.getAttribute("aria-label") === "Back to settings")[0];
  back.dispatch("click");
  // While it slides the index is already there under it.
  expect(layers().map((l) => l.page)).toEqual(["root", "conversations"]);
  await tick(360);
  expect(layers().map((l) => [l.page, l.top])).toEqual([["root", true]]);
});

test("a page inside a group slides back to its group, and the group back to the index", async () => {
  render(h(GlobalSettings, { phone: true, onClose: () => {}, initialPage: "compact-at" }), root);
  await tick();
  expect(layers().map((l) => [l.page, l.top])).toEqual([["conversations", false], ["compact-at", true]]);
  root.all((n) => n.getAttribute("aria-label") === "Back to settings")[0].dispatch("click");
  await tick(360);
  expect(layers().map((l) => [l.page, l.top])).toEqual([["root", false], ["conversations", true]]);
  root.all((n) => n.getAttribute("aria-label") === "Back to settings")[0].dispatch("click");
  await tick(360);
  expect(layers().map((l) => [l.page, l.top])).toEqual([["root", true]]);
});

test("a group Settings opens on directly still has the index under it", async () => {
  render(h(GlobalSettings, { phone: true, onClose: () => {}, initialPage: "providers-models" }), root);
  await tick();
  expect(layers().map((l) => [l.page, l.top])).toEqual([["root", false], ["providers-models", true]]);
});

test("the index has no back gesture of its own: its edge belongs to the drawer", async () => {
  render(h(GlobalSettings, { phone: true, onClose: () => {} }), root);
  await tick();
  const [{ node: index }] = layers();
  expect(Object.keys(index.listeners).some((t) => t.toLowerCase().startsWith("touch"))).toBe(false);
  expect(store.get().placeSub).toBe(false);
  await openGroup("Conversations");
  expect(store.get().placeSub).toBe(true);
});

test("a push never scrolls the stack sideways to focus the incoming title", () => {
  const read = (p) => require("node:fs").readFileSync(new URL(p, import.meta.url), "utf8");
  expect(read("./GlobalSettings.jsx")).toContain(".current?.focus?.({ preventScroll: true })");
  expect(read("./GlobalSettings.css")).toMatch(/\.zl-set\.is-phone \{[^}]*overflow: clip;/);
});
