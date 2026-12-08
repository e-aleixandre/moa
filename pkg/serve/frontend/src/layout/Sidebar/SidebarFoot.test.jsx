import { test, expect } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { SidebarDoors, SidebarFoot, shortVersion } from "./Sidebar.jsx";
import { AboutVersion } from "../../components/GlobalSettings/GlobalSettings.jsx";

// SidebarFoot and AboutVersion are plain function components (no hooks), so
// they are called directly and walked as vnode trees.
function walk(node, out = []) {
  if (node == null || typeof node !== "object") { if (node != null) out.push(node); return out; }
  if (Array.isArray(node)) { node.forEach((n) => walk(n, out)); return out; }
  out.push(node);
  walk(node.props?.children, out);
  return out;
}
const texts = (tree) => walk(tree).filter((n) => typeof n === "string" || typeof n === "number").join(" ");
const elements = (tree) => walk(tree).filter((n) => typeof n === "object" && n.props);
const cls = (n) => String(n.props.class || "");

const withUpdate = { current: "v0.42.0-19-gfc45cedc", latest: "v0.44.0", update_available: true };
const noUpdate = { current: "v0.44.0", latest: "v0.44.0", update_available: false };
const foot = (version) => SidebarFoot({ onSettings() {}, version });
const doors = (over = {}) => SidebarDoors({ forYou: { n: 2, onOpen() {} }, inboxVisible: true, onInbox() {}, onTasks() {}, ...over });
const gear = (tree) => elements(tree).find((n) => cls(n).includes("zl-gear"));

test("the foot holds Settings and the short version, and no doors", () => {
  const tree = foot(withUpdate);
  const labels = elements(tree).filter((n) => n.type === "button").map((n) => n.props["aria-label"]);
  expect(labels).toEqual(["Settings, update available: v0.44.0"]);
  const all = texts(tree);
  expect(all).toContain("Settings");
  // Only the leading semver: the build suffix and the newer release stay in Settings.
  expect(all).toContain("v0.42.0");
  expect(all).not.toContain("gfc45cedc");
  expect(all).not.toContain("v0.44.0");
  const ver = elements(tree).find((n) => cls(n).includes("zl-ver"));
  expect(ver.props.title).toBe("v0.42.0-19-gfc45cedc");
});

test("shortVersion takes the leading semver and says nothing without one", () => {
  expect(shortVersion({ current: "v0.49.0" })).toBe("v0.49.0");
  expect(shortVersion({ current: "0.49.0-3-gabc" })).toBe("v0.49.0");
  expect(shortVersion({ current: "dev" })).toBe("");
  expect(shortVersion(null)).toBe("");
  expect(elements(SidebarFoot({ onSettings() {}, version: null })).some((n) => cls(n).includes("zl-ver"))).toBe(false);
});

test("the doors are For you, Events and Tasks; Events and Tasks only when they apply", () => {
  const labels = (tree) => elements(tree).filter((n) => n.type === "button").map((n) => n.props["aria-label"]);
  expect(labels(doors({ inboxCount: 3, tasksCount: 1 }))).toEqual(["Events, 3 waiting", "Tasks, 1 request"]);
  expect(labels(doors({ inboxVisible: false, onTasks: undefined }))).toEqual([]);
  const tree = doors({ inboxOpen: true, tasksOpen: true });
  const btns = elements(tree).filter((n) => n.type === "button");
  expect(btns.map((n) => n.props["aria-pressed"])).toEqual([true, true]);
  expect(btns.every((n) => cls(n).includes("is-on"))).toBe(true);
  expect(elements(tree).some((n) => String(n.type?.name) === "ForYouDoor")).toBe(true);
});

test("the Events and Tasks counts are badges; Tasks keeps its own grey one", () => {
  const tree = doors({ inboxCount: 12, tasksCount: 4 });
  const badge = (c) => elements(tree).find((n) => cls(n).includes(c));
  expect(badge("zl-inbox-n").props.children).toBe("9+");
  expect(badge("tk-door-n").props.children).toBe(4);
});

test("with an update the gear wears a dot and says so in words", () => {
  const g = gear(foot(withUpdate));
  expect(g.props["aria-label"]).toBe("Settings, update available: v0.44.0");
  expect(g.props.title).toBe(g.props["aria-label"]);
  expect(elements(g).some((n) => cls(n).includes("tk-gear-dot"))).toBe(true);
});

test("without an update the gear has no dot and a plain name", () => {
  for (const v of [noUpdate, null]) {
    const g = gear(foot(v));
    expect(g.props["aria-label"]).toBe("Settings");
    expect(g.props.title).toBe("Settings");
    expect(elements(g).some((n) => cls(n).includes("tk-gear-dot"))).toBe(false);
  }
});

test("the phone drawer reuses the same foot and prints no version of its own", () => {
  const dir = dirname(fileURLToPath(import.meta.url));
  const drawer = readFileSync(join(dir, "../mobile/SessionDrawer/SessionDrawer.jsx"), "utf8");
  expect(drawer).toContain('<Sidebar\n            density="phone"');
  expect(drawer).not.toMatch(/version\.(current|latest)|version\?\.(current|latest)/);
  const sidebar = readFileSync(join(dir, "Sidebar.jsx"), "utf8");
  expect(sidebar).toContain("<SidebarFoot");
});

test("Settings › About prints the full version and the update link", () => {
  const tree = AboutVersion({ version: withUpdate });
  const all = texts(tree);
  expect(all).toContain("About");
  expect(all).toContain("v0.42.0-19-gfc45cedc");
  expect(all).toContain("Update available");
  const link = elements(tree).find((n) => n.type === "a");
  expect(link.props.href).toContain("github.com");
  expect(texts(link)).toContain("v0.44.0");
});

test("About without an update shows the version and no update row", () => {
  const tree = AboutVersion({ version: noUpdate });
  expect(texts(tree)).toContain("v0.44.0");
  expect(texts(tree)).not.toContain("Update available");
  // Only the release notes link: no "See vX" link to a newer release.
  expect(elements(tree).filter((n) => n.type === "a").map((n) => texts(n).trim())).toEqual(["Open on GitHub"]);
});

test("providers that need the owner get their own mark and words, apart from the update dot", () => {
  const g = gear(SidebarFoot({ onSettings() {}, version: withUpdate, providerAttention: 1 }));
  expect(g.props["aria-label"]).toBe("Settings, 1 provider needs attention, update available: v0.44.0");
  expect(elements(g).some((n) => cls(n).includes("tk-gear-dot"))).toBe(true);
  const attn = elements(g).find((n) => cls(n).includes("zl-gear-attn"));
  expect(attn.props.children).toBe(1);
  const quiet = gear(SidebarFoot({ onSettings() {}, version: noUpdate, providerAttention: 0 }));
  expect(quiet.props["aria-label"]).toBe("Settings");
  expect(elements(quiet).some((n) => cls(n).includes("zl-gear-attn"))).toBe(false);
});
