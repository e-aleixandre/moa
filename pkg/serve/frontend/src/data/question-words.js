// question-words.js — what the user wrote about a question and nobody has yet:
// their own answers (`own`, by place), what they were asking (`ask`) and the
// messages that did not reach the server (`unsent`, ask-outbox.js). Kept on this
// device, by question: closing it, or iOS reloading the app, loses no words.
// They go when they are sent or the question closes.

import { api } from './api.js';
import { questionKey } from './decision-case.js';

const PREFIX = 'moa-question:';
const NONE = { own: [], ask: '', unsent: [], session: '' };

let kept = null;
function all() {
  if (kept) return kept;
  kept = new Map();
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i);
      if (!key?.startsWith(PREFIX)) continue;
      try { kept.set(key.slice(PREFIX.length), { ...NONE, ...JSON.parse(localStorage.getItem(key)) }); } catch { /* not ours to read */ }
    }
  } catch { /* no storage: this visit only */ }
  return kept;
}

export const wordsOf = (id) => all().get(id) || NONE;

export function keepWords(id, patch) {
  const next = { ...wordsOf(id), ...patch };
  if (!next.own.some(Boolean) && !next.ask && !next.unsent.length) { forgetWords(id); return; }
  all().set(id, next);
  try { localStorage.setItem(PREFIX + id, JSON.stringify(next)); } catch { /* this visit only */ }
}

export function forgetWords(id) {
  if (!all().delete(id)) return;
  try { localStorage.removeItem(PREFIX + id); } catch { /* nothing was kept */ }
}

// moveWords gives a question the words written for a version it replaced.
export function moveWords(from, to) {
  const { own, ask, session } = wordsOf(from);
  if (from === to || (!own.some(Boolean) && !ask)) return;
  keepWords(to, { own, ask, session });
  keepWords(from, { own: [], ask: '' });
}

export const unsentWords = () => [...all().values()].flatMap((w) => w.unsent);

// forgetClosedWords drops the words of questions that closed somewhere else.
// For you not listing one is only a hint (its session's owner may have it), so
// the server is asked, once each.
const checked = new Set();
export function forgetClosedWords(items) {
  const listed = new Set(items.filter((it) => it.kind === 'question').flatMap((it) => [questionKey(it), ...(it.replaces || [])]));
  for (const [id, { session }] of all()) {
    if (listed.has(id)) { checked.delete(id); continue; }
    if (checked.has(id) || !session) continue;
    checked.add(id);
    api('GET', `/api/sessions/${session}/questions/${encodeURIComponent(id)}`)
      .then((outcome) => { if (outcome?.state && outcome.state !== 'open') forgetWords(id); }, (error) => { if (error?.status === 404) forgetWords(id); });
  }
}

export function __resetWordsForTests() { kept = null; checked.clear(); }
