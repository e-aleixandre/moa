// talk-place.js — where the talk about a question goes and how big what holds
// it is.

import { useLayoutEffect, useRef, useState } from "preact/hooks";
import { MOTION, prefersReducedMotion } from "../../hooks/motion.js";

// The question and the talk side by side need this much.
const ROOM = 720;
// A dialog grows for it, up to the screen less its margins.
const DIALOG_MARGIN = 64;

const sheetOf = (el) => el?.closest?.(".dc-sheet");

// useTalkRoom — whether the talk fits beside the question. Never on a phone.
export function useTalkRoom(root, phone) {
  const [room, setRoom] = useState(false);
  useLayoutEffect(() => {
    const el = root.current;
    if (phone || !el) { setRoom(false); return undefined; }
    const sheet = sheetOf(el);
    const measure = () => setRoom((sheet ? window.innerWidth - DIALOG_MARGIN : el.clientWidth) >= ROOM);
    measure();
    window.addEventListener("resize", measure);
    const watch = globalThis.ResizeObserver && !sheet ? new ResizeObserver(measure) : null;
    watch?.observe(el);
    return () => { window.removeEventListener("resize", measure); watch?.disconnect(); };
  }, [phone]);
  return room;
}

// useSheetSize — marks the sheet that holds the question, and moves it to the
// size that gives it instead of jumping. An attribute, not a class: the sheet
// rewrites its own classes as it is dragged.
export function useSheetSize(root, mark, on, side) {
  const first = useRef(true);
  useLayoutEffect(() => {
    const sheet = sheetOf(root.current);
    if (!sheet) return;
    const was = sheet.getBoundingClientRect()[side];
    sheet.toggleAttribute(mark, on);
    const is = sheet.getBoundingClientRect()[side];
    if (!first.current && Math.abs(was - is) > 2 && !prefersReducedMotion()) {
      sheet.animate?.([{ [side]: `${was}px` }, { [side]: `${is}px` }], { duration: MOTION.base, easing: MOTION.ease });
    }
    // What it opens with is its size, not a change of it.
    setTimeout(() => { first.current = false; });
  }, [on]);
  // The next question may be shown in the same sheet.
  useLayoutEffect(() => {
    const sheet = sheetOf(root.current);
    return () => sheet?.removeAttribute(mark);
  }, []);
}
