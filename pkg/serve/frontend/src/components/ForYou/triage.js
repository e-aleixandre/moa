// triage.js — the pure parts of For you's keyboard triage.

export const EDITABLE = "input, textarea, select, [contenteditable=''], [contenteditable='true'], [role='textbox']";

// isTypingTarget: a key typed into a field belongs to the field.
export function isTypingTarget(el) {
  return !!el?.closest?.(EDITABLE);
}

// nextCursor moves the cursor one row for j / k. `at` is -1 when nothing is
// selected: j then lands on the first row, k too.
export function nextCursor(key, at, count) {
  if (count === 0) return -1;
  if (key === "j") return Math.min(count - 1, at + 1);
  return Math.max(0, at < 0 ? 0 : at - 1);
}

// keysBlocked: a menu, modal or the palette is on top, so the list behind it
// must not act on keys.
export function keysBlocked(overlayOpen, paletteOpen) {
  return !!overlayOpen || !!paletteOpen;
}
