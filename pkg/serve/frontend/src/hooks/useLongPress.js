import { useEffect, useRef } from "preact/hooks";

export const LONG_PRESS_MS = 450;
export const LONG_PRESS_SLOP = 10;
// A long press ends with a click on most browsers, and with none on others
// (Android fires contextmenu and cancels the pointer). The click is swallowed
// only inside this window, so a later real tap is never eaten by a stale flag.
export const CLICK_SWALLOW_MS = 700;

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
  const fire = (key) => {
    swallowUntil = now() + CLICK_SWALLOW_MS;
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
    // The contextmenu event and the ContextMenu key open the same menu at
    // once. After a timer-fired press the native contextmenu that some
    // browsers add must not open it twice.
    trigger(key) {
      cancel();
      fire(key);
    },
    justFired: () => now() < swallowUntil,
    consumeClick() {
      const swallow = now() < swallowUntil;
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
      onPointerUp: lp.cancel,
      onPointerCancel: lp.cancel,
      onClickCapture: (e) => {
        if (!lp.consumeClick()) return;
        e.stopPropagation();
        e.preventDefault();
      },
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
