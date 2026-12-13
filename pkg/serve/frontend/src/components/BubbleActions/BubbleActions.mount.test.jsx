import { expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";
import { store, setState } from "../../data/store.js";
import { LONG_PRESS_MS } from "../../data/bubble-gesture.js";

function captureClick(frame, target) {
  const click = new Event("click", { cancelable: true });
  Object.defineProperty(click, "target", { value: target });
  frame.listeners.click[0](click);
  return click;
}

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
    const listeners = {};
    document.addEventListener = (name, fn) => { listeners[name] = fn; };
    document.removeEventListener = (name, fn) => { if (listeners[name] === fn) delete listeners[name]; };
    let coarse = true;
    let selected = "residual stream selection";
    const selection = {
      get rangeCount() { return selected == null ? 0 : 1; },
      toString() { return selected || ""; },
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
    bubble.dataset = { streamAnchor: "answer", qAuthor: "moa", qId: "answer" };
    frame.getBoundingClientRect = () => ({ top: 0, left: 0, width: 390, height: 650 });
    bubble.getBoundingClientRect = () => ({ top: 100, bottom: 200 });
    const prose = document.createElement("p");
    prose.parentElement = bubble;
    bubble.querySelectorAll = () => [prose];
    prose.closest = selector => {
      if (selector === "[data-bubble]" || selector === "[data-q-author]") return bubble;
      if (selector.includes(".zl-prose")) return prose;
      if (selector.includes(".is-select-target") && classes.has("is-select-target")) return bubble;
      return null;
    };
    document.getSelection = () => selection;
    const frameRef = { current: frame };
    const quote = mock(() => {});
    let actions;
    const rewind = mock(() => {});
    function Host({ busy }) {
      actions = useBubbleActions({ frameRef, sessionId, quote, onRewind: rewind, rewindDisabled: busy,
        targetFor: () => ({ ids: ["answer"], kind: bubble.dataset.bubble === "user" ? "waypoint" : "document", msgId: "m1" }),
      });
      return [h(SelectionQuote, { key: actions.selecting, frameRef, sessionId, phone: coarse, onQuoted: actions.endSelect }), actions.overlay];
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
      root, frame, bubble, prose, classes, actions, blocked, quote, sessionId,
      rewind, setBusy: busy => act(() => render(h(Host, { busy }), root)),
      selected: () => selected, useMouse: () => { coarse = false; },
      outside: () => listeners.pointerdown({ target: frame }),
      selectPhrase(text) {
        selected = text;
        selection.anchorNode = selection.focusNode = prose;
        selection.getRangeAt = () => ({ startContainer: prose, getBoundingClientRect: bubble.getBoundingClientRect });
        listeners.selectionchange({ type: "selectionchange" });
      },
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
  withBubble(async ({ root, frame, prose, blocked, selected, selectPhrase, useMouse }) => {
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
    expect(root.byClass("ba-act").map(b => b.textContent)).not.toContain("Rewind");
    expect(selected()).toBeNull();
    act(() => root.byClass("ba-act").find(b => b.textContent === "Select text").dispatch("click"));
    expect(selected()).toBeNull();
    expect(root.byClass("qt-pill")).toHaveLength(0);
    // The hold must not suppress a click in native selection mode.
    const preventDefault = mock(() => {});
    frame.listeners.click[0]({ target: prose, preventDefault, stopPropagation() {} });
    expect(preventDefault).not.toHaveBeenCalled();
    expect(blocked(text)).toEqual([0, 0]);
    expect(blocked(frame)).toEqual([1, 1]);
    act(() => selectPhrase("only this phrase"));
    expect(root.byClass("qt-pill")[0].textContent).toBe("Quote selection");
    act(() => root.byClass("ba-done")[0].dispatch("click"));
    expect(root.byClass("ba-done")).toHaveLength(0);
    expect(root.byClass("qt-pill")).toHaveLength(0);
    expect(selected()).toBeNull();
    expect(blocked(text)).toEqual([1, 1]);
    useMouse();
    expect(blocked(text)).toEqual([0, 0]);
  }));

test("Quote exits Select text on press even when the growing composer moves the button before click", () =>
  withBubble(({ root, frame, bubble, prose, classes, actions, selected, sessionId, selectPhrase, useMouse }) => {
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
    expect(selected()).toBeNull();
    expect(root.byClass("qt-pill")).toHaveLength(0);
    bubble.dataset.qAuthor = "you";
    bubble.dataset.qId = "user-id";
    prose.closest = s => s === "[data-q-author]" ? bubble : s.includes(".zl-user-body") ? prose : null;
    act(() => selectPhrase("lab temporal"));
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

test("a native hold and handle drag don't reopen the menu or reply; tapping outside clears the phrase", () =>
  withBubble(async ({ root, frame, bubble, prose, actions, classes, quote, selectPhrase, selected, outside }) => {
    act(() => actions.openFromButton(bubble, { left: 100, width: 28, bottom: 200 }));
    act(() => root.byClass("ba-act").find(b => b.textContent === "Select text").dispatch("click"));
    expect(selected()).toBeNull(); // Also clear a previous selection without a long press.
    const touch = clientX => ({ target: prose, touches: [{ clientX, clientY: 120 }] });
    await act(async () => {
      frame.listeners.touchstart[0](touch(100));
      await Bun.sleep(LONG_PRESS_MS + 10);
      frame.listeners.touchend[0]();
    });
    expect(root.byClass("ba-menu")).toHaveLength(0);
    act(() => selectPhrase("a few words"));
    frame.listeners.touchstart[0](touch(100));
    frame.listeners.touchmove[0](touch(200));
    frame.listeners.touchend[0]();
    expect(quote).not.toHaveBeenCalled();
    expect(selected()).toBe("a few words");
    act(outside);
    expect(selected()).toBeNull();
    expect(classes.has("is-select-target")).toBe(false);
    expect(root.byClass("ba-done")).toHaveLength(0);
    expect(root.byClass("qt-pill")).toHaveLength(0);
  }));

test("Quote selection takes just the chosen words on touch and leaves selection mode", () =>
  withBubble(({ root, bubble, actions, selectPhrase, sessionId, classes, selected }) => {
    act(() => actions.openFromButton(bubble, { left: 100, width: 28, bottom: 200 }));
    act(() => root.byClass("ba-act").find(b => b.textContent === "Select text").dispatch("click"));
    act(() => selectPhrase("a few words"));
    act(() => root.byClass("qt-pill")[0].dispatch("touchstart"));
    expect(store.get().quoteDrafts[sessionId]).toMatchObject([
      { kind: "selection", author: "moa", msgId: "answer", text: "a few words" },
    ]);
    expect(selected()).toBeNull();
    expect(classes.has("is-select-target")).toBe(false);
    expect(root.byClass("ba-done")).toHaveLength(0);
    expect(root.byClass("qt-pill")).toHaveLength(0);
  }));

test("holding a user attachment offers Rewind, tracking busy changes until it opens confirmation", () =>
  withBubble(async ({ root, frame, bubble, prose, classes, rewind, setBusy }) => {
    bubble.dataset.bubble = "user";
    bubble.querySelector = () => null;
    const closest = prose.closest;
    prose.closest = s => s.includes(".skirt-row") || s.includes("button") ? prose : closest(s);
    await act(async () => {
      frame.listeners.touchstart[0]({ target: prose, touches: [{ clientX: 120, clientY: 210 }] });
      await Bun.sleep(LONG_PRESS_MS + 10);
      frame.listeners.touchend[0]();
    });
    expect(captureClick(frame, prose).defaultPrevented).toBe(true);
    const item = () => root.byClass("ba-act").find(b => b.textContent === "Rewind");
    expect(item()).toBeDefined();
    setBusy(true);
    expect(item().getAttribute("disabled")).not.toBeNull();
    setBusy(false);
    expect(item().getAttribute("disabled")).toBeNull();
    act(() => item().dispatch("click"));
    expect(rewind.mock.calls).toEqual([["m1"]]);
    expect(classes.has("ba-held")).toBe(false);
    expect(root.byClass("ba-menu")).toHaveLength(0);
  }));

test("dismissing a hold on A never swallows the first tap on B's attachment", () =>
  withBubble(async ({ root, frame, prose }) => {
    await act(async () => {
      frame.listeners.touchstart[0]({ target: prose, touches: [{ clientX: 100, clientY: 120 }] });
      await Bun.sleep(LONG_PRESS_MS + 10);
      frame.listeners.touchend[0]();
    });
    // No synthetic click on release. Dismiss and tap again immediately.
    act(() => root.byClass("ba-scrim")[0].dispatch("pointerdown"));
    expect(root.byClass("ba-menu")).toHaveLength(0);
    const otherBubble = document.createElement("div");
    const link = document.createElement("a");
    link.closest = selector => selector === "[data-bubble]" ? otherBubble : null;
    expect(captureClick(frame, link).defaultPrevented).toBe(false);
    expect(captureClick(frame, prose).defaultPrevented).toBe(false);
  }));
