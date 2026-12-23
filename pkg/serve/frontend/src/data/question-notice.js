// question-notice.js — which questions the live bar has already announced on
// this device. A question is announced once, however often its conversation is
// opened again; after that only its count stays.

// How long the bar says it, and what is left once the pointer leaves it.
export const NOTICE_MS = 7000;
export const AFTER_HOLD_MS = 2500;

const KEY = 'moa-question-notices';
const KEEP = 60;
let seen = null;

function read() {
  if (seen) return seen;
  try { seen = JSON.parse(localStorage.getItem(KEY)) || []; } catch (_) { seen = []; }
  if (!Array.isArray(seen)) seen = [];
  return seen;
}

export function questionNoticed(id) {
  return read().includes(id);
}

export function markQuestionNoticed(id) {
  if (!id || questionNoticed(id)) return;
  seen = [...read(), id].slice(-KEEP);
  try { localStorage.setItem(KEY, JSON.stringify(seen)); } catch (_) { /* this visit only */ }
}

export function __resetQuestionNoticesForTests() { seen = null; }
