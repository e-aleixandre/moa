import { expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";
import { store, setState } from "../../data/store.js";
import { LONG_PRESS_MS } from "../../data/bubble-gesture.js";

async function withBubble(run) {
  // Other suites stub the hooks module. Mount the actual gesture and menu.
  const found = { ...(await import("preact/hooks")) };
  const real = await import("../../../node_modules/preact/hooks/dist/hooks.module.js");
  mock.module("preact/hooks", () => ({ ...real }));
  const restore = installMiniDom();
  const drafts = store.get().quoteDrafts;
  const sessionId = "selection-test";
  const saved = ["window", "Element", "getComputedStyle"].map(k => [k, Object.getOwnPropertyDescriptor(globalThis, k)]);
  const frame = document.createElement("div");
  const root = document.createElement("div");
  try {
    const { useBubbleActions } = await import("./BubbleActions.jsx?real-hooks");
    const { SelectionQuote } = await import("../Quote/Quote.jsx?real-hooks");
    let readSelection;
    document.addEventListener = (name, fn) => { if (name === "selectionchange") readSelection = fn; };
    let coarse = true;
    let selected = "residual stream selection";
    const selection = {
      removeAllRanges() { selected = null; },
      addRange(range) { selected = range.body; },
    };
    document.createRange = () => ({ selectNodeContents(body) { this.body = body; } });
    globalThis.window = {
      innerWidth: 390, innerHeight: 844, getSelection: () => selection,
      matchMedia: query => ({ matches: coarse && query === "(pointer: coarse)" }),
    };
    globalThis.Element = frame.constructor;
    const create = document.createElementNS;
    document.createElementNS = (...args) => Object.assign(create(...args), { querySelector: () => null });
    frame.querySelector = frame.closest = () => null;
    frame.contains = el => el === bubble;
    const bubble = document.createElement("div");
    const classes = new Set();
    bubble.classList = { add: c => classes.add(c), remove: c => classes.delete(c), contains: c => classes.has(c) };
    bubble.dataset = { streamAnchor: "answer" };
    bubble.getBoundingClientRect = () => ({ top: 100, bottom: 200 });
    const prose = document.createElement("p");
    prose.parentElement = bubble;
    bubble.querySelectorAll = () => [prose];
    prose.closest = selector => {
      if (selector === "[data-bubble]") return bubble;
      if (selector.includes(".zl-prose")) return prose;
      if (selector.includes(".is-select-target") && classes.has("is-select-target")) return bubble;
      return null;
    };
    document.getSelection = () => selection;
    const frameRef = { current: frame };
    let actions;
    function Host() {
      actions = useBubbleActions({ frameRef, sessionId, targetFor: () => ({ ids: ["answer"] }) });
      return [h(SelectionQuote, { frameRef, sessionId, onQuoted: actions.endSelect }), actions.overlay];
    }
    act(() => render(h(Host), root));
    function blocked(target) {
      return ["selectstart", "contextmenu"].map(type => {
        const preventDefault = mock(() => {});
        for (const fn of frame.listeners[type]) fn({ target, preventDefault });
        return preventDefault.mock.calls.length;
      });
    }
    await run({
      root, frame, bubble, prose, classes, actions, blocked, selection, sessionId,
      selected: () => selected, useMouse: () => { coarse = false; },
      selectionChanged: () => readSelection({ type: "selectionchange" }),
    });
  } finally {
    act(() => render(null, root));
    for (const [k, desc] of saved) {
      if (desc) Object.defineProperty(globalThis, k, desc);
      else delete globalThis[k];
    }
    setState({ quoteDrafts: drafts });
    restore();
    mock.module("preact/hooks", () => found);
  }
}

test("long press owns selection until Select text; Done restores the guard", () =>
  withBubble(async ({ root, frame, prose, blocked, selected, useMouse }) => {
    const text = { parentElement: prose };
    expect(blocked(text)).toEqual([1, 1]);
    const input = document.createElement("textarea");
    input.closest = s => s.includes("textarea") ? input : null;
    expect(blocked(input)).toEqual([0, 0]);
    await act(async () => {
      frame.listeners.touchstart[0]({ target: prose, touches: [{ clientX: 100, clientY: 120 }] });
      await Bun.sleep(LONG_PRESS_MS + 10);
      frame.listeners.touchend[0]();
    });
    expect(root.byClass("ba-menu")).toHaveLength(1);
    expect(selected()).toBeNull();
    act(() => root.byClass("ba-act").find(b => b.textContent === "Select text").dispatch("click"));
    expect(selected()).toBe(prose);
    expect(blocked(text)).toEqual([0, 0]);
    expect(blocked(frame)).toEqual([1, 1]);
    act(() => root.byClass("ba-done")[0].dispatch("click"));
    expect(selected()).toBeNull();
    expect(blocked(text)).toEqual([1, 1]);
    useMouse();
    expect(blocked(text)).toEqual([0, 0]);
  }));

test("Quote exits Select text on press even when the growing composer moves the button before click", () =>
  withBubble(({ root, frame, bubble, prose, classes, actions, selection, selected, sessionId, selectionChanged, useMouse }) => {
    useMouse();
    // A short user bubble has a much wider anchor, which includes the foot.
    const cell = document.createElement("div");
    cell.getBoundingClientRect = () => ({ left: 250, top: 100, width: 122, height: 47 });
    globalThis.getComputedStyle = el => ({ borderRadius: el === cell ? "16px 16px 6px" : "0px" });
    bubble.dataset.bubble = "user";
    bubble.getBoundingClientRect = () => ({ left: 18, top: 100, width: 354, height: 75, bottom: 175 });
    bubble.querySelector = s => s === ".zl-user-cell" ? cell : null;
    act(() => actions.openFromButton(bubble, { left: 228, width: 28, bottom: 172 }));
    expect(classes.has("ba-held")).toBe(true);
    expect(root.byClass("ba-spotlight")[0].style).toMatchObject({
      left: "250px", width: "122px", height: "47px", borderRadius: "16px 16px 6px",
    });
    expect(root.byClass("ba-react")).toHaveLength(5);
    act(() => root.byClass("ba-act").find(b => b.textContent === "Select text").dispatch("click"));
    expect(classes.has("ba-held")).toBe(false);
    expect(classes.has("is-select-target")).toBe(true);
    expect(root.byClass("ba-done")).toHaveLength(1);
    expect(selected()).toBe(prose);
    bubble.dataset.qAuthor = "you";
    bubble.dataset.qId = "user-id";
    prose.closest = s => s === "[data-q-author]" ? bubble : s.includes(".zl-user-body") ? prose : null;
    frame.getBoundingClientRect = () => ({ top: 0, left: 0, width: 728, height: 650 });
    Object.assign(selection, {
      anchorNode: prose, focusNode: prose, rangeCount: 1, toString: () => "lab temporal",
      getRangeAt: () => ({ startContainer: prose, getBoundingClientRect: cell.getBoundingClientRect }),
    });
    act(selectionChanged);
    // Mouse-up lands elsewhere: no click or pointerleave reaches the pill.
    act(() => root.byClass("qt-pill")[0].dispatch("pointerdown"));
    expect(store.get().quoteDrafts[sessionId]).toMatchObject([
      { kind: "selection", author: "you", msgId: "user-id", text: "lab temporal" },
    ]);
    expect(selected()).toBeNull();
    expect(classes.has("is-select-target")).toBe(false);
    expect(root.byClass("ba-done")).toHaveLength(0);
    expect(root.byClass("qt-pill")).toHaveLength(0);
  }));
