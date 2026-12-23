import { useEffect, useRef, useState } from "preact/hooks";

// useGrowingList — how many rows of a long list to draw: the first page, and
// another one each time the end comes near. A row that has been drawn stays,
// so the focus or an open menu in it never goes because of a scroll.
//
// `query` starts over: another filter is another list, read from its top.

export const PAGE = 48;
const AHEAD = 2400; // px below the screen at which the next page is drawn

export function useGrowingList(scrollerRef, items, query = "") {
  const [, redraw] = useState(0);
  const endRef = useRef(null);
  const drawn = useRef({ query, n: PAGE, last: null });
  if (drawn.current.query !== query) drawn.current = { query, n: PAGE, last: null };
  const now = drawn.current;
  // A row that arrives above pushes the last one down, not out.
  if (now.last && items[now.n - 1]?.id !== now.last) {
    now.n = Math.max(now.n, items.findIndex((item) => item.id === now.last) + 1);
  }
  const n = Math.min(now.n, items.length);
  now.last = n === now.n ? items[n - 1].id : null;

  // Observed again after every page: an end that is still near draws another.
  useEffect(() => {
    if (n >= items.length || typeof IntersectionObserver === "undefined") return undefined;
    const observer = new IntersectionObserver((entries) => {
      if (!entries.some((entry) => entry.isIntersecting)) return;
      drawn.current.n = n + PAGE;
      drawn.current.last = null;
      redraw((x) => x + 1);
    }, { root: scrollerRef.current, rootMargin: `0px 0px ${AHEAD}px 0px` });
    observer.observe(endRef.current);
    return () => observer.disconnect();
  }, [n, items.length, query]);

  return { n, endRef };
}
