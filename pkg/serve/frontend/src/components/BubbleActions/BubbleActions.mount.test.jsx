import { expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";
import { LONG_PRESS_MS } from "../../data/bubble-gesture.js";

test("long press owns selection until Select text; Done restores the guard", async () => {
  // Other suites stub the hooks module. Mount the actual gesture and menu.
  const found = { ...(await import("preact/hooks")) };
  const real = await import("../../../node_modules/preact/hooks/dist/hooks.module.js");
  mock.module("preact/hooks", () => ({ ...real }));
  const restore = installMiniDom();
  const saved = ["window", "Element", "getComputedStyle"].map(k => [k, Object.getOwnPropertyDescriptor(globalThis, k)]);
  const frame = document.createElement("div");
  const root = document.createElement("div");
  try {
    const { useBubbleActions } = await import("./BubbleActions.jsx?real-hooks");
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
    const frameRef = { current: frame };
    let actions;
    function Host() {
      actions = useBubbleActions({ frameRef, sessionId: "s", targetFor: () => ({ ids: ["answer"] }) });
      return actions.overlay;
    }
    act(() => render(h(Host), root));
    function blocked(target) {
      return ["selectstart", "contextmenu"].map(type => {
        const preventDefault = mock(() => {});
        for (const fn of frame.listeners[type]) fn({ target, preventDefault });
        return preventDefault.mock.calls.length;
      });
    }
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
    expect(selected).toBeNull();
    act(() => root.byClass("ba-act").find(b => b.textContent === "Select text").dispatch("click"));
    expect(selected).toBe(prose);
    expect(blocked(text)).toEqual([0, 0]);
    expect(blocked(frame)).toEqual([1, 1]);
    act(() => root.byClass("ba-done")[0].dispatch("click"));
    expect(selected).toBeNull();
    expect(blocked(text)).toEqual([1, 1]);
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
    act(() => root.byClass("ba-done")[0].dispatch("click"));
    expect(classes.has("is-select-target")).toBe(false);
    coarse = false;
    expect(blocked(text)).toEqual([0, 0]);
  } finally {
    act(() => render(null, root));
    for (const [k, desc] of saved) {
      if (desc) Object.defineProperty(globalThis, k, desc);
      else delete globalThis[k];
    }
    restore();
    mock.module("preact/hooks", () => found);
  }
});
