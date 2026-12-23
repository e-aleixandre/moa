// Run by AnswerBox.test.js in a clean process: the real screen, its real
// hooks, a fake clock, and a window that loses height for several reasons.
import { expect } from "bun:test";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../../testing/mini-dom.js";

installMiniDom();
const heard = {};
document.addEventListener = (t, fn) => { (heard[t] ||= new Set()).add(fn); };
document.removeEventListener = (t, fn) => { heard[t]?.delete(fn); };
document.activeElement = document.body;
document.visibilityState = "visible";
const seen = { resize: new Set(), scroll: new Set() };
globalThis.visualViewport = {
  height: 844, offsetTop: 0, scale: 1,
  addEventListener: (t, fn) => seen[t].add(fn), removeEventListener: (t, fn) => seen[t].delete(fn),
};
globalThis.window = Object.assign(globalThis, { innerWidth: 390, innerHeight: 844, addEventListener() {}, removeEventListener() {} });
globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {} };
globalThis.fetch = async () => Response.json({});

const { setState, updateSession, store } = await import("../../../data/store.js");
const { MobileConversationScreen } = await import("./MobileConversationScreen.jsx");

let now = 1_000_000;
const timers = new Map();
performance.now = () => now;
globalThis.setTimeout = (fn, delay = 0) => { const id = {}; timers.set(id, [fn, now + delay]); return id; };
globalThis.clearTimeout = (id) => timers.delete(id);
globalThis.requestAnimationFrame = (fn) => globalThis.setTimeout(fn, 16);
globalThis.cancelAnimationFrame = globalThis.clearTimeout;
globalThis.setInterval = () => 0;
globalThis.clearInterval = () => {};
const advance = (ms) => {
  now += ms;
  act(() => { for (const [id, [fn, at]] of [...timers]) if (at <= now && timers.delete(id)) fn(); });
};

const root = document.createElement("div");
const ask = (id) => ({ id, questions: [{ question: "Ship it?", options: ["Yes", "No"] }] });
const session = { id: "s1", title: "Bookings", state: "running", messages: [], subagents: {}, historyHydrated: true, pendingAsk: ask("a0") };
act(() => setState({ isMobile: true, sessionsLoaded: true, activeSession: "s1", view: null, sessions: { s1: session } }));
const paint = () => act(() => render(h(MobileConversationScreen, { forceMobile: true }), root));
paint();

const one = (name) => root.byClass(name)[0] || null;
const screen = one("mconv");
const composer = one("zl-ta");
const answering = () => screen.hasAttribute("data-answering");
let field;
let submit;
let revealed = 0;
let asks = 0;
const focus = (node) => act(() => {
  const from = document.activeElement;
  if (from === node) return;
  document.activeElement = node;
  from.dispatch("focusout");
  if (node === document.body) return;
  heard.focusin?.forEach((fn) => fn({ target: node }));
});
const tapField = () => { act(() => field.dispatch("pointerdown")); focus(field); };
const view = ({ page = 844, visible = page, top = 0, width = 390 }) => {
  Object.assign(window, { innerHeight: page, innerWidth: width });
  Object.assign(visualViewport, { height: visible, offsetTop: top });
};
const fire = () => act(() => [...seen.resize].forEach((fn) => fn()));
const resize = (size) => { view(size); fire(); };
// Every case starts whole, with a question of its own and nothing focused.
const fresh = () => {
  document.activeElement = document.body;
  resize({});
  advance(5000);
  act(() => updateSession("s1", { pendingAsk: ask(`a${asks += 1}`) }));
  paint();
  field = one("ask-free").all((n) => n.localName === "input")[0];
  submit = one("ask-user-prompt-submit");
  one("ask-user-prompt-foot").scrollIntoView = () => { revealed += 1; };
  revealed = 0;
  expect(answering()).toBe(false);
};
const keyboards = { ios: { visible: 508, top: 120 }, android: { page: 508 } };

for (const [name, keyboard] of Object.entries(keyboards)) {
  // The composer's own keyboard changes nothing.
  fresh();
  focus(composer);
  resize(keyboard);
  expect(answering()).toBe(false);

  // Nor does the field alone: a hardware keyboard takes no room.
  fresh();
  tapField();
  expect(answering()).toBe(false);
  advance(250);
  resize(keyboard);
  expect(answering()).toBe(true);
  expect(screen.style["--kb-height"]).toBe("508px");
  expect(screen.style["--kb-top"]).toBe(`${keyboard.top || 0}px`);
  expect(revealed).toBe(1);

  // It lasts while it is typed in, and a viewport that only pans leaves the
  // reader where they scrolled to; typing brings the field and Submit back.
  advance(60_000);
  act(() => [...seen.scroll].forEach((fn) => fn()));
  advance(200);
  expect(answering()).toBe(true);
  expect(revealed).toBe(1);
  field.value = "Tuesday";
  act(() => field.dispatch("input"));
  expect(revealed).toBe(2);

  // The finger goes to Submit: the focus leaves before the click (to nothing
  // on iOS, to the button on Android) and nothing moves until then.
  focus(name === "ios" ? document.body : submit);
  advance(20);
  expect(answering()).toBe(true);
  // Answered: the question goes, and the composer is back with the keyboard up.
  act(() => updateSession("s1", { pendingAsk: null }));
  document.activeElement = document.body;
  paint();
  expect(answering()).toBe(false);

  // Left for good, with the keyboard still up.
  fresh();
  tapField();
  resize(keyboard);
  focus(document.body);
  advance(200);
  expect(answering()).toBe(false);

  // Put away with the field still focused (Android's back), and tapped again.
  fresh();
  tapField();
  resize(keyboard);
  resize({});
  expect(answering()).toBe(false);
  advance(30_000);
  tapField();
  resize(keyboard);
  expect(answering()).toBe(true);

  // A sheet over the conversation, or the composer, has the screen whole.
  for (const other of [screen.appendChild(document.createElement("section")), composer]) {
    fresh();
    tapField();
    resize(keyboard);
    expect(answering()).toBe(true);
    focus(other);
    expect(answering()).toBe(false);
  }

  // The event comes before the final height, on the way up and on the way down.
  fresh();
  tapField();
  fire();
  view(keyboard);
  advance(200);
  expect(answering()).toBe(true);
  fire();
  view({});
  advance(200);
  expect(answering()).toBe(false);
}

// A window that was already low, a split screen or a small desktop window, is
// not a keyboard: before the field is focused, or while it is.
for (const [width, page, low] of [[390, 844, 420], [720, 900, 640]]) {
  fresh();
  resize({ width, page });
  resize({ width, page: low });
  tapField();
  fire();
  advance(200);
  expect(answering()).toBe(false);

  fresh();
  resize({ width, page });
  tapField();
  advance(5000);
  resize({ width, page: low });
  advance(200);
  expect(answering()).toBe(false);
}

// Turning the phone is not a keyboard either.
fresh();
tapField();
resize({ page: 390, width: 844 });
expect(answering()).toBe(false);

// The composer is the same one, and never left the tree.
expect(one("zl-ta")).toBe(composer);

act(() => render(null, root));
expect(seen.resize.size + seen.scroll.size + (heard.focusin?.size || 0)).toBe(0);
expect(store.get().activeSession).toBe("s1");
process.exit(0);
