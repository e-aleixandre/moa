import { expect } from "bun:test";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../../testing/mini-dom.js";
import { setState } from "../../../data/store.js";
import { closeForYouView } from "../../../data/for-you.js";
import { closeTasksView } from "../../../data/tasks-view.js";
import { MobileConversationScreen } from "./MobileConversationScreen.jsx";
import { MobileEmptyState } from "./MobileEmptyState.jsx";
import { selectMobileChrome } from "./chrome.js";

const restore = installMiniDom();
const root = document.createElement("div");
const create = document.createElementNS;
document.activeElement = document.body;
document.createElementNS = (...args) => {
  const node = create(...args);
  node.focus = () => { document.activeElement = node; };
  node.contains = (el) => node === el || node.all((child) => child === el).length > 0;
  node.querySelector = (selector) => node.all((el) =>
    selector.split(".").slice(1).every((name) => el.className.split(" ").includes(name)))[0];
  return node;
};
globalThis.fetch = async () => Response.json({});
const sessions = {};
const list = Array.from({ length: 16 }, (_, i) => {
  const id = `o${i}`;
  sessions[id] = { id, kind: "owner", state: "saved", updated: i + 1 };
  return { id, name: `Owner ${i}`, session_id: id };
});
const state = { isMobile: true, sessionsLoaded: true, sessions, owners: { list } };
const button = (label) => root.all((n) => n.localName === "button" && n.getAttribute("aria-label") === label)[0];

function checkOwners() {
  const calls = [];
  act(() => render(h(MobileEmptyState, {
    chrome: selectMobileChrome(state), onOwner: (owner) => calls.push(owner.session_id),
  }), root));
  const owners = () => root.byClass("mhome-owners")[0].childNodes;
  expect(owners().map((n) => n.textContent)).toEqual(["Owner 15", "Owner 14", "Owner 13", "Owner 12"]);
  expect(button("All 16 owners").getAttribute("aria-expanded")).toBe("false");
  act(() => button("All 16 owners").dispatch("click"));
  expect(button("Show less").getAttribute("aria-expanded")).toBe("true");
  expect(owners()).toHaveLength(16);
  owners()[15].dispatch("click");
  act(() => button("Show less").dispatch("click"));
  expect(owners()).toHaveLength(4);
  expect(calls).toEqual(["o0"]);
}

function checkPlace(name) {
  setState(state);
  act(() => render(h(MobileConversationScreen), root));
  const door = button(name);
  const home = root.byClass("mhome")[0];
  door.focus();
  act(() => door.dispatch("click"));
  expect(home.parentNode.getAttribute("inert")).not.toBeNull();
  const place = root.byClass("minbox")[0];
  expect(place.getAttribute("aria-label")).toBe(name);
  expect(document.activeElement).toBe(place);
  document.activeElement = document.body;
  act(name === "Tasks" ? closeTasksView : closeForYouView);
  expect(home.parentNode.getAttribute("inert")).toBeNull();
  expect(document.activeElement).toBe(door);
  act(() => button("All 16 owners").dispatch("click"));
  expect(button("Show less").getAttribute("aria-expanded")).toBe("true");
}

try {
  const scenario = process.argv[2];
  if (scenario === "owners") checkOwners();
  else checkPlace(scenario);
} finally {
  act(() => render(null, root));
  restore();
}
