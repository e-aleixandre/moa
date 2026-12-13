// history-window.js — reading the past inside the conversation stream.
//
// A search result can lie thousands of messages back, before several
// compactions. Instead of paging the live tail back to it, the stream swaps in
// a window of the transcript around that message (GET history?around=), and
// the reader scrolls from there: up loads older pages (history-paging.js reads
// the window's cursor while one is open), down loads newer ones (?after=).
//
// The window lives beside the live conversation, never in it: session.messages
// keeps following the WebSocket, so nothing that arrives while the reader is in
// the past lands at the end of what they are reading or moves their scroll.
// When the window reaches the tail it is joined to the live messages and the
// stream is live again; "Latest" drops it and goes back to the live tail.

import { receiveReactions } from './ws/reactions.js';
import { api } from './api.js';
import { attachHistoryResults, normalizeHistory } from './ws/history.js';
import { store, updateSession } from './store.js';
import { settleFreshMarkers } from './start-fresh.js';
import { isNewsRecord } from './read-cursor.js';

export const AROUND_LIMIT = 150;
export const NEWER_PAGE_SIZE = 100;

const msgIdOf = (record) => record?._msg_id || record?.msg_id || '';

// Per session, never reset: a window's epoch tells its own pages from those of
// a window opened and closed before it, and an open request from a later one.
const epochs = new Map();
function nextEpoch(id) {
  const n = (epochs.get(id) || 0) + 1;
  epochs.set(id, n);
  return n;
}

// The window is history only: no live run may draw into it. Finished
// subagents stay (their cards keep their colour), running ones and the
// questions waiting on the live turn belong to the tail.
function finishedSubagents(subagents) {
  if (!subagents) return subagents;
  const settled = (s) => s && s.status !== 'running' && s.status !== 'cancelling';
  if (Array.isArray(subagents)) return subagents.filter(settled);
  return Object.fromEntries(Object.entries(subagents).filter(([, s]) => settled(s)));
}

// streamSession — the session as the conversation stream draws it. While a
// window is open that is the window: its messages, its paging cursor, and none
// of the live turn (streaming text, queued steers) that belongs at the tail.
// Cached per session object so every render of the same state draws the same
// view (its identity is what the stream's effects compare).
const views = new WeakMap();
export function streamSession(session) {
  const w = session?.historyWindow;
  if (!w) return session;
  const cached = views.get(session);
  if (cached) return cached;
  const view = {
    ...session,
    messages: w.messages,
    streamingText: '',
    thinkingText: '',
    pendingSteers: [],
    pendingAsk: null,
    pendingSecrets: [],
    subagents: finishedSubagents(session.subagents),
    historyTruncated: false,
    historyPending: false,
    historyHydrated: true,
    historyStale: false,
    olderHistory: {
      before: w.nextBefore, hasMore: w.hasMore, loading: w.loadingOlder,
      epoch: w.epoch, prependVersion: w.prependVersion,
    },
    liveMessages: session.messages || [],
  };
  views.set(session, view);
  return view;
}

// newSinceWindow counts what the live conversation said after the reader went
// into the past: the number on the way back.
export function newSinceWindow(session) {
  const w = session?.historyWindow;
  const live = session?.liveMessages || (w ? session.messages : null);
  if (!w || !Array.isArray(live)) return 0;
  let from = 0;
  if (w.liveMark) {
    for (let i = live.length - 1; i >= 0; i--) {
      if (msgIdOf(live[i]) === w.liveMark) { from = i + 1; break; }
    }
  } else {
    from = w.liveLength || 0;
  }
  let count = 0;
  for (let i = from; i < live.length; i++) {
    const m = live[i];
    if (isNewsRecord(m) || (m?.role === 'user' && !m._type)) count += 1;
  }
  return count;
}

function lastMsgId(messages) {
  for (let i = (messages?.length || 0) - 1; i >= 0; i--) {
    const id = msgIdOf(messages[i]);
    if (id) return id;
  }
  return '';
}

// joinLive puts the live messages after a window that reached the tail: from
// the newest message both hold, the live array continues the window. Without
// one in common the window stands alone (it is the server's tail).
export function joinLive(windowMessages, live) {
  const at = new Map();
  (live || []).forEach((m, i) => { const id = msgIdOf(m); if (id) at.set(id, i); });
  for (let i = windowMessages.length - 1; i >= 0; i--) {
    const id = msgIdOf(windowMessages[i]);
    if (!id || !at.has(id)) continue;
    // The registry can also hold terminal siblings awaiting batch persistence.
    // Match both assistant and call, never a provider ID alone.
    const joined = windowMessages.slice(0, i + 1);
    for (let j = i; j >= 0 && msgIdOf(joined[j]) === id; j--) {
      const row = joined[j];
      if (row.status !== 'unknown' && !row.outputNotLoaded) continue;
      const current = live.find(m => msgIdOf(m) === id && m.tool_call_id === row.tool_call_id);
      if (!current || current.status === 'unknown') continue;
      // A known outcome wins over stale activity, but a matching loaded
      // result is more useful than the page's summary.
      if (row.outputNotLoaded && (current.status !== row.status || current.result == null)) continue;
      joined[j] = current;
    }
    return [...joined, ...live.slice(at.get(id) + 1)];
  }
  return windowMessages;
}

