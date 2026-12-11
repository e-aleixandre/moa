// read-cursor.js — where the user stopped reading a conversation.
//
// The server keeps one cursor per session (read_through_msg_id: the id of the
// last message that was on the user's screen) and moves it only forward. This
// module reads it against the transcript the client holds, and moves it when
// the reader has really seen more.
//
// "New" means an assistant message with text after the cursor: the user's own
// words are never news, and tool activity is part of the reply it serves.

import { api } from './api.js';
import { store, updateSession } from './store.js';

const msgIdOf = (record) => record?._msg_id || record?.msg_id || '';

// The last record carrying msgId: one server message can become several
// records (its text, then each tool call), and reading it means reading all.
export function recordIndex(messages, msgId) {
  if (!msgId || !Array.isArray(messages)) return -1;
  for (let i = messages.length - 1; i >= 0; i--) {
    if (msgIdOf(messages[i]) === msgId) return i;
  }
  return -1;
}

export function isNewsRecord(record) {
  if (record?.role !== 'assistant' || record._type) return false;
  const content = record.content;
  if (typeof content === 'string') return content.trim() !== '';
  return Array.isArray(content) && content.some((c) => c?.type === 'text' && (c.text || '').trim() !== '');
}

// unreadAfter describes what follows the cursor in the transcript this client
// holds, or null when the cursor is unknown or nothing is new.
//   afterIndex  the cursor's record (-1: before everything held)
//   firstIndex  the first new record
//   count       new records from firstIndex on
//   partial     the cursor is older than the history loaded, so more came
//               before what is counted
export function unreadAfter(session) {
  const cursor = session?.readThroughMsgId;
  const messages = session?.messages;
  if (typeof cursor !== 'string' || !Array.isArray(messages)) return null;
  let afterIndex = cursor ? recordIndex(messages, cursor) : -1;
  let partial = false;
  if (cursor && afterIndex < 0) {
    // Not held: older than the loaded window, or on a branch the user left.
    if (!(session.historyTruncated || session.olderHistory?.hasMore)) return null;
    partial = true;
  }
  let firstIndex = -1;
  let count = 0;
  for (let i = afterIndex + 1; i < messages.length; i++) {
    if (!isNewsRecord(messages[i])) continue;
    if (firstIndex < 0) firstIndex = i;
    count++;
  }
  if (!count) return null;
  return { afterIndex, firstIndex, count, partial };
}

// countNewFrom counts the new records from index on: the divider keeps its
// place during a visit while the number under it can still grow.
export function countNewFrom(messages, index) {
  let count = 0;
  for (let i = Math.max(0, index); i < (messages?.length || 0); i++) {
    if (isNewsRecord(messages[i])) count++;
  }
  return count;
}

// The id a record index reads through: the nearest record at or before it
// that the server knows by id (optimistic echoes are not on the branch yet).
export function readableIdAt(messages, index) {
  for (let i = Math.min(index, (messages?.length || 0) - 1); i >= 0; i--) {
    const record = messages[i];
    if (msgIdOf(record) && !record._optimistic) return { id: msgIdOf(record), index: i };
  }
  return null;
}

// laterCursor picks whichever of two cursors is further along the transcript,
// so a late answer or an older snapshot never pulls the reader's place back.
export function laterCursor(messages, current, incoming) {
  if (typeof current !== 'string') return incoming;
  if (typeof incoming !== 'string') return current;
  const a = current ? recordIndex(messages, current) : -1;
  const b = incoming ? recordIndex(messages, incoming) : -1;
  // A cursor this client cannot place is the server's word on a branch or a
  // history it does not hold: take it.
  if (incoming && b < 0) return incoming;
  return a > b ? current : incoming;
}

export function applyServerReadCursor(sessionId, msgId) {
  const session = store.get().sessions[sessionId];
  if (!session || typeof msgId !== 'string') return;
  const next = laterCursor(session.messages, session.readThroughMsgId, msgId);
  if (next !== session.readThroughMsgId) updateSession(sessionId, { readThroughMsgId: next });
}

const SEND_DELAY_MS = 400;
const pending = new Map(); // sessionId → { msgId, timer, inFlight }

// advanceReadCursor moves the cursor to the record at index when that is
// further than where it is. The store moves at once (the pill and the badge
// follow the reader); the server hears the furthest point after a short pause,
// one request at a time per session.
export function advanceReadCursor(sessionId, index) {
  if (typeof document !== 'undefined' && document.hidden) return;
  const session = store.get().sessions[sessionId];
  if (!session || typeof session.readThroughMsgId !== 'string') return;
  // While the reader is in the past (history-window.js) the stream's indexes
  // are the window's, not session.messages': nothing on screen is news.
  if (session.historyWindow) return;
  const target = readableIdAt(session.messages, index);
  if (!target) return;
  const current = session.readThroughMsgId ? recordIndex(session.messages, session.readThroughMsgId) : -1;
  if (target.index <= current) return;
  updateSession(sessionId, { readThroughMsgId: target.id });
  const entry = pending.get(sessionId) || {};
  entry.msgId = target.id;
  pending.set(sessionId, entry);
  if (!entry.timer && !entry.inFlight) entry.timer = setTimeout(() => flush(sessionId), SEND_DELAY_MS);
}

function flush(sessionId) {
  const entry = pending.get(sessionId);
  if (!entry) return;
  entry.timer = null;
  const msgId = entry.msgId;
  entry.msgId = null;
  if (!msgId) {
    pending.delete(sessionId);
    return;
  }
  entry.inFlight = true;
  api('POST', `/api/sessions/${sessionId}/read-cursor`, { msg_id: msgId })
    .then((res) => applyServerReadCursor(sessionId, res?.read_through_msg_id))
    .catch(() => {})
    .finally(() => {
      entry.inFlight = false;
      if (entry.msgId) entry.timer = setTimeout(() => flush(sessionId), SEND_DELAY_MS);
      else pending.delete(sessionId);
    });
}

export function summarizeUnread(sessionId, afterMsgId) {
  return api('POST', `/api/sessions/${sessionId}/unread-summary`, { after_msg_id: afterMsgId || '' }, { timeoutMs: 100000 });
}

export function __resetReadCursorForTests() {
  for (const entry of pending.values()) if (entry.timer) clearTimeout(entry.timer);
  pending.clear();
}
