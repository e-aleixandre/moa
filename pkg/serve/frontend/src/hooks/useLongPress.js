import { useEffect, useRef } from "preact/hooks";

export const LONG_PRESS_MS = 450;
export const LONG_PRESS_SLOP = 10;
// A long press ends with a click on most browsers, and with none on others
// (Android fires contextmenu and cancels the pointer). The click comes right
// after the finger lifts, however long it was held, so it is swallowed until
// shortly after the release. pointerup/pointercancel always arrive, so the
// flag never goes stale. (CLICK_SWALLOW_MS: how long a contextmenu-only
// browser, which sends no release, keeps it.)
export const CLICK_SWALLOW_MS = 700;
export const RELEASE_SWALLOW_MS = 400;

// The pure part: timing and thresholds, with the clock injected so the test
// does not wait. `start` arms the timer, `move` disarms it once the finger has
// travelled past the slop (it is a scroll, not a press), `cancel` disarms it.
export function createLongPress({
  delay = LONG_PRESS_MS,
  slop = LONG_PRESS_SLOP,
  onLong,
  setTimer = (fn, ms) => setTimeout(fn, ms),
  clearTimer = (id) => clearTimeout(id),
  now = () => Date.now(),
}) {
  let timer = null;
  let origin = null;
  let swallowUntil = 0;

  const cancel = () => {
    if (timer !== null) clearTimer(timer);
    timer = null;
    origin = null;
  };
  // The finger lifted: the trailing click, if any, arrives within a moment.
  const release = () => {
    if (swallowUntil === Infinity) swallowUntil = now() + RELEASE_SWALLOW_MS;
    cancel();
  };
  const fire = (key) => {
    swallowUntil = Infinity;
    onLong?.(key);
  };
  return {
    start(key, x, y) {
      cancel();
      origin = { x, y };
      timer = setTimer(() => {
        timer = null;
        origin = null;
        fire(key);
      }, delay);
    },
    move(x, y) {
      if (!origin) return;
      if (Math.hypot(x - origin.x, y - origin.y) > slop) cancel();
    },
    cancel,
    release,
    // The contextmenu event and the ContextMenu key open the same menu at
    // once. After a timer-fired press the native contextmenu that some
    // browsers add must not open it twice.
    trigger(key) {
      cancel();
      fire(key);
    },
    justFired: () => swallowUntil === Infinity || now() < swallowUntil,
    consumeClick() {
      // Still held (never released) is bounded by the fallback window.
      const swallow = swallowUntil === Infinity || now() < swallowUntil;
      swallowUntil = 0;
      return swallow;
    },
    pending: () => timer !== null,
  };
}

// useLongPress — one controller for a whole list: `bind(key)` returns the
// handlers for one row, and `onLong(key)` says which row was held. It never
// attaches anything when `enabled` is false (the desktop keeps its ⋯ button).
export function useLongPress(onLong, { enabled = true } = {}) {
  const ref = useRef(null);
  const onLongRef = useRef(onLong);
  onLongRef.current = onLong;
  if (!ref.current) ref.current = createLongPress({ onLong: (key) => onLongRef.current?.(key) });
  const lp = ref.current;

  // Scrolling the list cancels the press even where the browser keeps the
  // pointer alive (a mouse wheel, a scrollbar drag).
  useEffect(() => {
    if (!enabled) return undefined;
    document.addEventListener("scroll", lp.cancel, true);
    return () => {
      document.removeEventListener("scroll", lp.cancel, true);
      lp.cancel();
    };
  }, [enabled]);

  return (key) => {
    if (!enabled) return {};
    return {
      onPointerDown: (e) => {
        if (e.pointerType === "mouse" && e.button !== 0) return;
        lp.start(key, e.clientX, e.clientY);
      },
      onPointerMove: (e) => lp.move(e.clientX, e.clientY),
      onPointerUp: lp.release,
      onPointerCancel: lp.release,
      onClickCapture: (e) => {
        if (!lp.consumeClick()) return;
        e.stopPropagation();
        e.preventDefault();
      },
      // Cancel native selection, not pointerdown: a drag must still scroll.
      onSelectStart: (e) => e.preventDefault(),
      onContextMenu: (e) => {
        e.preventDefault();
        if (!lp.justFired()) lp.trigger(key);
      },
      onKeyDown: (e) => {
        if (e.key === "ContextMenu" || (e.shiftKey && e.key === "F10")) {
          e.preventDefault();
          lp.trigger(key);
        }
      },
    };
  };
}