function appendDeduped(current, page) {
  const seen = new Set(current.map(msgIdOf).filter(Boolean));
  return [...current, ...page.filter((m) => !msgIdOf(m) || !seen.has(msgIdOf(m)))];
}

// The window reached the tail: it becomes the live conversation, with the older
// cursor it had, so scrolling up keeps paging from where it is.
function settleIntoLive(id, w) {
  const current = store.get().sessions[id];
  if (!current) return;
  const older = current.olderHistory || { epoch: 0 };
  updateSession(id, {
    messages: settleFreshMarkers(joinLive(w.messages, current.messages || [])),
    historyWindow: null,
    historyTruncated: false,
    olderHistory: {
      before: w.nextBefore, hasMore: w.hasMore, loading: false,
      epoch: (older.epoch || 0) + 1, prependVersion: w.prependVersion,
    },
  });
}

function outcomeOf(error) {
  const message = String(error?.message || '');
  if (message.startsWith('410:') || message.startsWith('404:')) return 'gone';
  return 'error';
}

// openHistoryWindow loads the transcript around msgId in one request and puts
// the stream there. Resolves 'ok', 'gone' (the message is not on this branch
// any more), 'error', or 'stale' when a later jump, or leaving the
// conversation, overtook it before it answered.
export async function openHistoryWindow(id, msgId) {
  const epoch = nextEpoch(id);
  let res;
  try {
    res = await api('GET', `/api/sessions/${encodeURIComponent(id)}/history?around=${encodeURIComponent(msgId)}&limit=${AROUND_LIMIT}`);
  } catch (error) {
    return epochs.get(id) === epoch ? outcomeOf(error) : 'stale';
  }
  if (epochs.get(id) !== epoch) return 'stale';
  const current = store.get().sessions[id];
  if (!current) return 'error';
  receiveReactions(id, res?.reactions);
  const previous = current.historyWindow;
  const w = {
    messages: settleFreshMarkers(normalizeHistory(res?.messages || [])),
    nextBefore: res?.next_before || '',
    hasMore: !!res?.has_more,
    nextAfter: res?.next_after || '',
    hasNewer: !!res?.has_newer,
    loadingOlder: false,
    loadingNewer: false,
    epoch,
    // Continues the live counter so opening the window is not read as an
    // older page arriving (the stream restores its scroll on every bump).
    prependVersion: previous ? previous.prependVersion : (current.olderHistory?.prependVersion || 0),
    // Where the live conversation stood, to count what arrives after.
    liveMark: previous ? previous.liveMark : lastMsgId(current.messages),
    liveLength: previous ? previous.liveLength : (current.messages || []).length,
  };
  if (!w.hasNewer) settleIntoLive(id, w);
  else updateSession(id, { historyWindow: w });
  return 'ok';
}

function patchWindow(id, patch) {
  const w = store.get().sessions[id]?.historyWindow;
  if (w) updateSession(id, { historyWindow: { ...w, ...patch } });
}

// loadNewerHistory appends the next page after the window, towards the tail.
export async function loadNewerHistory(id) {
  const w = store.get().sessions[id]?.historyWindow;
  if (!w || w.loadingNewer || !w.hasNewer || !w.nextAfter) return false;
  const epoch = w.epoch;
  patchWindow(id, { loadingNewer: true });
  try {
    const res = await api('GET', `/api/sessions/${encodeURIComponent(id)}/history?after=${encodeURIComponent(w.nextAfter)}&limit=${NEWER_PAGE_SIZE}`);
    const now = store.get().sessions[id]?.historyWindow;
    if (!now || now.epoch !== epoch) return false;
    receiveReactions(id, res?.reactions);
    const raw = res?.messages || [];
    const prefix = now.messages.slice();
    attachHistoryResults(prefix, raw);
    const messages = settleFreshMarkers(appendDeduped(prefix, normalizeHistory(raw)));
    const next = { ...now, messages, loadingNewer: false, nextAfter: res?.next_after || '', hasNewer: !!res?.has_newer };
    if (!next.hasNewer) settleIntoLive(id, next);
    else updateSession(id, { historyWindow: next });
    return true;
  } catch (error) {
    const now = store.get().sessions[id]?.historyWindow;
    if (!now || now.epoch !== epoch) return false;
    // The window's end is no longer on this branch (a rewind): nothing after
    // it can be paged in, so the way forward is the live tail.
    if (outcomeOf(error) === 'gone') closeHistoryWindow(id);
    else patchWindow(id, { loadingNewer: false });
    return false;
  }
}

// closeHistoryWindow goes back to the live conversation. It also retires any
// window still on its way, so a late answer cannot reopen the past.
export function closeHistoryWindow(id) {
  nextEpoch(id);
  if (store.get().sessions[id]?.historyWindow) updateSession(id, { historyWindow: null });
}
