// split-width.js — how wide the desktop split panel is. A pure rule plus the
// one number worth remembering on this device.

export const SPLIT_MIN = 360;
const KEY = "moa-preview-split";
// The conversation keeps at least this much: past it the chat is not usable.
const CHAT_MIN = 320;

// canSplit — whether a container is wide enough for the panel AND a usable chat.
export const canSplit = (room) => room >= SPLIT_MIN + CHAT_MIN;

// clampSplit — the panel never goes under SPLIT_MIN, and never leaves the
// conversation less than CHAT_MIN of the room it shares.
export function clampSplit(width, room) {
  const max = Math.max(SPLIT_MIN, room - CHAT_MIN);
  const value = Number.isFinite(width) ? width : SPLIT_MIN;
  return Math.round(Math.min(max, Math.max(SPLIT_MIN, value)));
}

// defaultSplit — half the room, within a comfortable range.
export function defaultSplit(room) {
  return clampSplit(Math.min(760, Math.max(480, room * 0.5)), room);
}

export function loadSplit(storage = globalThis.localStorage) {
  try {
    const n = Number(storage.getItem(KEY));
    return Number.isFinite(n) && n > 0 ? n : null;
  } catch {
    return null;
  }
}

export function saveSplit(width, storage = globalThis.localStorage) {
  try {
    storage.setItem(KEY, String(Math.round(width)));
  } catch {
    /* private mode — the width just won't survive a reload */
  }
}
