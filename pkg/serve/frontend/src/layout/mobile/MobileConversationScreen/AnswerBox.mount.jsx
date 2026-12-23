// Run by AnswerBox.test.js in a clean process: the real screen, its real
// hooks, and a keyboard that shrinks either the visual viewport or the page.
import { expect } from "bun:test";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../../testing/mini-dom.js";

installMiniDom();
const heard = {};
document.addEventListener = (t, fn) => { (heard[t] ||= new Set()).add(fn); };
document.removeEventListener = (t, fn) => { heard[t]?.delete(fn); };
document.activeElement = document.body;
const seen = { resize: new Set(), scroll: new Set() };
globalThis.visualViewport = {
  height: 844, offsetTop: 0, scale: 1,
  addEventListener: (t, fn) => seen[t].add(fn), removeEventListener: (t, fn) => seen[t].delete(fn),
};
globalThis.window = Object.assign(globalThis, { innerWidth: 390, innerHeight: 844, addEventListener() {}, removeEventListener() {} });
globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {} };
globalThis.requestAnimationFrame = () => 0;
globalThis.cancelAnimationFrame = () => {};
globalThis.fetch = async () => Response.json({});

const { setState, store } = await import("../../../data/store.js");
const { MobileConversationScreen } = await import("./MobileConversationScreen.jsx");

const root = document.createElement("div");
const session = {
  id: "s1", title: "Bookings", state: "running", messages: [], subagents: {}, historyHydrated: true,
  pendingAsk: { id: "a1", questions: [{ question: "Ship it?", options: ["Yes", "No"] }] },
};
act(() => setState({ isMobile: true, sessionsLoaded: true, activeSession: "s1", view: null, sessions: { s1: session } }));
const paint = () => act(() => render(h(MobileConversationScreen, { forceMobile: true }), root));
paint();

const one = (name) => root.byClass(name)[0] || null;
const inside = (name, tag) => one(name).all((n) => n.localName === tag)[0];
const screen = one("mconv");
const field = inside("ask-free", "input");
const submit = one("ask-user-prompt-submit");
const composer = one("zl-ta");
let revealed = 0;
one("ask-user-prompt-foot").scrollIntoView = () => { revealed += 1; };
const focus = (node) => act(() => {
  if (node !== document.body) node.tagName = node.localName.toUpperCase();
  document.activeElement = node;
  heard.focusin?.forEach((fn) => fn({ target: node }));
});
const resize = ({ page = 844, visible = page, top = 0, width = 390 }) => act(() => {
  Object.assign(window, { innerHeight: page, innerWidth: width });
  Object.assign(visualViewport, { height: visible, offsetTop: top });
  seen.resize.forEach((fn) => fn());
});
const answering = () => screen.hasAttribute("data-answering");
const keyboards = { ios: { visible: 508, top: 120 }, android: { page: 508 } };

for (const keyboard of Object.values(keyboards)) {
  // The composer's own keyboard changes nothing.
  focus(composer);
  resize(keyboard);
  expect(answering()).toBe(false);
  focus(document.body);
  resize({});

  // The field alone changes nothing: a hardware keyboard takes no room.
  revealed = 0;
  focus(field);
  expect(answering()).toBe(false);
  resize(keyboard);
  expect(answering()).toBe(true);
  expect(screen.style["--kb-height"]).toBe("508px");
  expect(screen.style["--kb-top"]).toBe(`${keyboard.top || 0}px`);
  expect(revealed).toBe(1);

  // A viewport that only pans leaves the reader where they scrolled to;
  // typing brings the field and Submit back.
  act(() => seen.scroll.forEach((fn) => fn()));
  expect(revealed).toBe(1);
  field.value = "Tuesday";
  act(() => field.dispatch("input"));
  expect(revealed).toBe(2);

  // Pressing Submit takes the focus before the click: nothing moves yet.
  focus(submit);
  expect(answering()).toBe(true);
  focus(document.body);
  expect(answering()).toBe(true);
  resize({});
  expect(answering()).toBe(false);

  // Put away with the field still focused (Android's back), and up again.
  focus(field);
  resize(keyboard);
  resize({});
  expect(answering()).toBe(false);
  resize(keyboard);
  expect(answering()).toBe(true);

  // A sheet over the conversation, or the composer, has the screen whole.
  const sheet = document.createElement("section");
  screen.appendChild(sheet);
  focus(sheet);
  expect(answering()).toBe(false);
  sheet.remove();
  focus(field);
  expect(answering()).toBe(true);
  focus(composer);
  expect(answering()).toBe(false);

  // From the composer to the question with the keyboard already up.
  revealed = 0;
  focus(field);
  expect(answering()).toBe(true);
  expect(revealed).toBe(1);
  focus(document.body);
  resize({});
}

// The composer is the same one, and never left the tree.
expect(one("zl-ta")).toBe(composer);

// Turning the phone is not a keyboard.
focus(field);
resize({ page: 390, width: 844 });
expect(answering()).toBe(false);

act(() => render(null, root));
expect(seen.resize.size + seen.scroll.size + (heard.focusin?.size || 0)).toBe(0);
expect(store.get().activeSession).toBe("s1");
process.exit(0);
