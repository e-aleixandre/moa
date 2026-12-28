// question-words.js — what the user wrote about a question and nobody has yet:
// their own answers (`own`, by place), what they were asking (`ask`) and the
// messages that did not reach the server (`unsent`, ask-outbox.js). Kept on this
// device: closing the question, or iOS reloading the app, loses no words. They
// go when they are sent or the question closes.
//
// Each of the three is a key of its own, always read from the device: another
// tab writing one leaves the rest alone, and in the same one the last wins.

import { api } from './api.js';
import { questionKey } from './decision-case.js';

const PREFIX = 'moa-question:';
const NONE = { own: [], ask: '', unsent: [] };
const FIELDS = Object.keys(NONE);
const MAX_AGE_MS = 30 * 24 * 60 * 60 * 1000;

const keyOf = (field, id) => `${PREFIX}${field}:${id}`;

function read(key) {
  try { return JSON.parse(localStorage.getItem(key)); } catch { return null; }
}
function drop(key) {
  try { localStorage.removeItem(key); } catch { /* nothing was kept */ }
}

// entries is all that is kept: { key, field, id, value, session, at }.
function entries() {
  let keys = [];
  try { keys = Array.from({ length: localStorage.length }, (_, i) => localStorage.key(i)); } catch { /* no storage */ }
  return keys.filter((key) => key?.startsWith(PREFIX)).flatMap((key) => {
    const [field] = key.slice(PREFIX.length).split(':', 1);
    const kept = FIELDS.includes(field) && read(key);
    return kept ? [{ ...kept, key, field, id: key.slice(keyOf(field, '').length) }] : [];
  });
}

export const wordsOf = (id) => Object.fromEntries(FIELDS.map((field) => [field, read(keyOf(field, id))?.value ?? NONE[field]]));

// keepWords writes only the fields it is given; an empty one is forgotten.
export function keepWords(id, { session, ...fields }) {
  for (const [field, value] of Object.entries(fields)) {
    const key = keyOf(field, id);
    if (Array.isArray(value) ? !value.some(Boolean) : !value) { drop(key); continue; }
    try { localStorage.setItem(key, JSON.stringify({ value, session, at: Date.now() })); } catch { /* it lasts while it is open */ }
  }
}

export const forgetWords = (id) => FIELDS.forEach((field) => drop(keyOf(field, id)));

// moveWords gives a question the drafts written for a version it replaced.
export function moveWords(from, to) {
  for (const field of ['own', 'ask']) {
    const kept = read(keyOf(field, from));
    if (!kept) continue;
    keepWords(to, { [field]: kept.value, session: kept.session });
    drop(keyOf(field, from));
  }
}

export const unsentWords = () => entries().filter((e) => e.field === 'unsent').flatMap((e) => e.value);

// sweepWords drops, once per start, what is too old and what belongs to
// questions that closed. For you not listing one is only a hint (its session's
// owner may have it), so the server is asked; without an answer it stays.
let swept = false;
export function sweepWords(items) {
  if (swept) return;
  swept = true;
  const listed = new Set(items.filter((it) => it.kind === 'question').flatMap((it) => [questionKey(it), ...(it.replaces || [])]));
  const doubtful = new Map();
  for (const { key, id, session, at } of entries()) {
    if (Date.now() - at > MAX_AGE_MS) drop(key);
    else if (session && !listed.has(id)) doubtful.set(id, session);
  }
  for (const [id, session] of doubtful) {
    api('GET', `/api/sessions/${session}/questions/${encodeURIComponent(id)}`)
      .then((outcome) => { if (outcome?.state && outcome.state !== 'open') forgetWords(id); }, (error) => { if (error?.status === 404) forgetWords(id); });
  }
}

export function __resetWordsForTests() { swept = false; }
