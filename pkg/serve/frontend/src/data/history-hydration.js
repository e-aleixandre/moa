// history-hydration.js — per-session authority boundary for cached transcripts

import { store, updateSession } from './store.js';

// An init normally arrives in a single network turn. Waiting 300ms avoids a
// distracting mount/unmount flash while still making a genuinely slow snapshot
// apparent before it feels stalled.
export const HISTORY_HYDRATION_GRACE_MS = 300;
// A resumed delta normally arrives in one fast round trip. Give it a longer
// chance to confirm its cached base before showing the tail.
export const HISTORY_DELTA_HYDRATION_GRACE_MS = 1500;

const tailTimers = new Map();

// Terminal subagent outcomes are local projections of the sidecar rather than
// durable history rows. They may follow a durable message without invalidating
// a delta whose server suffix will re-send and reconcile that outcome.
function isTerminalSubagentOutcome(row) {
  return row?._type === 'tool_start' && row.tool_name === 'subagent'
    && (row.status === 'done' || row.status === 'error' || row.status === 'cancelled');
}

// Optimistic user messages have an ID before the POST that makes it durable
// has completed. Do not offer that provisional ID as a server tree anchor.
export function lastDurableHistoryAnchor(messages) {
  for (let index = (messages?.length || 0) - 1; index >= 0; index--) {
    const row = messages[index];
    if (row?._msg_id && !row._optimistic) return { id: row._msg_id, index };
  }
  return null;
}

export function canAppendHistoryDelta(messages, deltaBase) {
  const anchor = lastDurableHistoryAnchor(messages);
  if (!anchor || anchor.id !== deltaBase) return false;
  return messages.slice(anchor.index + 1).every(isTerminalSubagentOutcome);
}

function clearTailTimer(id) {
  const timer = tailTimers.get(id);
  if (timer !== undefined) clearTimeout(timer);
  tailTimers.delete(id);
}

function cachedTranscriptMayBeBehind(session) {
  const hasCachedTranscript = (session.messages || []).length > 0;
  if (!hasCachedTranscript) return true;
  if (!session.unseen) return false;
  return (session.historyCacheSeq || 0) < (session.unseenSeq || 0);
}

// A roster entry retains its last rendered messages while its socket is away.
// Mark the brief interval from opening that socket through its init snapshot so
// the stream can distinguish a useful cached view from authoritative history.
export function beginHistoryHydration(id, {
  deltaResume = false, reconnecting = false, automaticRetry = false,
} = {}) {
  const session = store.get().sessions[id];
  if (!session) return false;
  // A transient disconnect can make even a previously current cache
  // uncertain. Never restart a grace period already running or visible.
  if (session.historyPending && (!reconnecting || session.historyTailNeeded)) return false;
  clearTailTimer(id);
  // since_msg is only a request. A server may reject its base and send a full
  // init, so hiding a possibly missing tail before init confirms delta_base
  // would present stale cached history as current. A successful delta init
  // settles before the longer resume grace period in the usual case.
  const historyTailNeeded = reconnecting || cachedTranscriptMayBeBehind(session);
  updateSession(id, {
    historyPending: true,
    // Keep Retry in place across background attempts, not manual retries.
    historyStale: automaticRetry && !!session.historyStale,
    // These are display-only. Keep the acknowledgement cursor below separate:
    // historyHydrated still means exactly "this init was shown".
    historyTailNeeded,
    historyTailReady: false,
    historyHydrated: false,
    readCandidateSeq: 0,
  });
  if (historyTailNeeded) {
    tailTimers.set(id, setTimeout(() => {
      tailTimers.delete(id);
      const current = store.get().sessions[id];
      if (current?.historyPending && current.historyTailNeeded) {
        updateSession(id, { historyTailReady: true });
      }
    }, deltaResume ? HISTORY_DELTA_HYDRATION_GRACE_MS : HISTORY_HYDRATION_GRACE_MS));
  }
  return true;
}

// The init envelope is authoritative about whether the server accepted a
// requested delta base. A confirmed delta makes the retained transcript
// current before its rows are appended. A full fallback keeps any visible
// tail, but must not reveal one just as a fast init lands.
export function confirmHistoryHydrationInit(id, { deltaBase = false } = {}) {
  const session = store.get().sessions[id];
  if (!session?.historyPending) return false;
  clearTailTimer(id);
  if (deltaBase) {
    updateSession(id, { historyTailNeeded: false, historyTailReady: false });
  }
  return true;
}

// An init snapshot clears the boundary. A failed attempt leaves an explicit
// stale boundary in its place, because cached history is not authority to
// dismiss attention. The caller decides whether it is safe to acknowledge
// attention; this module only owns presentation state and has no network
// dependency.
export function finishHistoryHydration(id, {
  stale = false,
  shown = false,
} = {}) {
  // A session can be deleted while its grace timer is pending. The store entry
  // is already gone by the time syncConnections settles that socket, but its
  // timer must still be released before the absent-session early return.
  clearTailTimer(id);
  const session = store.get().sessions[id];
  if (!session) return false;
  updateSession(id, {
    historyPending: false,
    historyStale: stale,
    historyTailNeeded: false,
    historyTailReady: false,
    // The cache sequence is visual provenance only. readCandidateSeq is reset
    // when hydration begins, so it is nonzero here only for this init.
    historyCacheSeq: shown ? (session.readCandidateSeq || 0) : (session.historyCacheSeq || 0),
    historyHydrated: shown,
  });
  return true;
}
