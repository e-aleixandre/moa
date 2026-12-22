import { useLayoutEffect, useRef, useState } from "preact/hooks";

// useRowWindow — draws only the rows of a long list that are near the screen.
//
// The archive of saved sessions is thousands of rows of one fixed height, so
// which rows are on screen is arithmetic: no measuring, no estimate that
// corrects itself while you scroll. The rest is padding, not transforms: a
// transform would give each row a stacking context and trap its ⋯ menu under
// the next one.
//
// The window moves in steps, so a scroll re-renders once every few rows and
// not on every frame.

const STEP = 8; // rows the window moves by
const OVERSCAN = 12; // rows kept drawn on each side of the screen

export function rowWindow({ top, height, rowHeight, count }) {
  const from = Math.floor(Math.max(0, top) / rowHeight / STEP) * STEP - OVERSCAN;
  const to = Math.ceil((Math.max(0, top) + height) / rowHeight / STEP) * STEP + OVERSCAN;
  const last = Math.min(count, to);
  return { first: Math.min(Math.max(0, from), last), last };
}

export function useRowWindow(scrollerRef, { count, rowHeight }) {
  const view = useRef({ top: 0, height: typeof window === "undefined" ? 800 : window.innerHeight });
  const drawn = useRef(null);
  const [, redraw] = useState(0);
  const input = useRef(null);
  input.current = { count, rowHeight };
  drawn.current = rowWindow({ ...view.current, count, rowHeight });

  const update = () => {
    const el = scrollerRef.current;
    if (!el) return;
    view.current = { top: el.scrollTop, height: el.clientHeight };
    const next = rowWindow({ ...view.current, ...input.current });
    if (next.first !== drawn.current.first || next.last !== drawn.current.last) redraw((n) => n + 1);
  };

  // The phone's keyboard and a resized window change the height without a scroll.
  useLayoutEffect(() => {
    update();
    if (typeof ResizeObserver === "undefined") return undefined;
    const observer = new ResizeObserver(update);
    observer.observe(scrollerRef.current);
    return () => observer.disconnect();
  }, []);

  return {
    first: drawn.current.first,
    last: drawn.current.last,
    onScroll: update,
    style: {
      paddingTop: `${drawn.current.first * rowHeight}px`,
      paddingBottom: `${(count - drawn.current.last) * rowHeight}px`,
    },
  };
}
