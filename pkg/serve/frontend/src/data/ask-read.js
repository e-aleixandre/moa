// ask-read.js — which answers to what the user asked about a question they
// have read. Kept by this device: the server does not record it. An answer the
// user wrote after is read wherever that was, so asking again settles it on
// every device.

import { setState, store } from './store.js';

const KEY = 'moa-ask-read';
const MAX_KEPT = 200;
const EMPTY = {};

function load() {
  try {
    const kept = JSON.parse(localStorage.getItem(KEY) || '{}');
    return kept && typeof kept === 'object' && !Array.isArray(kept) ? kept : {};
  } catch { return {}; }
}

let loaded = null;
export const askRead = (state) => state?.askRead || (loaded ||= load()) || EMPTY;

// Messages are numbered in the order they were written, whatever the question,
// so the last one read of an earlier version still counts for the new one.
const readUpTo = (read, ids) => Math.max(0, ...ids.map((id) => Number(read[id]) || 0));

// freshReply is the newest answer the user has not read, or null.
export function freshReply(thread, ids, read) {
  const last = thread?.[thread.length - 1];
  return last?.role === 'agent' && last.id > readUpTo(read, ids) ? last : null;
}

export function markAskRead(ids, message) {
  const read = askRead(store.get());
  if (!message || readUpTo(read, ids) >= message.id) return;
  const next = { ...read, [ids[0]]: message.id };
  // The oldest go first: their questions closed long ago.
  const keys = Object.keys(next).sort((a, b) => next[b] - next[a]).slice(0, MAX_KEPT);
  const kept = Object.fromEntries(keys.map((id) => [id, next[id]]));
  try { localStorage.setItem(KEY, JSON.stringify(kept)); } catch { /* this visit only */ }
  setState({ askRead: kept });
}

export const askIdsOf = (item) => [item.id, ...(item.replaces || [])];

// talkOf — what a question's row says of its talk: "waiting" for an answer,
// "new" with one to read, or null. What was read adds nothing to a row.
export function talkOf(item, read) {
  if (item?.kind !== 'question' || !item.thread?.length) return null;
  if (item.thread_waiting) return 'waiting';
  return freshReply(item.thread, askIdsOf(item), read) ? 'new' : null;
}

export function __resetAskReadForTests() { loaded = null; }
