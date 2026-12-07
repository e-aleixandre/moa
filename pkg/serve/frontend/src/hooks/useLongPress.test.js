import { test, expect } from "bun:test";
import { createLongPress, LONG_PRESS_MS, LONG_PRESS_SLOP, RELEASE_SWALLOW_MS } from "./useLongPress.js";

// A manual clock: timers run when the test advances it.
function harness() {
  let t = 0;
  let seq = 0;
  const timers = new Map();
  const fired = [];
  const lp = createLongPress({
    onLong: (key) => fired.push(key),
    setTimer: (fn, ms) => { timers.set(++seq, { fn, at: t + ms }); return seq; },
    clearTimer: (id) => timers.delete(id),
    now: () => t,
  });
  const advance = (ms) => {
    t += ms;
    for (const [id, tm] of [...timers]) if (tm.at <= t) { timers.delete(id); tm.fn(); }
  };
  return { lp, fired, advance };
}

test("holding still for the delay fires once with the row's key", () => {
  const { lp, fired, advance } = harness();
  lp.start("s1", 10, 10);
  advance(LONG_PRESS_MS - 1);
  expect(fired).toEqual([]);
  advance(1);
  expect(fired).toEqual(["s1"]);
  advance(1000);
  expect(fired).toEqual(["s1"]);
});

test("moving past the slop cancels it; moving within it does not", () => {
  const a = harness();
  a.lp.start("s1", 0, 0);
  a.lp.move(LONG_PRESS_SLOP - 1, 0);
  a.advance(LONG_PRESS_MS);
  expect(a.fired).toEqual(["s1"]);

  const b = harness();
  b.lp.start("s1", 0, 0);
  b.lp.move(0, LONG_PRESS_SLOP + 1);
  b.advance(LONG_PRESS_MS * 2);
  expect(b.fired).toEqual([]);
});

test("release or cancel before the delay fires nothing", () => {
  const { lp, fired, advance } = harness();
  lp.start("s1", 0, 0);
  advance(200);
  lp.cancel();
  advance(1000);
  expect(fired).toEqual([]);
  expect(lp.pending()).toBe(false);
});

test("the click after a long press is swallowed exactly once", () => {
  const { lp, advance } = harness();
  lp.start("s1", 0, 0);
  advance(LONG_PRESS_MS);
  expect(lp.consumeClick()).toBe(true);
  expect(lp.consumeClick()).toBe(false);
});

test("a click that never came does not eat a later tap", () => {
  const { lp, advance } = harness();
  lp.start("s1", 0, 0);
  advance(LONG_PRESS_MS);
  lp.release();
  advance(RELEASE_SWALLOW_MS + 1);
  expect(lp.consumeClick()).toBe(false);
});

test("holding far past the timer still swallows the click that follows the release", () => {
  const { lp, advance } = harness();
  lp.start("s1", 0, 0);
  advance(LONG_PRESS_MS);
  advance(3000);
  lp.release();
  advance(50);
  expect(lp.consumeClick()).toBe(true);
});

test("a plain tap is never swallowed", () => {
  const { lp, advance } = harness();
  lp.start("s1", 0, 0);
  advance(100);
  lp.cancel();
  expect(lp.consumeClick()).toBe(false);
});

test("trigger (contextmenu, ContextMenu key) fires at once and disarms the timer", () => {
  const { lp, fired, advance } = harness();
  lp.start("s1", 0, 0);
  lp.trigger("s1");
  expect(lp.justFired()).toBe(true);
  advance(LONG_PRESS_MS * 2);
  expect(fired).toEqual(["s1"]);
});
