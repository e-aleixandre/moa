// owner-conversations.js — direct conversations between owners
// (decisions/conversaciones-entre-owners.md).
//
// The user reads them, never writes in them: a thread between two owners is
// read only, with Stop and Let them continue, and "Write to A / B" goes to
// that owner's own chat. A pair of owners may hold several threads, one per
// topic (subject); a thread is addressed by its id, and by (owner, other) —
// the pair's latest — where an older chat event recorded no id.

import { api } from './api.js';
import { clockHHMM, clockDayLabel } from './util/clock.js';

export { converseResultThread } from './util/converse-result.js';

export const OWNER_TURN_LIMIT = 12;

const enc = encodeURIComponent;

export function fetchOwnerThreads(ownerId) {
  return api('GET', `/api/owners/${enc(ownerId)}/conversations`).then((r) => (Array.isArray(r?.threads) ? r.threads : []));
}

export function fetchOwnerThread(ownerId, otherId) {
  return api('GET', `/api/owners/${enc(ownerId)}/conversations/${enc(otherId)}`);
}

// fetchOwnerThreadById — one conversation; ownerId is who reads it, so the
// server can name the other owner.
export function fetchOwnerThreadById(threadId, ownerId = '') {
  const q = ownerId ? `?owner=${enc(ownerId)}` : '';
  return api('GET', `/api/owner-conversations/${enc(threadId)}${q}`);
}

export function stopOwnerThread(threadId) {
  return api('POST', `/api/owner-conversations/${enc(threadId)}/stop`);
}

export function continueOwnerThread(threadId) {
  return api('POST', `/api/owner-conversations/${enc(threadId)}/continue`);
}

// The session panel page of a thread with another owner: that thread when
// its id is known, else the pair's latest.
export function ownerThreadPage(otherId, threadId = 0) {
  return threadId ? `ownerThread:${otherId}:${threadId}` : `ownerThread:${otherId}`;
}

function when(ms, now) {
  if (!ms) return '';
  const day = clockDayLabel(ms, now);
  const hour = clockHHMM(ms);
  return day ? `${day} ${hour}` : hour;
}

// threadStatus — the live bar of an open thread: what is happening and the
// one thing the user can do about it. Null when the thread has ended and
// nothing is held: there is nothing to stop or let continue.
export function threadStatus(thread, now = Date.now()) {
  if (!thread) return null;
  const limit = thread.limit || OWNER_TURN_LIMIT;
  if (thread.state === 'stopped') {
    return { tone: 'stopped', text: 'Stopped by you', action: 'continue' };
  }
  if (thread.state === 'paused_limit') {
    return { tone: 'paused', text: `Paused after ${limit} turns`, action: 'continue' };
  }
  if (thread.live) {
    return { tone: 'live', text: `Talking now · turn ${thread.burst} of ${limit}`, action: 'stop' };
  }
  // An open thread can still hold a message its recipient could not take.
  if (thread.held > 0) {
    return { tone: 'paused', text: thread.held === 1 ? '1 message not delivered' : `${thread.held} messages not delivered`, action: 'continue' };
  }
  return null;
}

// threadRowStatus — the one word a list row says about a thread.
export function threadRowStatus(thread, now = Date.now()) {
  const limit = thread?.limit || OWNER_TURN_LIMIT;
  if (!thread) return { text: '', tone: '' };
  if (thread.state === 'stopped') return { text: 'Stopped', tone: 'warn' };
  if (thread.state === 'paused_limit') return { text: `Paused · ${limit}/${limit}`, tone: 'warn' };
  if (thread.live) return { text: `Live · turn ${thread.burst}/${limit}`, tone: 'live' };
  return { text: thread.last ? `Ended ${when(thread.last.created_at, now)}` : '', tone: '' };
}

// threadItems — the thread as it is read: turns grouped by who speaks (the
// first of a run carries the face, the name and the hour), and the card of a
// task the first time a message names it.
export function threadItems(messages = [], tasks = {}) {
  const out = [];
  let prev = null;
  const shown = new Set();
  for (const m of messages || []) {
    const first = prev !== m.from_owner_id;
    prev = m.from_owner_id;
    out.push({ type: 'msg', id: `m${m.id}`, first, message: m });
    if (m.task_id && !shown.has(m.task_id)) {
      shown.add(m.task_id);
      const task = tasks?.[m.task_id] || tasks?.[String(m.task_id)] || { id: m.task_id, title: `Task #${m.task_id}`, status: '' };
      out.push({ type: 'task', id: `t${m.task_id}`, task });
      prev = null;
    }
  }
  return out;
}

// ownerById — the roster entry for an id, or a stand-in with the name the
// thread recorded, so a deleted owner still reads as who it was.
export function ownerById(owners = [], id, name = '') {
  return (owners || []).find((o) => o?.id === id) || { id, name: name || 'Owner' };
}

// ownerByRef — the roster entry a tool call named, by id or by name (the
// converse tool accepts both).
export function ownerByRef(owners = [], ref = '') {
  const key = String(ref || '').trim();
  if (!key) return null;
  return (owners || []).find((o) => o?.id === key)
    || (owners || []).find((o) => String(o?.name || '').trim().toLowerCase() === key.toLowerCase())
    || null;
}
