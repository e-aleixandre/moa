import { useLayoutEffect, useRef } from "preact/hooks";

// useFreshPress — an answer counts only when its press began after what it
// answers had been on screen for a moment. A permission can be replaced under
// the finger (the next one arrives, Always shows its rule, the keyboard goes),
// and what counts is where the press BEGAN: a touch clicks whatever is there
// when it is lifted, however long it lasted.
//
// `key` is what is being answered; `moved` a ref with the last time its layout
// changed. Returns whether the current event is such a press, and spreads as
// `guard` on the element whose buttons it covers.
const PAUSE = 400;
// A click follows its release at once; after this it has none (a drag), and a
// screen reader's click, which has no press, is timed by itself.
const CLICKED = 500;

let press = null; // when the press under way began

const began = () => { press = { at: performance.now() }; };
const ended = () => {
  const own = press;
  setTimeout(() => { if (press === own) press = null; }, CLICKED);
};
globalThis.document?.addEventListener?.("pointerdown", (e) => { if (e.isPrimary !== false) began(); }, true);
globalThis.document?.addEventListener?.("keydown", (e) => { if (!e.repeat) began(); }, true);
globalThis.document?.addEventListener?.("pointerup", ended, true);
globalThis.document?.addEventListener?.("keyup", ended, true);
globalThis.document?.addEventListener?.("pointercancel", () => { press = null; }, true);

export function useFreshPress(key, moved) {
  const changed = useRef(Infinity);
  useLayoutEffect(() => { changed.current = performance.now(); }, [key]);
  const fresh = () => (press?.at ?? performance.now()) - Math.max(changed.current, moved?.current ?? 0) >= PAUSE;
  const guard = {
    onClickCapture: (event) => {
      if (fresh()) return;
      event.preventDefault();
      event.stopPropagation();
    },
    // Held down, Enter clicks a focused button again and again.
    onKeyDownCapture: (event) => {
      if (event.key !== "Enter" || !event.repeat) return;
      event.preventDefault();
      event.stopPropagation();
    },
  };
  return { fresh, guard };
}
