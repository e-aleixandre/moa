import { useLayoutEffect, useRef } from "preact/hooks";

// useSteadyList — a list that changes while you read it stays where it is.
//
//   scroll — a row that comes or goes above the screen does not move what is on
//            it. Browsers do this on their own (overflow-anchor) except Safari,
//            so the list turns theirs off and there is one behaviour. At the
//            very top nothing is held: that is where a new row is seen.
//   focus  — when the row that had it goes (deleted, reopened), the row that
//            takes its place gets it; with none left, `onEmpty` decides.
//
// Call it in the component that renders the rows: what was on screen is read
// while rendering, before the DOM changes.
export function useSteadyList(listRef, onEmpty) {
  const before = useRef(null);
  const list = listRef.current;
  before.current = list && snapshot(list);

  useLayoutEffect(() => {
    const was = before.current;
    const el = listRef.current;
    if (!was || !el) return;
    // The move most of the visible rows made: one that changed place alone
    // must not take the scroll with it.
    const moves = was.visible
      .filter(({ row }) => row.isConnected)
      .map(({ row, top }) => row.getBoundingClientRect().top - top)
      .sort((a, b) => a - b);
    const move = moves[moves.length >> 1];
    if (move) el.scrollTop += move;

    const active = document.activeElement;
    if (was.focused < 0 || (active && active !== document.body)) return;
    const rows = el.querySelectorAll(".zl-row");
    const next = rows[Math.min(was.focused, rows.length - 1)];
    if (next) next.focus({ preventScroll: true });
    else onEmpty();
  });
}

function snapshot(list) {
  const active = document.activeElement;
  const focused = active && list.contains(active)
    ? [...list.querySelectorAll(".zl-session")].findIndex((row) => row.contains(active))
    : -1;
  const visible = [];
  if (list.scrollTop > 0) {
    const rows = list.querySelectorAll(".zl-session");
    const { top: from, bottom: to } = list.getBoundingClientRect();
    let first = 0; // by halves: there can be thousands above
    for (let end = rows.length; first < end;) {
      const mid = (first + end) >> 1;
      if (rows[mid].getBoundingClientRect().bottom > from) end = mid; else first = mid + 1;
    }
    for (let i = first; i < rows.length; i++) {
      const { top } = rows[i].getBoundingClientRect();
      if (top >= to) break;
      visible.push({ row: rows[i], top });
    }
  }
  return { focused, visible };
}
