// session-actions.js — API-backed session operations

import { afterPendingInits, api, retryHistoryHydration } from './api.js';
import { attentionNamespaceTransition, normalizeConversationProjection, normalizeHistory } from './ws-handlers.js';
import { triggerAttention, triggerFailed, addToast } from './notifications.js';
import {
  store, setState, updateSession, visibleSessionIds,
  hasDeferredSavedSessions, isSessionResolving,
} from './store.js';
export { hasDeferredSavedSessions, isSessionResolving };
import {
  assignToTile, setActiveSession, afterVisibilityChange, autoFillTiles, openSession,
  autoSelectMobile,
} from './tile-actions.js';
import { allSessionIds, clearSession } from './tileTree.js';
import { attentionArrival, forgetAttentionArrival, retainAttentionArrivals } from './attention-arrivals.js';
import { loadEvents } from './events.js'; // wake-on-event
import { closeArtifactsForMissingOwner, closeArtifactsForSession } from './artifacts.js';
import { closeSessionPanelForSession } from './session-panel.js';
import { beginOperation, endOperation, restoreDiscarded } from './steer-restore.js';
import { canRedirectSteer, ownQueue } from './composer-queue.js';
import { setSubagentQueue, subagentComposerKey, subagentQueue } from './subagent-queue.js';
import { rewoundFiles, placeRewoundMessage } from './rewind-edit.js';
import { rehydrateQuotes } from './quotes.js';
import { rehydrateMentions } from './util/mentions.js';
import { deviceZone } from './schedule-model.js';
import { normalizeErrorDetail, sameErrorDetail } from './provider-error.js';
import { claimProviderToast, loadProviderStatus } from './providers.js';
import { newerProviderExecution } from './provider-wait.js';
import { secretIdsOf, withoutSecret } from './secret-action.js';
import { closeHistoryWindow } from './history-window.js';

let nextRosterRequest = 0;
let lastAppliedRosterRequest = 0;
let lastRosterRevision = '';
let lastRosterMode = ''; // 'lite' | 'full' | ''
let lastServerInstance = '';
let wantFullSaved = false;
let savedConsumers = 0;
let fullSavedInFlight = null;
let lastInfos = new Map();
let adHocLoadedIds = new Set();
let adHocPollTicks = 0;
let failedLookupIds = new Set();
let pendingIdPromises = new Map();
let pendingIdResolvers = new Map();
let queuedBatchIds = new Set();
let batchScheduled = false;
let rosterClock = 0;
let fullSnapshotClock = 0;
let instanceResetClock = 0;
let idRosterClock = new Map();

function resetRosterTracking() {
  lastRosterRevision = '';
  lastRosterMode = '';
  lastServerInstance = '';
  wantFullSaved = false;
  fullSavedInFlight = null;
  lastInfos = new Map();
  adHocLoadedIds.clear();
  adHocPollTicks = 0;
  failedLookupIds.clear();
  pendingIdPromises.clear();
  pendingIdResolvers.clear();
  queuedBatchIds.clear();
  batchScheduled = false;
}

export function __resetSessionsForTests() {
  nextRosterRequest = 0;
  lastAppliedRosterRequest = 0;
  savedConsumers = 0;
  rosterClock = 0;
  fullSnapshotClock = 0;
  instanceResetClock = 0;
  idRosterClock.clear();
  resetRosterTracking();
  setState({
    savedSessionsLoaded: false,
    savedSessionsLoading: false,
    savedSessionsError: null,
    savedCounts: null,
    missingSessions: {},
  });
}

let prevSessionsRef = store.get().sessions;
store.subscribe((s) => {
  const prevWasNonEmpty = prevSessionsRef && Object.keys(prevSessionsRef).length > 0;
  prevSessionsRef = s.sessions;
  const nowEmpty = !s.sessions || Object.keys(s.sessions).length === 0;
  if (nowEmpty && !s.savedCounts && !s.savedSessionsLoading && (prevWasNonEmpty || !s.savedSessionsLoaded)) {
    resetRosterTracking();
  }
});

// newSteerId mints a client-side stable ID for an optimistic steer chip. The
// same ID is sent to the server and echoed back on the Steered event, so the
// chip has an authoritative identity from the moment it appears — no window
// where it must be reconciled by text. crypto.randomUUID is available in the
// secure contexts this app runs in (localhost / Tailscale HTTPS); the fallback
// keeps it working if that ever changes. The same mechanism mints the message
// ID of an optimistic user message (see sendMessage), which the server reuses
// for the message it appends, so the user_message broadcast dedups against it.
export function newSteerId() {
  try {
    if (typeof crypto !== 'undefined' && crypto.randomUUID) return 'c-' + crypto.randomUUID();
  } catch { /* fall through */ }
  return 'c-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 10);
}

// cacheExpiresAtMs parses the server's cache_expires_at into an epoch-ms number,
// returning 0 for absent/unparseable/non-positive values. The backend omits the
// field when not applicable (omitzero), but a defensive guard keeps a stray Go
// zero-time ("0001-01-01…", which parses to a negative number) from being
// treated as a real deadline and spinning up a pointless UI timer.
function cacheExpiresAtMs(iso) {
  if (!iso) return 0;
  const ms = Date.parse(iso);
  return Number.isFinite(ms) && ms > 0 ? ms : 0;
}

function rosterErrorDetail(raw, existing) {
  const detail = normalizeErrorDetail(raw);
  return detail && sameErrorDetail(existing?.errorDetail, detail) ? existing.errorDetail : detail;
}

// sameIds keeps the array a poll that changed nothing would rebuild, so an
// unchanged session still compares equal and the roster does not re-render.
function sameIds(prev, next) {
  const ids = next || [];
  return prev && prev.length === ids.length && prev.every((id, i) => id === ids[i]) ? prev : ids;
}

function rosterPendingReports(next, prev) {
  if (!(next?.count > 0)) return null;
  return prev?.count === next.count && prev.due_at === next.due_at ? prev : next;
}

function samePolledSession(existing, next) {
  return !!existing && Object.keys(next).every(key => Object.is(existing[key], next[key]));
}

// normalizeSessionInfo is the single SessionInfo-to-frontend-session mapping. Both
// roster snapshots and successful creates pass through it so their defaults,
// snake_case fields, and retained local/WS state stay identical.
function normalizeSessionInfo(info, existing, visible, requested = existing) {
  const cursorTransition = attentionNamespaceTransition(existing, info.attention_namespace || '');
  const staleCursorRoster = !!existing && !!info.attention_namespace && !cursorTransition.accepted;
  const sameCursorNamespace = !!existing && !!info.attention_namespace && !cursorTransition.reset
    && cursorTransition.namespace === info.attention_namespace;
  const serverRestarted = !!existing?.serverInstance && !!info.server_instance
    && existing.serverInstance !== info.server_instance;
  const transcriptReset = cursorTransition.reset || serverRestarted;
  const pollUnseenSeq = info.unseen_seq || 0;
  const localUnseenSeq = existing ? existing.unseenSeq || 0 : 0;
  const staleAcknowledgedOccurrence = sameCursorNamespace && !!info.unseen
    && pollUnseenSeq <= (existing.ackedThroughSeq || 0);
  const rosterCursorOlderThanLocal = sameCursorNamespace && pollUnseenSeq < localUnseenSeq;
  // A roster snapshot can arrive behind a live WS occurrence. Within one
  // namespace it may only advance the occurrence high-water; an older
  // snapshot must also leave the newer local dot untouched.
  const polledUnseen = staleCursorRoster || rosterCursorOlderThanLocal
    ? !!existing.unseen
    : !!info.unseen && !staleAcknowledgedOccurrence;
  const polledUnseenSeq = sameCursorNamespace
    ? Math.max(localUnseenSeq, pollUnseenSeq)
    : pollUnseenSeq;
  // A visible session has a live WS connection that owns its live-tracked
  // fields (state, config, context, plan). This poll response may already
  // be stale relative to WS events that arrived while the request was in
  // flight, so keep the WS-tracked values rather than reverting them.
  // Hidden sessions have no WS connection, so the poll is their only source
  // of truth and must refresh those fields. A *saved* session is visible
  // (e.g. just tapped to resume) but has NO socket either — syncConnections
  // never opens one for saved sessions — so the poll must own it too, or a
  // just-resumed session stays stuck 'saved' (grey dot, empty stream) until
  // the app is reopened.
  const wsOwns = existing && visible.has(info.id) && existing.state !== 'saved';
  const next = {
    id: info.id,
    title: info.title,
    state: wsOwns ? existing.state : info.state,
    model: wsOwns ? existing.model : info.model,
    provider: wsOwns ? existing.provider : info.provider,
    thinking: wsOwns ? existing.thinking : (info.thinking || ''),
    fast: wsOwns ? existing.fast : !!info.fast,
    fastSupported: wsOwns ? existing.fastSupported : !!info.fast_supported,
    fastNote: wsOwns ? existing.fastNote : (info.fast_note || ''),
    daybreak: wsOwns ? existing.daybreak : !!info.daybreak,
    daybreakSupported: wsOwns ? existing.daybreakSupported : !!info.daybreak_supported,
    cwd: info.cwd,
    // created — when the session began. Server-owned and immutable, so the
    // poll is its only source; the session panel prints it as the run's start.
    created: info.created ? Date.parse(info.created) : (existing ? existing.created : 0),
    updated: info.updated ? Date.parse(info.updated) : (existing ? existing.updated : 0),
    cacheExpiresAt: cacheExpiresAtMs(info.cache_expires_at),
    // Polled even with a socket open, since init does not carry it; a live
    // change during this request is newer than the answer (cold-return.js).
    keepToolWork: existing && existing.keepToolWorkRev !== requested?.keepToolWorkRev
      ? existing.keepToolWork : !!info.keep_tool_work,
    keepToolWorkRev: existing?.keepToolWorkRev,
    // Cache keep-alive, apart from the rest of the spend (already inside it).
    keepAlivePings: Number(info.keepalive?.pings) || 0,
    keepAliveCostUSD: Number(info.keepalive?.cost_usd) || 0,
    keepAliveSavedUSD: Number(info.keepalive?.saved_usd) || 0,
    error: wsOwns ? existing.error : (info.error || null),
    // The structured form of `error` when it is a credential failure. Owned by
    // the same source as `error`; an equal detail keeps its reference so an
    // unchanged roster tick is still recognised as unchanged.
    errorDetail: wsOwns ? (existing.errorDetail || null) : rosterErrorDetail(info.error_detail, existing),
    untrustedMcp: info.untrusted_mcp || false,
    // Who created the session: server-owned, omitted for ordinary user
    // sessions (see the Automation API's origin metadata). No WS event
    // tracks it, so the poll is the only source.
    origin: info.origin || '',
    // kind classifies a session that is not an ordinary conversation
    // ("owner"). The roster is fetched WITH the owner conversations — they
    // must be openable and streamable like any session — and every list
    // projection filters on this instead (see util/project-sessions.js
    // `isOrdinarySession`). Server-owned; the poll is its only source.
    kind: info.kind || '',
    // ownerId / ownerName — the project owner this session reports to, when
    // its codebase has one. It is what the header's Owner chip says and the
    // door it opens; a client cannot derive it (it needs core.CodebaseKey).
    ownerId: info.owner_id || '',
    ownerName: info.owner_name || '',
    // detachedOwnerId / detachedOwnerName — the owner the user detached this
    // session from. The server sends these INSTEAD of owner_id, so every
    // owner grouping leaves it out; only the panel reads them, to offer the
    // reattach.
    detachedOwnerId: info.detached_owner_id || '',
    detachedOwnerName: info.detached_owner_name || '',
    // MCP health summary (poll-driven server truth): {total, ready,
    // unhealthy, auth_required, ...} or null when the session has no MCP servers. Not WS-owned —
    // it reflects the manager's live state, refreshed on each poll.
    mcp: info.mcp || null,
    messages: existing ? existing.messages : [],
    // Reactions travel with the transcript over WS, never in SessionInfo.
    reactions: existing?.reactions,
    // The roster has no read cursor. Dropping it while the user is reading
    // disables scroll tracking until the next socket init.
    readThroughMsgId: transcriptReset ? undefined : existing?.readThroughMsgId,
    // A socket's init snapshot is the authority for retained cached
    // messages. Polling has no history, so it must never clear this visual
    // boundary while that snapshot is still in flight.
    historyPending: transcriptReset ? false : (existing ? !!existing.historyPending : false),
    // The roster has no transcript authority. Preserve both a failed
    // hydration boundary and proof that a later init did render one. A
    // runtime replacement invalidates that proof: for a displayed transcript we
    // make the boundary visible, then replace its socket below. A hidden
    // transcript is simply no longer authoritative; it need not raise an
    // alarm until the user opens it.
    historyStale: transcriptReset ? visible.has(info.id) : (existing ? !!existing.historyStale : false),
    historyHydrated: transcriptReset ? false : (existing ? !!existing.historyHydrated : false),
    // Proof that this session's init arrived (see ws/init.js). The roster has
    // no transcript, so it carries the proof; a new runtime invalidates it and
    // the next socket's init sets it again.
    initReceived: transcriptReset ? false : (existing ? !!existing.initReceived : false),
    // Display-only provenance of retained rows. This survives opening a
    // socket so a brief reconnect does not advertise an up-to-date
    // transcript as behind.
    historyCacheSeq: cursorTransition.reset ? 0 : (existing ? existing.historyCacheSeq || 0 : 0),
    historyTailNeeded: existing ? !!existing.historyTailNeeded : false,
    historyTailReady: existing ? !!existing.historyTailReady : false,
    historyTruncated: existing ? !!existing.historyTruncated : false,
    // Backward pages are a client-side extension of the WS transcript.
    // The roster has no transcript authority, so preserve their cursor and
    // epoch exactly like cached messages.
    olderHistory: existing ? existing.olderHistory : undefined,
    // The stretch of the past the reader is in (history-window.js): client
    // state the roster knows nothing of, kept like the pages above.
    historyWindow: existing && !transcriptReset ? existing.historyWindow : undefined,
    contextPercent: wsOwns ? existing.contextPercent : (info.context_percent ?? (existing ? existing.contextPercent : -1)),
    providerExecution: cursorTransition.reset ? (info.provider_execution || null) : newerProviderExecution(existing?.providerExecution, info.provider_execution),
    contextWindow: wsOwns ? existing.contextWindow : (info.context_window || (existing ? existing.contextWindow : 0)),
    compactAt: wsOwns ? existing.compactAt : (info.compact_at || (existing ? existing.compactAt : 0)),
    compactAtMin: wsOwns ? existing.compactAtMin : (info.compact_at_min || (existing ? existing.compactAtMin : 0)),
    permissionMode: wsOwns ? existing.permissionMode : (info.permission_mode || (existing ? existing.permissionMode : 'yolo')),
    // Only its socket says when a prompt ends. Without one, the roster's own
    // state and ids say what waits.
    pendingPerm: wsOwns ? existing.pendingPerm : null,
    pendingAsk: wsOwns ? existing.pendingAsk : null,
    pendingSecrets: wsOwns ? existing.pendingSecrets : null,
    // A resolution leaves a client-only transcript-tail notice. The roster
    // does not carry this display state, so polling must not
    // erase it before the user can read it.
    pendingSteers: existing ? existing.pendingSteers : null,
    streamingText: existing ? existing.streamingText : null,
    thinkingText: existing ? existing.thinkingText : null,
    runningTool: existing ? existing.runningTool : null,
    flash: existing ? existing.flash : null,
    subagentCount: existing ? existing.subagentCount : 0,
    // Live async subagents + background bash jobs as the roster counts them.
    // Whoever saw the session last is the authority: a visible session's
    // socket (subagentCount / subagents, marked 'socket' by its init), or the
    // poll for one nobody watches — whose zero must beat any stale socket state.
    backgroundJobs: info.background_jobs || 0,
    // Roster-authoritative even with an open chat socket. Omission clears it.
    pendingReports: rosterPendingReports(info.pending_reports, existing?.pendingReports),
    // When a quiet run last showed life (server-decided, see data/silence.js).
    silentSince: info.silent_since ? Date.parse(info.silent_since) : 0,
    jobsFrom: wsOwns ? 'socket' : 'roster',
    // Live subagent transcripts are WS-only state (fed by subagent_start/
    // event/end); the poll response knows nothing about them, so always
    // carry them over or the agent tray vanishes on every poll tick.
    subagents: existing ? existing.subagents : {},
    viewingSubagent: existing ? existing.viewingSubagent : null,
    // viewingBashJob is the read-only counterpart (a background command's
    // detail view); client UI-only too, so it survives a poll the same way.
    viewingBashJob: existing ? existing.viewingBashJob : null,
    // detailReturnView — where Back from bash/subagent detail should land
    // ("grid" when opened from the pane grid). Client UI-only; survives polls.
    detailReturnView: existing ? existing.detailReturnView : null,
    // dockOpen is the LiveBar panel's per-session open/closed preference (client
    // UI-only, no server field): preserved across polls exactly like
    // viewingSubagent, so switching sessions and back doesn't reset it.
    dockOpen: existing ? existing.dockOpen : false,
    // previewOpen — the LivePreview panel's per-session open state (client
    // UI-only, like dockOpen). Preserved across polls or the roster would
    // close the preview under the user every refresh.
    previewOpen: existing ? existing.previewOpen : false,
    // previewIntent — an address the chat asked Live Preview to open ({ url, at }).
    previewIntent: existing ? existing.previewIntent : null,
    autoVerifying: existing ? existing.autoVerifying : false,
    verifyDir: existing ? existing.verifyDir : null,
    verifyManual: existing ? existing.verifyManual : false,
    compacting: existing ? existing.compacting : false,
    backgroundCompaction: existing ? existing.backgroundCompaction : null,
    onOverage: existing ? existing.onOverage : false,
    // Per-request rate-limit percents remain as an old-server fallback;
    // current OpenAI usage comes from the provider-wide /api/usage snapshot.
    rlFiveHourPct: existing ? existing.rlFiveHourPct : undefined,
    rlSevenDayPct: existing ? existing.rlSevenDayPct : undefined,
    // Live per-run state fed by WS (run start timestamp + the running token
    // tally). The poll knows nothing about them, so carry them over or the
    // activity timer and the ↑/↓ token counts vanish on every poll tick.
    runStartedAtMs: existing ? existing.runStartedAtMs : null,
    runTokensUp: existing ? existing.runTokensUp : undefined,
    runTokensDown: existing ? existing.runTokensDown : undefined,
    // The cache summary is WS-only: init and cache_usage replace it with the
    // server's whole-history aggregate. A roster poll has no equivalent field,
    // so retain the last authoritative value instead of reverting the panel to
    // "no reading yet" whenever any polled field changes.
    cacheUsage: existing ? existing.cacheUsage : undefined,
    // Client-only counter of WS writes to the live per-run fields (see
    // nextRunEpoch in ws-handlers): a poll must not rewind it or an
    // in-flight send would misread "nothing happened meanwhile".
    runEpoch: existing ? existing.runEpoch : 0,
    tasks: existing ? existing.tasks : [],
    // Goal lifecycle and the MCP refresh counter are socket-owned. The
    // roster doesn't expose either, so keep them through its replacement.
    goalActive: existing ? existing.goalActive : false,
    goalObjective: existing ? existing.goalObjective : null,
    goalWorkDir: existing ? existing.goalWorkDir : null,
    goalIteration: existing ? existing.goalIteration : 0,
    goalStalled: existing ? existing.goalStalled : 0,
    goalVerifying: existing ? existing.goalVerifying : false,
    mcpTick: existing ? existing.mcpTick : 0,
    lastSeq: existing ? existing.lastSeq : 0,
    costUSD: wsOwns ? existing.costUSD : (info.cost_usd ?? (existing ? existing.costUSD : 0)),
    unseen: polledUnseen,
    attentionNamespace: cursorTransition.namespace,
    unseenSeq: cursorTransition.reset ? pollUnseenSeq : staleCursorRoster ? (existing.unseenSeq || 0) : polledUnseenSeq,
    ackedThroughSeq: cursorTransition.reset ? 0 : (existing ? existing.ackedThroughSeq || 0 : 0),
    // Only an authoritative WS init proves a rendered transcript boundary.
    // A roster response, including a fresh incarnation, must never set this.
    readCandidateSeq: cursorTransition.reset ? 0 : (existing ? existing.readCandidateSeq || 0 : 0),
    serverInstance: info.server_instance || (existing ? existing.serverInstance : ''),
    // One global client arrival sequence covers every session. Repeating
    // the same server-instance occurrence after a poll returns its original value.
    attentionArrival: staleCursorRoster ? (existing.attentionArrival || 0) : polledUnseen
      ? attentionArrival(info.id, pollUnseenSeq, info.attention_namespace || '')
      : (existing ? existing.attentionArrival || 0 : 0),
    // Server-owned session brief (cheap LLM status summary): attempting /
    // progress prose + freshness stamp. No WS event tracks it, so the poll
    // is the source of truth. Preserve the prior value when the poll omits
    // it (omitempty) so a not-yet-generated brief doesn't flicker.
    // Open password requests as the server names them: the only word on them
    // for a session no socket watches.
    secretIds: sameIds(existing?.secretIds, info.pending_secret_ids),
    questionIds: sameIds(existing?.questionIds, info.open_question_ids),
    // The question its owner has: { id, owner, raised }. Nothing is asked of
    // the user, so it only says what the session waits for.
    ownerQuestion: info.owner_question || null,
    briefAttempting: info.brief_attempting ?? (existing ? existing.briefAttempting : ''),
    briefProgress: info.brief_progress ?? (existing ? existing.briefProgress : ''),
    briefUpdated: info.brief_updated ? Date.parse(info.brief_updated) : (existing ? existing.briefUpdated : 0),
  };

  return { session: next, transcriptReset };
}

function normalizeSavedCounts(raw) {
  if (!raw || typeof raw !== 'object') return null;
  const total = Number.isFinite(raw.total) ? Math.max(0, raw.total) : 0;
  const allOrdinary = Number.isFinite(raw.all_ordinary) ? Math.max(0, raw.all_ordinary) : total;
  const byProject = {};
  for (const k of Object.keys(raw.by_project || {}).sort()) {
    const v = raw.by_project[k];
    if (Number.isFinite(v) && v > 0) byProject[k] = v;
  }
  const byOwner = {};
  for (const ownerId of Object.keys(raw.by_owner || {}).sort()) {
    const entry = raw.by_owner[ownerId];
    if (!entry || typeof entry !== 'object') continue;
    byOwner[ownerId] = {
      count: Number.isFinite(entry.count) ? Math.max(0, entry.count) : 0,
      latestUpdated: entry.latest_updated ? (Date.parse(entry.latest_updated) || 0) : 0,
    };
  }
  return { total, allOrdinary, byProject, byOwner };
}

function sameSavedCounts(a, b) {
  return a === b || (!!a && !!b && JSON.stringify(a) === JSON.stringify(b));
}

export function hasRosterDeltaRevision() {
  const s = store.get();
  return !!lastRosterRevision && (Object.keys(s.sessions).length > 0 || s.savedCounts !== null);
}

export async function loadSessions({ throwOnError = false } = {}) {
  const request = ++nextRosterRequest;
  const preState = store.get();
  const requested = preState.sessions;
  const requestFull = wantFullSaved
    || preState.savedSessionsLoaded
    || (savedConsumers > 0 && preState.savedCounts !== null);
  const reqMode = requestFull ? 'full' : 'lite';
  const canDelta = lastRosterRevision
    && lastRosterMode === reqMode
    && (Object.keys(requested).length > 0 || preState.savedCounts !== null);
  const sinceRev = canDelta ? lastRosterRevision : '';
  let responseRev = '';
  try {
    // WITH the owners: an owner's conversation is a session you open, stream
    // and read like any other, so the store has to hold it. What no list shows
    // is an owner among the ordinary sessions, and that is a filter on `kind`
    // at each projection rather than a hole in the roster — a roster missing a
    // session the user is reading would have it vanish on the next poll.
    const headers = {};
    if (!requestFull) headers['X-Moa-Sessions-Saved'] = 'counts';
    if (sinceRev) headers['X-Moa-Sessions-Since'] = sinceRev;
    const res = await api('GET', '/api/sessions?include=owners', null, {
      ...(Object.keys(headers).length > 0 ? { headers } : {}),
      ...(sinceRev ? { cache: 'no-store' } : { timeoutMs: 30000 }),
      onResponseHeaders: (h) => { responseRev = h?.get?.('X-Moa-Sessions-Rev') || ''; },
    });
    // Polls are allowed to overlap. Once a newer response has updated the
    // roster, an older snapshot is stale in every field, including the
    // process-scoped attention namespace.
    if (request < lastAppliedRosterRequest) return;

    const isArray = Array.isArray(res);
    const isLiteFull = !isArray && res && Array.isArray(res.sessions) && res.saved_counts != null;
    const isDelta = !isArray && !isLiteFull && res?.delta === true && Array.isArray(res.upserted) && Array.isArray(res.deleted);
    if (!isArray && !isLiteFull && !isDelta) {
      throw new TypeError('/api/sessions response is neither an array, a lite snapshot, nor a delta');
    }

    lastAppliedRosterRequest = request;
    const appliedAt = ++rosterClock;
    // An older server ignores X-Moa-Sessions-Saved and answers with the full array.
    const effectiveMode = isArray ? 'full' : (isLiteFull ? 'lite' : reqMode);
    if (effectiveMode === 'full') {
      wantFullSaved = true;
      fullSnapshotClock = appliedAt;
      adHocLoadedIds.clear();
      failedLookupIds.clear();
    }
    const nextRev = responseRev || (isDelta || isLiteFull ? (res.revision || '') : '');
    const sampleInfo = isArray ? res[0] : isLiteFull ? res.sessions[0] : res.upserted[0];
    const srvInstance = sampleInfo?.server_instance || (nextRev ? nextRev.split(':')[0] : lastServerInstance);
    const instanceChanged = !!(lastServerInstance && srvInstance && srvInstance !== lastServerInstance);
    if (srvInstance) lastServerInstance = srvInstance;
    if (instanceChanged) {
      instanceResetClock = appliedAt;
      adHocLoadedIds.clear();
    }

    lastRosterMode = effectiveMode;
    lastRosterRevision = nextRev;

    if (!isDelta) {
      const kept = new Map();
      if (effectiveMode === 'lite' && !instanceChanged) {
        for (const id of adHocLoadedIds) if (lastInfos.has(id)) kept.set(id, lastInfos.get(id));
      }
      lastInfos = kept;
    } else {
      for (const id of res.deleted) {
        idRosterClock.set(id, appliedAt);
        lastInfos.delete(id);
        adHocLoadedIds.delete(id);
      }
    }
    for (const info of isDelta ? res.upserted : (isArray ? res : res.sessions)) {
      idRosterClock.set(info.id, appliedAt);
      lastInfos.set(info.id, info);
      adHocLoadedIds.delete(info.id);
    }

    // Read the store AFTER the round-trip: WS handlers may have updated
    // sessions while the request was in flight, and rebuilding from a
    // pre-await snapshot would silently revert those (lost messages, perms).
    const state = store.get();
    const prev = state.sessions;
    const visible = new Set(visibleSessionIds(state));
    const sessions = isDelta ? { ...prev } : {};
    const replacedVisibleSessions = [];
    let sessionsChanged = false;
    const changedIds = [];
    if (isDelta) {
      for (const delId of res.deleted) {
        if (Object.prototype.hasOwnProperty.call(sessions, delId)) {
          delete sessions[delId];
          sessionsChanged = true;
        }
      }
    }
    // Re-normalize every non-saved session from its latest server SessionInfo
    // even on an empty delta: while a session was visible, normalizeSessionInfo
    // dropped WS-owned fields from an earlier delta, and once the user leaves
    // that session (or an optimistic local close was not mirrored on the
    // server) the retained SessionInfo must take effect.
    const fresh = isDelta ? new Set(res.upserted) : null;
    for (const info of lastInfos.values()) {
      if (fresh && !fresh.has(info) && info.state === 'saved' && prev[info.id]?.state === 'saved') continue;
      const existing = prev[info.id];
      const { session: next, transcriptReset } = normalizeSessionInfo(info, existing, visible, requested[info.id]);
      if (samePolledSession(existing, next)) {
        sessions[info.id] = existing;
      } else {
        sessions[info.id] = next;
        sessionsChanged = true;
        changedIds.push(info.id);
      }
      if (transcriptReset && visible.has(info.id) && existing?.state !== 'saved') {
        replacedVisibleSessions.push(info.id);
      }
    }
    // A full lite snapshot omits parked saved sessions outside the 12 recent
    // ordinary ones (including after a server restart, when every session is
    // saved). Keep visible conversations in place while resolving them by id.
    if (!isDelta) {
      if (effectiveMode === 'lite') {
        for (const visId of visible) {
          if (!sessions[visId] && prev[visId]) sessions[visId] = prev[visId];
        }
      }
      if (!sessionsChanged && Object.keys(prev).length !== Object.keys(sessions).length) {
        sessionsChanged = true;
      }
    }
    // Detect attention transitions (hidden sessions only)
    for (const id of changedIds) {
      const sess = sessions[id];
      const prevSess = prev[id];
      if (sess && prevSess && prevSess.state !== sess.state) {
        if (sess.state === 'permission' || sess.state === 'error') {
          if (!visible.has(id) && !(sess.secretIds?.length > 0)) {
            if (sess.state === 'error') {
              if (claimProviderToast(sess.errorDetail)) triggerFailed(sess, sess.error, state.soundEnabled);
            }
            else triggerAttention(sess, null, state.soundEnabled);
          }
        }
      }
    }

    const storePatch = {};
    if (sessionsChanged) storePatch.sessions = sessions;
    let countsChanged = false;
    if (effectiveMode === 'full') {
      if (!state.savedSessionsLoaded) storePatch.savedSessionsLoaded = true;
      if (state.savedSessionsLoading) storePatch.savedSessionsLoading = false;
      if (state.savedSessionsError !== null) storePatch.savedSessionsError = null;
      if (state.savedCounts !== null) storePatch.savedCounts = null;
      if (state.missingSessions && Object.keys(state.missingSessions).length > 0) storePatch.missingSessions = {};
    } else {
      const rawCounts = res.saved_counts;
      if (rawCounts != null) {
        const nextCounts = normalizeSavedCounts(rawCounts);
        if (!sameSavedCounts(state.savedCounts, nextCounts)) {
          storePatch.savedCounts = nextCounts;
          countsChanged = true;
        }
      }
      let nextMissing = instanceChanged ? {} : null;
      if (isDelta && res.deleted.length > 0) {
        for (const delId of res.deleted) {
          if (!(nextMissing || state.missingSessions)?.[delId]) {
            if (!nextMissing) nextMissing = { ...(state.missingSessions || {}) };
            nextMissing[delId] = true;
          }
        }
      }
      if (nextMissing && (!instanceChanged || Object.keys(state.missingSessions || {}).length > 0 || Object.keys(nextMissing).length > 0)) {
        storePatch.missingSessions = nextMissing;
      }
    }
    if (Object.keys(storePatch).length > 0) {
      setState(storePatch);
    }

    // An existing socket belongs to the superseded runtime incarnation and
    // cannot restore the transcript authority that the roster just revoked.
    // Replace it rather than waiting for the old transport to notice the reset.
    for (const id of replacedVisibleSessions) retryHistoryHydration(id);
    // Clean deleted sessions from tile tree
    const validIds = new Set(Object.keys(sessions));
    if (effectiveMode === 'full') {
      retainAttentionArrivals(validIds);
      closeArtifactsForMissingOwner(validIds);
    } else if (isDelta) {
      for (const delId of res.deleted) {
        forgetAttentionArrival(delId);
        closeArtifactsForSession(delId);
      }
    }
    const currentState = store.get();
    let tree = currentState.tileTree;
    let treeChanged = false;
    for (const sid of allSessionIds(tree)) {
      if (!validIds.has(sid)) {
        tree = clearSession(tree, sid);
        treeChanged = true;
      }
    }
    if (treeChanged) setState({ tileTree: tree });
    if (sessionsChanged || treeChanged) afterVisibilityChange();

    if (effectiveMode === 'lite') {
      const followUps = [];
      for (const visId of visibleSessionIds(store.get())) {
        if (store.get().sessions[visId] && !lastInfos.has(visId)) {
          followUps.push(ensureSession(visId, { revalidate: true }));
        }
      }
      if (failedLookupIds.size > 0) {
        const retry = [...failedLookupIds];
        failedLookupIds.clear();
        for (const id of retry) followUps.push(ensureSession(id));
      }
      if (isDelta && adHocLoadedIds.size > 0 && (countsChanged || ++adHocPollTicks >= 3)) {
        adHocPollTicks = 0;
        for (const id of adHocLoadedIds) followUps.push(ensureSession(id, { revalidate: true }));
      }
      if (followUps.length > 0) await Promise.all(followUps);
    }
  } catch (e) {
    console.error('loadSessions failed:', e);
    if (throwOnError) throw e;
  }
}

export function retainSavedSessions() {
  savedConsumers += 1;
  if (hasDeferredSavedSessions()) ensureSavedSessions();
  const unsub = store.subscribe((s) => {
    if (!s.savedSessionsLoaded && s.savedCounts !== null && !s.savedSessionsLoading && !s.savedSessionsError) {
      ensureSavedSessions();
    }
  });
  return () => {
    unsub();
    savedConsumers = Math.max(0, savedConsumers - 1);
  };
}

// ensureSavedSessions loads the complete saved session archive on demand (when
// entering Saved, opening ⌘K, viewing Owner Overview, or opening Tasks/EventHooks)
// and switches future delta polls to the full roster tracker.
export function ensureSavedSessions() {
  if (store.get().savedSessionsLoaded) return Promise.resolve(true);
  if (fullSavedInFlight) return fullSavedInFlight;
  wantFullSaved = true;
  setState({ savedSessionsLoading: true, savedSessionsError: null });
  fullSavedInFlight = loadSessions({ throwOnError: true })
    .then(() => {
      if (!store.get().savedSessionsLoaded) {
        setState({ savedSessionsLoading: false });
        return false;
      }
      return true;
    })
    .catch((e) => {
      if (!store.get().savedSessionsLoaded) {
        wantFullSaved = false;
        setState({
          savedSessionsLoading: false,
          savedSessionsError: String(e?.userMessage || e?.message || e || 'Could not load saved sessions'),
        });
      }
      return false;
    })
    .finally(() => {
      fullSavedInFlight = null;
    });
  return fullSavedInFlight;
}

async function flushQueuedSessionIds() {
  batchScheduled = false;
  const ids = [...queuedBatchIds];
  queuedBatchIds.clear();
  if (ids.length === 0) return;

  const startedAt = rosterClock;
  const resolveId = (id, val) => {
    const list = pendingIdResolvers.get(id);
    pendingIdResolvers.delete(id);
    pendingIdPromises.delete(id);
    if (list) for (const r of list) r(val);
  };

  if (store.get().savedSessionsLoaded) {
    const cur = store.get().sessions;
    for (const id of ids) resolveId(id, cur[id] || null);
    return;
  }

  try {
    const foundInfos = [];
    for (let i = 0; i < ids.length; i += 40) {
      const chunk = ids.slice(i, i + 40);
      const query = chunk.map(encodeURIComponent).join(',');
      const res = await api('GET', `/api/sessions?include=owners&ids=${query}`, null, { cache: 'no-store' });
      if (Array.isArray(res)) foundInfos.push(...res);
    }

    const wantedSet = new Set(ids);
    const byId = new Map();
    for (const info of foundInfos) {
      if (info?.id && wantedSet.has(info.id)) byId.set(info.id, info);
    }

    const state = store.get();
    const visible = new Set(visibleSessionIds(state));
    let nextSessions = null;
    let nextMissing = null;
    const replacedVisible = [];
    const confirmedDeleted = [];

    for (const id of ids) {
      if (
        state.savedSessionsLoaded
        || fullSnapshotClock > startedAt
        || instanceResetClock > startedAt
        || (idRosterClock.get(id) || 0) > startedAt
      ) {
        continue;
      }
      const info = byId.get(id);
      if (info) {
        lastInfos.set(id, info);
        adHocLoadedIds.add(id);
        const existing = (nextSessions || state.sessions)[id];
        const { session, transcriptReset } = normalizeSessionInfo(info, existing, visible, existing);
        if (!samePolledSession(existing, session)) {
          if (!nextSessions) nextSessions = { ...state.sessions };
          nextSessions[id] = session;
        }
        if (transcriptReset && visible.has(id) && existing?.state !== 'saved') {
          replacedVisible.push(id);
        }
        if ((nextMissing || state.missingSessions)?.[id]) {
          if (!nextMissing) nextMissing = { ...state.missingSessions };
          delete nextMissing[id];
        }
      } else {
        lastInfos.delete(id);
        adHocLoadedIds.delete(id);
        if ((nextSessions || state.sessions)[id]) {
          if (!nextSessions) nextSessions = { ...state.sessions };
          delete nextSessions[id];
          confirmedDeleted.push(id);
        }
        if (!(nextMissing || state.missingSessions)?.[id]) {
          if (!nextMissing) nextMissing = { ...(state.missingSessions || {}) };
          nextMissing[id] = true;
        }
      }
    }

    let tileTree = state.tileTree;
    let activeSession = state.activeSession;
    let layoutChanged = false;
    for (const id of confirmedDeleted) {
      const nextTree = clearSession(tileTree, id);
      if (nextTree !== tileTree) {
        tileTree = nextTree;
        layoutChanged = true;
      }
      if (activeSession === id) {
        activeSession = null;
        layoutChanged = true;
      }
      forgetAttentionArrival(id);
      closeArtifactsForSession(id);
      closeSessionPanelForSession(id);
    }

    if (nextSessions || nextMissing || layoutChanged) {
      setState({
        ...(nextSessions ? { sessions: nextSessions } : {}),
        ...(nextMissing ? { missingSessions: nextMissing } : {}),
        ...(layoutChanged ? { tileTree, activeSession } : {}),
      });
    }
    for (const id of replacedVisible) retryHistoryHydration(id);
    if (layoutChanged) afterVisibilityChange();

    const after = store.get().sessions;
    for (const id of ids) resolveId(id, after[id] || null);
  } catch {
    const cur = store.get();
    if (!cur.savedSessionsLoaded) {
      for (const id of ids) {
        if (!cur.sessions[id] && !cur.missingSessions?.[id] && failedLookupIds.size < 200) {
          failedLookupIds.add(id);
        }
      }
    }
    for (const id of ids) resolveId(id, cur.sessions[id] || null);
  }
}

// ensureSession resolves a single session (active or saved) into state.sessions,
// coalescing all IDs requested in the same microtask into one ?ids=... call.
export function ensureSession(id, { revalidate = false } = {}) {
  const clean = typeof id === 'string' ? id.trim() : '';
  if (!clean) return Promise.resolve(null);
  const state = store.get();
  if (!revalidate) {
    if (state.sessions[clean]) return Promise.resolve(state.sessions[clean]);
    if (state.savedSessionsLoaded || state.missingSessions?.[clean]) return Promise.resolve(null);
    if (pendingIdPromises.has(clean)) return pendingIdPromises.get(clean);
  } else if (state.savedSessionsLoaded) {
    return Promise.resolve(state.sessions[clean] || null);
  }

  const p = new Promise((resolve) => {
    const list = pendingIdResolvers.get(clean);
    if (list) list.push(resolve);
    else pendingIdResolvers.set(clean, [resolve]);
  });
  pendingIdPromises.set(clean, p);
  queuedBatchIds.add(clean);
  if (!batchScheduled) {
    batchScheduled = true;
    queueMicrotask(flushQueuedSessionIds);
  }
  return p;
}

// openOrLoadSession opens a session immediately when present in state.sessions,
// or fetches its SessionInfo on demand and opens (and auto-resumes if saved) it.
export async function openOrLoadSession(id) {
  if (!id) return false;
  if (openSession(id)) return true;
  const loaded = await ensureSession(id);
  return loaded ? openSession(id) : false;
}

// cadence runs fn every `ms`. start() begins a full period from now, for a
// caller that has just refreshed; start({ resume: true }) keeps the cadence it
// had before a pause, so a short trip to the background neither refreshes
// early nor lets the data age past one period.
function cadence(ms, fn) {
  let wait = null;
  let interval = null;
  let last = -Infinity;
  const fire = () => {
    last = Date.now();
    fn();
  };
  const stop = () => {
    if (wait) clearTimeout(wait);
    if (interval) clearInterval(interval);
    wait = null;
    interval = null;
  };
  return {
    start({ resume = false } = {}) {
      stop();
      if (!resume) {
        last = Date.now();
        interval = setInterval(fire, ms);
        return;
      }
      wait = setTimeout(() => {
        wait = null;
        interval = setInterval(fire, ms);
        fire();
      }, Math.max(0, last + ms - Date.now()));
    },
    stop,
    running: () => wait !== null || interval !== null,
  };
}

// The inbox is discovered through this poll, so keep both layouts on the
// same 15 s cadence. WebSockets still own visible-session updates.
// wake-on-event: the inbox rides this tick. The inbox names the sessions an
// event can be sent to, so refreshing it on a timer of its own would let the
// two disagree about what is open; it is also where an arrival is noticed
// and toasted (loadEvents diffs the ids it already knew).
// A tick that lands while a visible conversation is still receiving its
// init waits for it, like the foreground refresh does.
const poll = cadence(15000, () => afterPendingInits('poll', () => {
  if (!poll.running()) return; // stopped (hidden) while it waited
  loadSessions();
  loadEvents();
  // The providers badge rides the same tick: a credential that failed in a
  // session nobody is watching still shows on the Settings gear.
  loadProviderStatus();
  // An event or a report can wake a closed owner; the owners roster is the
  // only place the client learns it.
  import('./owners.js').then((m) => m.loadOwners()).catch(() => {});
  // Fallback for missed live invalidations.
  import('./for-you.js').then((m) => m.loadForYou()).catch(() => {});
}));

// One bounded window per burst, not a trailing debounce that a busy owner
// could postpone forever. A change during a read needs one more round.
let liveDirty = false;
let livePending = false;
export function invalidateRoster() {
  liveDirty = true;
  if (livePending || !poll.running()) return;
  livePending = true;
  setTimeout(() => afterPendingInits('live-roster', async () => {
    try {
      if (!poll.running() || !liveDirty) return;
      liveDirty = false;
      await Promise.all([
        loadSessions(),
        import('./owners.js').then((m) => m.loadOwners()),
        import('./for-you.js').then((m) => m.reloadAfterChange()),
      ]);
    } finally {
      livePending = false;
      if (liveDirty) invalidateRoster();
    }
  }), 250);
}

export function startPolling({ resume = false } = {}) {
  poll.start({ resume });
  if (!resume) liveDirty = false; // bootstrap or full foreground refresh
  else if (liveDirty) invalidateRoster();
}

export function stopPolling() {
  poll.stop();
}

// loadUsage refreshes the global plan usage snapshot. Failures keep the
// previous snapshot rather than clearing the widget.
// refresh names an on-demand provider to read now (Gemini's runs `agy usage`);
// force=true bypasses the provider poller's multi-minute cache interval.
export async function loadUsage({ refresh, force } = {}) {
  try {
    const query = refresh
      ? `?refresh=${encodeURIComponent(refresh)}${force ? '&force=1' : ''}`
      : '';
    const usage = refresh
      ? await api('GET', `/api/usage${query}`, null, { timeoutMs: 45000 })
      : await api('GET', '/api/usage');
    const prev = store.get().usage;
    if (usageUnchanged(prev, usage)) return;
    setState({ usage });
  } catch (e) {
    console.error('loadUsage failed:', e);
  }
}

function usageUnchanged(prev, next) {
  if (prev === next) return true;
  if (!prev || !next) return false;
  try {
    return JSON.stringify(prev) === JSON.stringify(next);
  } catch {
    return false;
  }
}

const usagePoll = cadence(60000, () => loadUsage());

// resume: back from a short absence, keep the minute's cadence instead of
// reading at once.
export function startUsagePolling({ resume = false } = {}) {
  if (!resume) loadUsage();
  usagePoll.start({ resume });
}

export function stopUsagePolling() {
  usagePoll.stop();
}

export async function createSession(opts) {
  // The device's zone is the one the session's agent schedules in (creator_tz).
  const sess = await api('POST', '/api/sessions', { tz: deviceZone(), ...opts }, { timeoutMs: 0 });
  // Advance the roster generation before publishing the session. A GET that
  // started before this successful create is a snapshot from before the new
  // session existed, so it must not be allowed to replace the local roster.
  lastAppliedRosterRequest = ++nextRosterRequest;
  const state = store.get();
  const id = sess.id;
  idRosterClock.set(id, ++rosterClock);
  lastInfos.set(id, sess);
  const visible = new Set(visibleSessionIds(state));
  const { session } = normalizeSessionInfo(sess, state.sessions[id], visible);
  const nextPatch = { sessions: { ...state.sessions, [id]: session } };
  if (state.missingSessions?.[id]) {
    const missing = { ...state.missingSessions };
    delete missing[id];
    nextPatch.missingSessions = missing;
  }
  setState(nextPatch);
  if (state.isMobile) {
    setActiveSession(id);
  } else {
    assignToTile(state.focusedTile, id);
  }
  return sess;
}

export async function deleteSession(id) {
  try {
    await api('DELETE', `/api/sessions/${id}`);
  } catch (e) {
    addToast({
      title: 'Could not delete session',
      detail: String(e.message || e),
      type: 'error',
    });
    throw e;
  }
  // A GET that began before this successful delete still contains the session.
  // Fence it before publishing local cleanup, as createSession does for a
  // pre-create roster snapshot.
  lastAppliedRosterRequest = ++nextRosterRequest;
  idRosterClock.set(id, ++rosterClock);
  lastInfos.delete(id);
  adHocLoadedIds.delete(id);
  failedLookupIds.delete(id);
  // Read the store after the await so concurrent WS updates to other
  // sessions aren't clobbered by a stale pre-request snapshot.
  const state = store.get();
  const sessions = { ...state.sessions };
  delete sessions[id];
  const tileTree = clearSession(state.tileTree, id);
  const activeSession = state.activeSession === id ? null : state.activeSession;
  forgetAttentionArrival(id);
  // A deleted conversation's references are gone, so the shared drawer must not
  // keep showing its collection. Closing (unloading) does not need this: the
  // artifacts API answers for a saved session.
  closeArtifactsForSession(id);
  // Its dossier goes with it, for the same reason.
  closeSessionPanelForSession(id);
  setState({ sessions, tileTree, activeSession });
  afterVisibilityChange();
  if (hasDeferredSavedSessions()) await loadSessions();
}

// closeSession "closes" a session: unlike deleteSession it keeps the
// conversation on disk — the server just unloads it from memory, so it lists as
// `saved` and reopens with resumeSession, losing nothing. It still has to drop
// the session from wherever it is currently visible (tile/activeSession),
// mirroring deleteSession, so the UI doesn't keep showing a closed session as
// if it were live.
//
// The server refuses (409) while the session is still working — a run, a
// pending permission, or background subagents/bash jobs whose output closing
// would kill. Surface that as a toast instead of failing silently: the user
// needs to know the session is still open, and what to do about it.
export async function closeSession(id) {
  try {
    await api('POST', `/api/sessions/${id}/close`);
  } catch (e) {
    const busy = String(e.message || e).startsWith('409');
    addToast({
      title: busy ? 'Session is still working' : 'Could not close session',
      detail: busy
        ? 'Cancel the run (or wait for background work to finish) before closing it.'
        : String(e.message || e),
      type: busy ? 'info' : 'error',
    });
    throw e;
  }
  markSessionClosedLocally(id);
  if (hasDeferredSavedSessions()) await loadSessions();
}

// markSessionClosedLocally reflects a close the server already committed, so
// the UI updates without waiting for the next poll (which can lag up to ~15s
// on mobile). Also used by Close owner, whose one server call does the close.
export function markSessionClosedLocally(id) {
  closeCount.set(id, (closeCount.get(id) || 0) + 1);
  updateSession(id, {
    state: 'saved',
    readCandidateSeq: 0,
  });
  const state = store.get();
  const tileTree = clearSession(state.tileTree, id);
  const activeSession = state.activeSession === id ? null : state.activeSession;
  setState({ tileTree, activeSession });
  // Hand the freed slot straight to another open session. Closing does NOT
  // remove the session from the store (it stays listed as `saved`), so the
  // app-level effect that re-fills when the session COUNT changes never fires
  // on this path: without this, closing the session you were looking at left
  // mobile on the "no open sessions" empty state (and a desktop tile blank)
  // while other sessions were still open — precisely what the drawer kept
  // listing. deleteSession never showed it because there the count does change.
  if (store.get().isMobile) autoSelectMobile();
  else autoFillTiles();
  afterVisibilityChange();
}

// cancelBashJob asks the server to stop a background command. The kill is
// echoed over the WebSocket (bash_job_end with status cancelled), which flips
// the job's status in the store, so there is nothing optimistic to write here.
// A refusal (the job already ended between the tap and the POST → 404) is
// surfaced as a toast rather than silently: the button was live, so the user
// expects an answer.
export async function cancelBashJob(sessionId, jobId) {
  try {
    return await api('POST', `/api/sessions/${sessionId}/bash-jobs/${jobId}/cancel`);
  } catch (e) {
    addToast({
      sessionId,
      title: 'Could not stop the job',
      detail: String(e.message || e).startsWith('404')
        ? 'It already finished.'
        : String(e.message || e),
      type: 'error',
    });
    throw e;
  }
}

// openBashJob opens a background bash job's read-only detail view (command,
// live output, stop). Unlike openPersistedSubagent there is no disk fallback:
// a bash job has no persisted transcript endpoint, and once it ends its output
// lands inline in the conversation as a card — so this only opens jobs still
// present in the store (i.e. the ones the LiveBar lists).
export function openBashJob(id, jobId, opts = {}) {
  const sess = store.get().sessions[id];
  if (!sess || !sess.subagents || !sess.subagents[jobId]) return;
  const patch = { viewingBashJob: jobId, viewingSubagent: null };
  if (opts.returnView != null) patch.detailReturnView = opts.returnView;
  updateSession(id, patch);
}

// attachmentToContent builds the local content needed for the immediate
// optimistic echo. Files remain file descriptors even before the send resolves.
function attachmentToContent(a) {
  if (a.isImage) {
    return { type: 'image', data: a.data, mime_type: a.mime };
  }
  return { type: 'document', mime_type: a.mime, filename: a.name };
}

// isOptimisticAttachmentBlock recognises the content blocks that carry a local
// (not yet durable) attachment: inline image data or a file chip.
function isOptimisticAttachmentBlock(block) {
  return (block.type === 'image' && block.data) || block.type === 'document';
}

// durableAttachmentContent rewrites `content`, swapping the optimistic
// attachment blocks for the durable descriptors the server stored. It returns
// null (leave the local view alone) unless the server returned exactly one
// descriptor per optimistic attachment: pairing a partial response by position
// could assign a descriptor to the wrong block, so we stay conservative and let
// a reload reconcile instead.
function durableAttachmentContent(content, attachments) {
  if (!Array.isArray(attachments) || attachments.length === 0) return null;
  const optimistic = content.filter(isOptimisticAttachmentBlock);
  if (attachments.length !== optimistic.length) return null;
  let index = 0;
  return content.map((block) => {
    if (!isOptimisticAttachmentBlock(block)) return block;
    const attachment = attachments[index++];
    return {
      type: attachment.kind === 'file' ? 'document' : 'image',
      attachment_id: attachment.id,
      attachment_size: attachment.size,
      mime_type: attachment.mime,
      filename: attachment.name,
    };
  });
}

// adoptMessageRail reconciles the local view with a response that says the
// message started a run (action "send"), whichever rail we optimistically put
// it on.
//   - We predicted a run: adopt the effective msg_id (the server re-mints one
//     that is malformed or already used), or drop our echo when the
//     authoritative broadcast already landed under that ID (it can beat this
//     response).
//   - We predicted a queued chip (the run we saw had already ended): the chip
//     is fiction — drop it and show the message instead.
function adoptMessageRail(id, { optimisticMsg, msgId, effMsgId, optimisticSteer, content }) {
  const cur = store.get().sessions[id];
  if (!cur) return;
  const messages = cur.messages || [];
  const already = messages.some((m) => m._msg_id === effMsgId);
  const patch = {};
  if (optimisticMsg) {
    if (effMsgId === msgId) {
      patch.messages = messages.map((m) => (m === optimisticMsg ? { ...m, _optimistic: false } : m));
    } else {
      patch.messages = already
        ? messages.filter((m) => m._msg_id !== msgId)
        : messages.map((m) => (m._msg_id === msgId ? { ...m, _msg_id: effMsgId, _optimistic: false } : m));
    }
  } else {
    const kept = (cur.pendingSteers || []).filter((s) => s !== optimisticSteer);
    patch.pendingSteers = kept.length > 0 ? kept : null;
    if (!already) patch.messages = [...messages, { role: 'user', _msg_id: effMsgId, content }];
  }
  updateSession(id, patch);
}

// adoptSteerRail reconciles the local view with a response that says the
// message was queued (action "steer"), whichever rail we optimistically put it
// on. When we predicted a run (our snapshot said idle, but the session was busy
// or had a queued item by the time the server decided), the optimistic message
// is fiction: drop it and show the confirmed chip instead — unless a Steered
// event already delivered the chip, which is the authoritative removal.
function adoptSteerRail(id, { optimisticMsg, effSteerId, images, text, sessionMentions = [], redirect = false, prevRunStartedAtMs, prevRunEpoch }) {
  const cur = store.get().sessions[id];
  if (!cur) return;
  const steers = cur.pendingSteers || [];
  const patch = {};
  if (optimisticMsg) {
    patch.messages = (cur.messages || []).filter((m) => m !== optimisticMsg);
    // No run started for this message, so undo the "fresh run" part of the
    // optimistic patch: restore the start time of the run that is actually in
    // flight. The session itself stays "running" — the server only queues when
    // a run is in flight or one is about to be pumped, and a later state_change
    // corrects it either way.
    //
    // Only if no WS event wrote the per-run fields while the POST was in
    // flight: a real run (this session's or another client's) may have started
    // meanwhile, and restoring the pre-send timestamp on top of it would
    // replace live state with stale state.
    if ((cur.runEpoch || 0) === prevRunEpoch) {
      patch.runStartedAtMs = prevRunStartedAtMs ?? cur.runStartedAtMs ?? null;
    }
    // The token tally is deliberately NOT restored: the server answering
    // "steer" means a run this client didn't know about is in flight, so the
    // pre-send figures belong to an older, finished run. Even the epoch guard
    // can't tell them apart when the POST resolves before the state_change
    // frame for that run arrives. Leaving the optimistic 0/0 is the honest
    // approximation ("run in progress, tally unknown yet") and the next
    // run_tokens event — frequent while a run is active — writes the truth.
  }
  const delivered = (cur.messages || []).some((m) => m._steer_id === effSteerId);
  const existing = steers.find((s) => s.id === effSteerId);
  if (!delivered) {
    const chip = { ...(existing || { id: effSteerId, text }), confirmed: true };
    if (!existing && images > 0) chip.images = images;
    // Own selection (live composer ids, never parsed from the text), so a recall
    // of a chip created here keeps it.
    if (!existing && sessionMentions.length > 0) chip.session_mentions = sessionMentions;
    if (!existing && redirect) chip.redirect = true;
    patch.pendingSteers = existing
      ? steers.map((s) => (s === existing ? chip : s))
      : [...steers, chip];
  } else if (existing) {
    const kept = steers.filter((s) => s !== existing);
    patch.pendingSteers = kept.length > 0 ? kept : null;
  }
  updateSession(id, patch);
}

// `sessionMentions` are the full ids of the sessions the user picked with @ and
// still has written in `text`: the server grants a read from this list, never
// from the text. Absent when there are none, so a plain message's body is the
// one it has always been.
//
// `redirect` is the explicit "change course now" gesture: while a run is busy
// the message then withdraws the tool calls not yet started instead of waiting
// behind them. The default is the opposite — a message only queues and is read
// when the current tool batch ends. It means nothing for an idle session (the
// message starts a run either way), and the body omits it then and whenever it
// is false, so a plain send's body is the one it has always been.
export async function sendMessage(id, text, attachments = [], { sessionMentions = [], redirect = false, coldReturnVisible = false } = {}) {
  const state = store.get();
  const sess = state.sessions[id];
  if (!sess) return;

  const isIdle = sess.state === 'idle' || sess.state === 'error';
  let optimisticMsg = null;
  let optimisticSteer = null;
  // Mint BOTH identities up front and send both: the local state we predict
  // from is a stale copy, and only the server knows (atomically) whether this
  // message starts a run or joins the queue. It picks the identity for the rail
  // it actually used and reports it back, so either outcome lands under an ID
  // this client already knows.
  const steerId = newSteerId();
  const msgId = newSteerId();
  // Remember the live per-run token tally so a rejected send can restore it
  // (the optimistic patch below resets it to start the new run at zero).
  const prevTokensUp = sess.runTokensUp;
  const prevTokensDown = sess.runTokensDown;
  const prevRunStartedAtMs = sess.runStartedAtMs;
  // Snapshot taken BEFORE the optimistic patch below (which is local, so it
  // doesn't bump the epoch): any change by the time the response lands means a
  // WS event owns the per-run fields now.
  const prevRunEpoch = sess.runEpoch || 0;
  if (isIdle) {
    // Attachment blocks first, text last — matches the order the server sends
    // to the agent (see Manager.Send).
    const content = attachments.map(attachmentToContent);
    if (text) content.push({ type: 'text', text });
    // The optimistic echo carries the identity the server will append the
    // message under: the authoritative user_message broadcast (which also
    // reaches other tabs and API clients) then dedups against this echo
    // instead of duplicating it.
    optimisticMsg = { role: 'user', _msg_id: msgId, _optimistic: true, content };
    updateSession(id, {
      messages: [...sess.messages, optimisticMsg],
      state: 'running',
      streamingText: null,
      thinkingText: null,
      runStartedAtMs: Date.now(),
      // A fresh run begins here. Reset the live token tally now, from the same
      // optimistic patch that sets runStartedAtMs — the WS state_change reset
      // won't fire because this patch already made the session "running".
      runTokensUp: 0,
      runTokensDown: 0,
    });
  } else {
    const current = store.get().sessions[id];
    const steers = current?.pendingSteers || [];
    // The optimistic chip carries its authoritative identity immediately —
    // there is no id == null window. The same ID is sent to the server
    // (steer_id) and echoed on the Steered event, so reconnect snapshots and
    // cross-device events reconcile by identity, not by text (closes the
    // double-send and cancel-vs-in-flight races).
    optimisticSteer = { id: steerId, text };
    if (sessionMentions.length > 0) optimisticSteer.session_mentions = sessionMentions;
    // The queue marker reads this to say "redirecting" from the first frame.
    if (redirect) optimisticSteer.redirect = true;
    const imageCount = attachments.filter((a) => a.isImage).length;
    if (imageCount > 0) optimisticSteer.images = imageCount;
    updateSession(id, { pendingSteers: [...steers, optimisticSteer] });
  }

  try {
    const res = await api('POST', `/api/sessions/${id}/send`, {
      text,
      ...(coldReturnVisible ? { cold_return_visible: true } : {}),
      attachments: attachments.map((a) => ({ name: a.name, mime: a.mime, data: a.data })),
      steer_id: steerId,
      msg_id: msgId,
      ...(sessionMentions.length > 0 ? { session_mentions: sessionMentions } : {}),
      ...(redirect ? { redirect: true } : {}),
    }, { timeoutMs: 0 });
    // The response is authoritative about WHICH rail took the message: our
    // local prediction can be wrong in both directions (a run started between
    // our snapshot and the request, or the run we thought was live had ended).
    const action = res?.action === 'steer' ? 'steer' : 'send';
    const effMsgId = res?.msg_id || msgId;
    const effSteerId = res?.steer_id || steerId;
    if (action === 'send' && optimisticMsg) {
      const cur = store.get().sessions[id];
      const content = durableAttachmentContent(optimisticMsg.content, res?.attachments);
      if (content && cur?.messages?.includes(optimisticMsg)) {
        updateSession(id, {
          messages: cur.messages.map((message) => (
            message === optimisticMsg ? { ...optimisticMsg, content } : message
          )),
        });
      }
    }
    if (action === 'send') {
      // Content for the case where we had no optimistic message (we predicted a
      // chip): rebuild the blocks the same way the idle path does, then swap in
      // the durable descriptors — the server stored the attachments, so the
      // adopted message must point at them instead of carrying local blocks
      // that render as unavailable on this device.
      const local = attachments.map(attachmentToContent);
      if (text) local.push({ type: 'text', text });
      const content = (!optimisticMsg && durableAttachmentContent(local, res?.attachments)) || local;
      adoptMessageRail(id, { optimisticMsg, msgId, effMsgId, optimisticSteer, content });
    } else {
      adoptSteerRail(id, {
        optimisticMsg,
        effSteerId,
        text,
        images: attachments.filter((a) => a.isImage).length,
        sessionMentions,
        redirect,
        prevRunStartedAtMs,
        prevRunEpoch,
      });
    }
    return action;
  } catch (e) {
    // Roll back the optimistic echo so a rejected send (e.g. 400 on a bad
    // attachment) doesn't leave a phantom message stuck in "running". Remove
    // exactly the message we appended (by reference), leaving any events that
    // arrived meanwhile untouched.
    if (optimisticMsg) {
      const cur = store.get().sessions[id];
      if (cur) {
        const patch = {
          messages: cur.messages.filter((m) => m !== optimisticMsg),
        };
        // A WS event that landed during the POST owns the live state. Only
        // undo the optimistic run fields when the epoch still matches our
        // pre-send snapshot; otherwise removing our phantom echo is enough.
        if ((cur.runEpoch || 0) === prevRunEpoch) {
          Object.assign(patch, {
            state: sess.state,
            streamingText: null,
            thinkingText: null,
            runTokensUp: prevTokensUp,
            runTokensDown: prevTokensDown,
          });
        }
        updateSession(id, patch);
      }
    }
    // Roll back the optimistic steer chip too: a rejected steer (e.g. 503 queue
    // full, or a network error) must not leave a phantom chip. Its client-minted
    // ID was never accepted by the server, so mergeSteers would keep resurrecting
    // it on reconnect until removed here.
    if (optimisticSteer) {
      const cur = store.get().sessions[id];
      if (cur?.pendingSteers) {
        const kept = cur.pendingSteers.filter((s) => s !== optimisticSteer);
        updateSession(id, { pendingSteers: kept.length > 0 ? kept : null });
      }
    }
    throw e;
  }
}

// joinVoiceText mirrors the server's join (pkg/serve/voice_send.go): the
// transcript between the composer text around the caret, with a space where
// the two would otherwise touch.
export function joinVoiceText(before, transcript, after) {
  const head = before && !/\s$/.test(before) ? `${before} ` : before;
  const tail = after && !/^\s/.test(after) ? ` ${after}` : after;
  return `${head}${transcript}${tail}`;
}

// Retries of a voice send whose request never got an answer. Every retry
// carries the same msg_id, so the server answers it with the first attempt's
// outcome instead of sending the message twice.
export const VOICE_SEND_RETRY_DELAYS_MS = [1000, 3000, 8000];

// A locked phone suspends the page; a retry made while hidden would fail the
// same way. Wait until it is visible (and online) again.
function pageAwake() {
  const doc = globalThis.document;
  const online = () => globalThis.navigator?.onLine !== false;
  if ((!doc || doc.visibilityState !== 'hidden') && online()) return Promise.resolve();
  return new Promise((resolve) => {
    const check = () => {
      if ((!doc || doc.visibilityState !== 'hidden') && online()) {
        doc?.removeEventListener?.('visibilitychange', check);
        globalThis.removeEventListener?.('online', check);
        resolve();
      }
    };
    doc?.addEventListener?.('visibilitychange', check);
    globalThis.addEventListener?.('online', check);
  });
}

// sendVoiceMessage is dictation's "send now": the recording and the rest of
// the composer go to the server in one request, and the server transcribes
// and sends it on the rail /send would use. `before` and `after` are the
// composer's serialized message around the slot where the transcript goes.
// There is no optimistic echo (the text is not known yet): the message shows
// up from the server's broadcast, and the response is adopted the same way as
// /send's in case it beats the socket. Resolves with { action, text }.
export async function sendVoiceMessage(id, {
  audio, filename, before = '', after = '', attachments = [], sessionMentions = [], coldReturnVisible = false,
}, { fetch: doFetch = (...args) => globalThis.fetch(...args), wait = (ms) => new Promise((r) => setTimeout(r, ms)), awake = pageAwake } = {}) {
  const steerId = newSteerId();
  const msgId = newSteerId();
  const form = () => {
    const data = new FormData();
    data.append('audio', audio, filename);
    if (coldReturnVisible) data.append('cold_return_visible', 'true');
    if (before) data.append('before', before);
    if (after) data.append('after', after);
    data.append('steer_id', steerId);
    data.append('msg_id', msgId);
    if (sessionMentions.length > 0) data.append('session_mentions', JSON.stringify(sessionMentions));
    if (attachments.length > 0) {
      data.append('attachments', JSON.stringify(attachments.map((a) => ({ name: a.name, mime: a.mime, data: a.data }))));
    }
    return data;
  };
  let response;
  for (let attempt = 0; ; attempt++) {
    try {
      response = await doFetch(`/api/sessions/${id}/voice-send`, {
        method: 'POST', headers: { 'X-Moa-Request': '1' }, body: form(),
      });
      break;
    } catch (e) {
      // No answer at all: the audio may or may not have arrived. Ask again
      // once the page is back; the msg_id makes the retry safe.
      if (attempt >= VOICE_SEND_RETRY_DELAYS_MS.length) {
        const error = new Error(`Connection lost before moa answered (${e?.message || e}).`);
        error.status = null;
        throw error;
      }
      await awake();
      await wait(VOICE_SEND_RETRY_DELAYS_MS[attempt]);
    }
  }
  const body = await response.text();
  if (!response.ok) {
    const error = new Error(body.trim() || `HTTP ${response.status}`);
    error.status = response.status;
    throw error;
  }
  const res = body ? JSON.parse(body) : {};
  const text = joinVoiceText(before, res.text || '', after);
  if (res.action === 'steer') {
    adoptSteerRail(id, {
      optimisticMsg: null,
      effSteerId: res.steer_id || steerId,
      text,
      images: attachments.filter((a) => a.isImage).length,
      sessionMentions,
    });
  } else {
    const local = attachments.map(attachmentToContent);
    local.push({ type: 'text', text });
    const content = durableAttachmentContent(local, res.attachments) || local;
    adoptMessageRail(id, { optimisticMsg: null, msgId, effMsgId: res.msg_id || msgId, optimisticSteer: null, content });
  }
  return { action: res.action === 'steer' ? 'steer' : 'send', text: res.text || '' };
}

export async function cancelRun(id, stopId) {
  return api('POST', `/api/sessions/${id}/cancel-and-recall`, stopId ? { stop_id: stopId } : undefined);
}

// stopRun aborts the run AND puts the queue back where the owner can edit it.
// Queue ownership belongs to the server: a steer can cross the delivery
// boundary just before the abort lands, so only the ids the server reports as
// discarded are restored, or the owner would resend an already-delivered
// message and see both "You steered" and "You" in the transcript.
//
// The restored text travels through `composerDrops`, the same handoff a share
// uses: the caller is the live bar, which has no path to the composer's
// textarea, and the composer may be re-mounted by the time the abort answers.
// Queued images cannot be pulled back (only their count was ever tracked
// client-side), so they are reported instead.
// After a partly saved Stop or recall there is nothing to retry: the run has
// stopped and the queue is back. The title fits one line; the detail says what
// happens and where to look.
const FENCE_ERROR_DETAIL = "Answers given before it are held until moa can save this. If it persists, check the server's disk.";

export async function stopRun(id) {
  const stopId = beginOperation('stop');
  let result;
  try {
    result = await cancelRun(id, stopId);
  } catch (err) {
    forgetAnsweredOperation(stopId, err);
    throw err;
  }
  endOperation(stopId);
  applyDiscardReply(id, result);
  // The run stopped and the discards are restored, but the server could not
  // save the answers given before Stop as stopped: say so, or it is silent.
  if (result?.fence_error) {
    addToast({
      sessionId: id,
      title: 'Stop not fully saved',
      detail: FENCE_ERROR_DETAIL,
      type: 'error',
    });
  }
  return result;
}

// applyDiscardReply restores what this client's Stop or recall discarded, in
// the server's order, and drops those chips. The server's own items win over
// the chips: a steer admitted from another tab may have no chip here yet.
function applyDiscardReply(id, result) {
  const discarded = result?.discarded_steer_ids || (result?.discarded_steers || []).map((s) => s.id);
  restoreDiscarded(id, discarded, result?.discarded_steers, store.get().sessions[id]?.pendingSteers);
  const current = store.get().sessions[id];
  if (discarded.length > 0 && current?.pendingSteers) {
    const gone = new Set(discarded);
    const kept = current.pendingSteers.filter((s) => !gone.has(s.id));
    updateSession(id, { pendingSteers: kept.length > 0 ? kept : null });
  }
}

// A 4xx is moa refusing the operation, so nothing was discarded. Anything else
// (network, timeout, a proxy's 5xx) may hide one the server applied: its
// broadcast still names it.
function forgetAnsweredOperation(opId, err) {
  if (err?.status >= 400 && err?.status < 500) endOperation(opId);
}

// cancelSteers drops every steer message still queued (not yet delivered) on
// the server and returns the precise server-owned set it removed.
export async function cancelSteers(id, recallId) {
  return api('POST', `/api/sessions/${id}/steers/cancel`, recallId ? { recall_id: recallId } : undefined, {
    headers: { 'X-Moa-Steers-Cancel-Response': 'discarded' },
  });
}

// Recall state is per session. A response can reach HTTP before its WebSocket
// broadcast, or the broadcast can be lost altogether, so the response
// reconciles the exact server-owned queue.
const queuedRecalls = new Map();

// recallQueuedSteers is THE queue recall: the whole queue leaves the server and
// comes back to the composer as text, in order, so it is edited where text is
// edited. It has two triggers — the thread marker at the end of the transcript
// and Alt+↑ in the composer — and one implementation, because the marker has no
// path to the textarea and the composer must not own a gesture the transcript
// also offers.
//
// The text travels through `composerDrops`, the same handoff stopRun and a
// share use: appendSharedText joins it after the current draft exactly as
// combineQueueText did, and `focus: true` puts the caret back in the box.
export function recallQueuedSteers(id) {
  if (!id) return false;
  // Incoming items (events, scheduled runs, other owners, reports) are not
  // the owner's to bring back: with only those queued there is nothing to do.
  const queued = ownQueue(store.get().sessions[id]?.pendingSteers);
  if (queued.length === 0) {
    queuedRecalls.delete(id);
    return false;
  }

  let recall = queuedRecalls.get(id);
  if (recall?.pending) return false;
  if (!recall) {
    recall = { pending: false };
    queuedRecalls.set(id, recall);
  }
  recall.pending = true;
  const recallId = beginOperation('recall');
  cancelSteers(id, recallId)
    .then((result) => {
      endOperation(recallId);
      applyDiscardReply(id, result);
      if (queuedRecalls.get(id) === recall) queuedRecalls.delete(id);
      // The queue came back, but the server could not save what becomes of the
      // answers already given: say so, or it is silent.
      if (result?.fence_error) {
        addToast({
          sessionId: id,
          title: 'Recall not fully saved',
      detail: FENCE_ERROR_DETAIL,
          type: 'error',
        });
      }
    })
    .catch((e) => {
      recall.pending = false;
      // The queue is still the server's unless its broadcast says otherwise;
      // restoring the local chips here could send the same text twice.
      forgetAnsweredOperation(recallId, e);
      console.error('cancelSteers failed:', e);
      addToast({ sessionId: id, title: "Couldn't recall — try again", type: 'error' });
    });
  return true;
}

// redirectQueuedSteers is THE "redirect now" for a message that is already
// queued: the whole queue is marked, never one message (the queue is not
// managed per message — decisions/la-cola-no-se-gestiona.md), so the run reads
// all of it before its next tool starts. A tool already running is never
// cancelled; only calls not yet started are withdrawn.
//
// The mark shows at once and the server's reply is the truth: it lists every
// message it marked (including ones that already were), so a chip we marked
// that is missing from it — a message that arrived after our POST, a refused
// request — goes back to plain. A chip the reply names that we never marked
// (another client's) is marked too. Ids that were delivered or recalled in the
// meantime are already gone from the queue, so there is nothing to undo.
const redirectsInFlight = new Set();

export function redirectQueuedSteers(id) {
  if (!id || redirectsInFlight.has(id)) return false;
  const queue = store.get().sessions[id]?.pendingSteers || [];
  const marked = new Set(queue.filter((s) => s && canRedirectSteer(s) && !s.redirect).map((s) => s.id));
  if (marked.size === 0) return false;

  redirectsInFlight.add(id);
  setSteersRedirect(id, marked, true);
  api('POST', `/api/sessions/${id}/steers/redirect`, {})
    .then((res) => {
      const confirmed = new Set(res?.redirected_steer_ids || []);
      setSteersRedirect(id, confirmed, true);
      setSteersRedirect(id, new Set([...marked].filter((sid) => !confirmed.has(sid))), false);
    })
    .catch((e) => {
      console.error('redirectQueuedSteers failed:', e);
      // Nothing was redirected as far as we know: only our optimistic mark was
      // wrong, the messages are still queued.
      setSteersRedirect(id, marked, false);
      addToast({ sessionId: id, title: "Couldn't redirect — try again", type: 'error' });
    })
    .finally(() => redirectsInFlight.delete(id));
  return true;
}

// setSteersRedirect flips the redirect mark on the queued chips with these ids.
// A no-op write is skipped so a reply that confirms what the screen already
// shows does not re-render the transcript.
function setSteersRedirect(id, ids, on) {
  const next = withRedirectMarks(store.get().sessions[id]?.pendingSteers, ids, on);
  if (next) updateSession(id, { pendingSteers: next });
}

// withRedirectMarks returns the queue with the redirect mark of these ids set
// or cleared, or null when nothing changes (so nothing re-renders).
function withRedirectMarks(queue, ids, on) {
  if (!queue || ids.size === 0) return null;
  let changed = false;
  const next = queue.map((s) => {
    if (!s || !ids.has(s.id) || !!s.redirect === on) return s;
    changed = true;
    if (on) return { ...s, redirect: true };
    const { redirect, ...rest } = s;
    return rest;
  });
  return changed ? next : null;
}

export async function cancelSubagent(id, jobId) {
  await api('POST', `/api/sessions/${id}/subagents/${jobId}/cancel`);
}

// promoteSubagent detaches a synchronous (blocking) subagent so it keeps
// running in the background after the turn that spawned it ends. The server
// echoes the flip over the WebSocket (subagent_start with async:true), which
// flips sa.async in the store and makes the promote button disappear.
export async function promoteSubagent(id, jobId) {
  await api('POST', `/api/sessions/${id}/subagents/${jobId}/promote`);
}

// steerSubagent sends a message to a live subagent's child agent. Returns the
// server response ({ queued: bool }). The queue line arrives as the child's
// steer_queued (wrapped in subagent_event), like any other sender's message.
// `redirect` is the composer's ⌘/Ctrl+Enter: the child withdraws the tool
// calls it has not started and reads the message first.
export async function steerSubagent(id, jobId, text, { redirect = false } = {}) {
  return api('POST', `/api/sessions/${id}/subagents/${jobId}/steer`, redirect ? { text, redirect: true } : { text });
}

// recallSubagentQueue is recallQueuedSteers for a subagent's child: its whole
// queue leaves the server and comes back, in order, to that subagent's steer
// box (subagentComposerKey), never the parent's. The reply and the broadcast
// carrying our recall_id may arrive in either order; restoreDiscarded restores
// each message once.
const subagentRecalls = new Set();

export function recallSubagentQueue(id, jobId) {
  if (!id || !jobId) return false;
  const key = subagentComposerKey(id, jobId);
  if (subagentRecalls.has(key) || !(subagentQueue(id, jobId) || []).some(Boolean)) return false;
  subagentRecalls.add(key);
  const recallId = beginOperation('recall');
  api('POST', `/api/sessions/${id}/subagents/${jobId}/steers/cancel`, { recall_id: recallId })
    .then((result) => {
      endOperation(recallId);
      const discarded = result?.discarded_steer_ids || [];
      restoreDiscarded(key, discarded, result?.discarded_steers, subagentQueue(id, jobId));
      if (discarded.length > 0) {
        const gone = new Set(discarded);
        const kept = (subagentQueue(id, jobId) || []).filter((s) => !gone.has(s.id));
        setSubagentQueue(id, jobId, kept.length > 0 ? kept : null);
      }
    })
    .catch((e) => {
      forgetAnsweredOperation(recallId, e);
      console.error('recallSubagentQueue failed:', e);
      addToast({ sessionId: id, title: "Couldn't recall — try again", type: 'error' });
    })
    .finally(() => subagentRecalls.delete(key));
  return true;
}

// redirectSubagentQueue is redirectQueuedSteers for a subagent's child: the
// mark shows at once and the server's list of marked ids is the truth.
const subagentRedirects = new Set();

export function redirectSubagentQueue(id, jobId) {
  if (!id || !jobId) return false;
  const key = subagentComposerKey(id, jobId);
  if (subagentRedirects.has(key)) return false;
  const marked = new Set((subagentQueue(id, jobId) || []).filter((s) => s && canRedirectSteer(s) && !s.redirect).map((s) => s.id));
  if (marked.size === 0) return false;

  subagentRedirects.add(key);
  setSubagentSteersRedirect(id, jobId, marked, true);
  api('POST', `/api/sessions/${id}/subagents/${jobId}/steers/redirect`, {})
    .then((res) => {
      const confirmed = new Set(res?.redirected_steer_ids || []);
      setSubagentSteersRedirect(id, jobId, confirmed, true);
      setSubagentSteersRedirect(id, jobId, new Set([...marked].filter((sid) => !confirmed.has(sid))), false);
    })
    .catch((e) => {
      console.error('redirectSubagentQueue failed:', e);
      setSubagentSteersRedirect(id, jobId, marked, false);
      addToast({ sessionId: id, title: "Couldn't redirect — try again", type: 'error' });
    })
    .finally(() => subagentRedirects.delete(key));
  return true;
}

function setSubagentSteersRedirect(id, jobId, ids, on) {
  const next = withRedirectMarks(subagentQueue(id, jobId), ids, on);
  if (next) setSubagentQueue(id, jobId, next);
}

// epochMs turns the REST projection's RFC3339 timestamp into the epoch millis
// the live WS path already uses. Go marshals a zero time.Time as
// "0001-01-01T00:00:00Z", which parses to a real (very negative) number, so
// anything before 1971 is treated as "not known" rather than as a date.
function epochMs(value) {
  if (!value) return 0;
  const ms = Date.parse(value);
  if (!Number.isFinite(ms) || ms <= 0) return 0;
  return ms;
}

// openPersistedSubagent loads a finished subagent's transcript from disk and
// opens it in the SubagentView. Used when clicking a subagent card in the chat
// after the live tray entry is gone.
// opts.returnView — optional view key to restore on Back (e.g. "grid" when the
// detail was opened from the pane grid). Cleared when Back runs.
export async function openPersistedSubagent(id, jobId, opts = {}) {
  const sess = store.get().sessions[id];
  if (!sess) return;
  const returnPatch = opts.returnView != null ? { detailReturnView: opts.returnView } : {};
  // A running transcript is already authoritative enough for live viewing.
  // Terminal cards always reload their persisted transcript so Conversation
  // opens the complete child history rather than a possibly lossy live cache.
  const existing = sess.subagents && sess.subagents[jobId];
  if (existing && (existing.status === 'running' || existing.status === 'cancelling')) {
    updateSession(id, { viewingSubagent: jobId, viewingBashJob: null, ...returnPatch });
    return;
  }
  const t = await api('GET', `/api/sessions/${id}/subagents/${jobId}`);
  if (!t) return;
  const transcript = t.order === 'newest_first'
    ? [...(t.messages || [])].reverse()
    : (t.messages || []);
  // The endpoint reports the child's own figures at top level; older payloads
  // nested the tokens under `usage`, so both shapes are read.
  const inputTokens = t.input_tokens != null ? t.input_tokens : (t.usage && t.usage.input) || 0;
  const outputTokens = t.output_tokens != null ? t.output_tokens : (t.usage && t.usage.output) || 0;
  const usage = (t.cost_usd || inputTokens || outputTokens)
    ? { inputTokens, outputTokens, costUSD: t.cost_usd || 0 }
    : null;
  const subs = { ...(store.get().sessions[id].subagents || {}) };
  subs[jobId] = {
    jobId,
    task: t.task || '',
    // Restored from the sidecar so a reopened terminal child keeps the same
    // identity label its live row had (see stream-model's subagentLabel).
    // Older servers omit it; the existing entry's title then still wins.
    title: t.title || (existing && existing.title) || '',
    model: t.model || '',
    thinking: t.thinking || 'off',
    status: t.status || 'completed',
    async: !!t.async,
    messages: normalizeConversationProjection(transcript, `/api/sessions/${id}/subagents/${jobId}`),
    streamingText: null,
    thinkingText: null,
    // The two anchors the report's duration is made of. The REST projection
    // sends them as timestamps (RFC3339), while the live path sends epoch
    // millis, so they are normalized here into the millis the view model
    // reads. An unparseable or zero time yields null, and the report then
    // states the outcome without a duration rather than inventing one.
    startedAtMs: epochMs(t.started_at) || (existing && existing.startedAtMs) || null,
    finishedAtMs: epochMs(t.finished_at) || (existing && existing.finishedAtMs) || null,
    usage,
    contextPercent: t.context_percent == null ? -1 : t.context_percent,
    providerExecution: t.source === 'active' ? newerProviderExecution(existing?.providerExecution, t.provider_execution) : null,
  };
  // Clearing viewingBashJob keeps the two detail views mutually exclusive:
  // only one thing is being looked at, whichever was opened last.
  updateSession(id, { subagents: subs, viewingSubagent: jobId, viewingBashJob: null, ...returnPatch });
}

export async function resolvePermission(sessionId, permId, approved, opts = {}) {
  await api('POST', `/api/sessions/${sessionId}/permission`, {
    id: permId,
    approved,
    feedback: opts.feedback || '',
    allow: opts.allow || '',
  });
  updateSession(sessionId, { pendingPerm: null });
}

export async function addPermissionRule(sessionId, permId, rule) {
  await api('POST', `/api/sessions/${sessionId}/permission`, {
    id: permId,
    action: 'add_rule',
    rule,
  });
}

// resolveSecretAction answers a secret request: `body` is the exact contract
// body ({action:"allow",values} or {action:"deny"}). The card leaves the store
// on success; on failure the request stays pending (a 400 keeps it too).
export async function resolveSecretAction(sessionId, reqId, body) {
  await api('POST', `/api/sessions/${sessionId}/secret-requests/${encodeURIComponent(reqId)}`, body);
  const pending = store.get().sessions[sessionId]?.pendingSecrets;
  if (pending) {
    const next = withoutSecret(pending, reqId);
    updateSession(sessionId, { pendingSecrets: next, secretIds: secretIdsOf(next) });
  }
}

// withoutQuestion clears an answered question from the roster's marks at once,
// instead of leaving "Needs your answer" until the next poll.
function withoutQuestion(sessionId, askId) {
  const ids = store.get().sessions[sessionId]?.questionIds;
  if (!ids?.includes(askId)) return {};
  return { questionIds: ids.filter((id) => id !== askId) };
}

export async function resolveAskUser(sessionId, askId, answers) {
  await api('POST', `/api/sessions/${sessionId}/ask`, { id: askId, answers });
  updateSession(sessionId, { ...closedQuestion(sessionId, askId), ...withoutQuestion(sessionId, askId) });
}

// closedQuestion clears the marks a closed question left on its session, and
// only its own: an owner may have several open.
function closedQuestion(sessionId, askId) {
  const sess = store.get().sessions[sessionId];
  return {
    ...(sess?.pendingAsk?.id === askId ? { pendingAsk: null } : {}),
    ...(sess?.ownerQuestion?.id === askId ? { ownerQuestion: null } : {}),
  };
}

// dismissAskUser discards an open asynchronous question without answering it.
// 409 means it was already closed (answered elsewhere): the card goes either
// way, because there is nothing left to answer. strict reports it instead, for
// a caller that shows how it was closed.
export async function dismissAskUser(sessionId, askId, { strict = false } = {}) {
  try {
    await api('POST', `/api/sessions/${sessionId}/questions/${encodeURIComponent(askId)}/dismiss`, {});
  } catch (e) {
    if (strict || e?.status !== 409) throw e;
  }
  updateSession(sessionId, { ...closedQuestion(sessionId, askId), ...withoutQuestion(sessionId, askId) });
}

// closeCount counts the closes of each session, so a resume that was in flight
// when the user closed it can tell its answer is stale.
const closeCount = new Map();

// resumeSession loads a saved session and shows it.
export async function resumeSession(id) {
  const closes = closeCount.get(id) || 0;
  let sess;
  try {
    sess = await api('POST', `/api/sessions/${id}/resume`, undefined, { timeoutMs: 0 });
  } catch (e) {
    addToast({
      title: 'Could not reopen session',
      detail: String(e.message || e),
      type: 'error',
    });
    throw e;
  }
  await loadSessions();
  // Closed while this was in flight: the later act of the user wins.
  if ((closeCount.get(id) || 0) !== closes) return sess;
  const state = store.get();
  if (state.isMobile) {
    setActiveSession(sess.id);
  } else {
    assignToTile(state.focusedTile, sess.id);
  }
  return sess;
}

export async function configureSession(id, { model, thinking, permissionMode, compactAt }) {
  const body = {};
  if (model) body.model = model;
  if (thinking) body.thinking = thinking;
  if (permissionMode) body.permission_mode = permissionMode;
  // 0 means "compact at the model window", so this one is sent whenever it is
  // present at all — a falsy check would make "back to auto" unsendable.
  if (compactAt != null) body.compact_at = compactAt;
  const res = await api('PATCH', `/api/sessions/${id}/config`, body);
  if (res) {
    const patch = {};
    if (res.model) patch.model = res.model;
    if (res.provider) patch.provider = res.provider;
    if (res.thinking) patch.thinking = res.thinking;
    if (res.permission_mode) patch.permissionMode = res.permission_mode;
    if (res.compact_at != null) patch.compactAt = res.compact_at;
    updateSession(id, patch);
  }
  return res;
}

// setSessionFast turns premium speed on or off for one session. It has its own
// endpoint rather than riding on configureSession because that one refuses
// while the agent is running — a restriction fast mode doesn't share, since it
// is only read when the next request is built.
export async function setSessionFast(id, fast) {
  const res = await api('PATCH', `/api/sessions/${id}/fast`, { fast });
  if (res) {
    updateSession(id, {
      fast: res.fast,
      fastSupported: res.supported,
      fastNote: res.note || '',
    });
  }
  return res;
}

// setSessionDaybreak turns Daybreak on or off for one session. Like fast mode
// it is allowed while the agent runs: the next request reads it.
export async function setSessionDaybreak(id, daybreak) {
  const res = await api('PATCH', `/api/sessions/${id}/daybreak`, { daybreak });
  if (res) {
    updateSession(id, { daybreak: res.daybreak, daybreakSupported: res.supported });
  }
  return res;
}

// daybreakSelectorProps wires a session's Daybreak into the model selector.
export function daybreakSelectorProps(session) {
  return {
    daybreak: !!session.daybreak,
    onDaybreakChange: (value) => {
      setSessionDaybreak(session.id, value).catch((error) => addToast({
        title: 'Could not change Daybreak',
        detail: String(error.message || error),
        type: 'error',
      }));
    },
  };
}

export async function trustMcp(id) {
  await api('POST', `/api/sessions/${id}/trust-mcp`, undefined, { timeoutMs: 0 });
  updateSession(id, { untrustedMcp: false });
}

// setOwnerDetached detaches a session from its project owner or reattaches
// it. The answer is the session's info, so the owner fields are applied at
// once rather than on the next roster poll.
export async function setOwnerDetached(id, detached) {
  const res = await api('POST', `/api/sessions/${id}/owner`, { detached });
  if (res) {
    // A roster GET started before this change still has the old owner fields.
    // Fence it before publishing this authoritative response.
    lastAppliedRosterRequest = ++nextRosterRequest;
    idRosterClock.set(id, ++rosterClock);
    if (lastInfos.has(id)) lastInfos.set(id, { ...lastInfos.get(id), ...res });
    updateSession(id, {
      ownerId: res.owner_id || '',
      ownerName: res.owner_name || '',
      detachedOwnerId: res.detached_owner_id || '',
      detachedOwnerName: res.detached_owner_name || '',
    });
  }
  return res;
}

// renameSession sets the conversation's title through the same /rename command
// the composer already uses, so both doors go through one server path. The
// command runs instantly even mid-run (PolicyInstant: it only touches side
// state), and the title is reflected locally because the roster poll lags up
// to ~15s on mobile.
export async function renameSession(id, title) {
  const next = String(title || '').trim();
  if (!next) throw new Error('a session needs a name');
  const res = await execCommand(id, `/rename ${next}`);
  if (!res || !res.ok) throw new Error(res?.message || 'rename failed');
  const applied = String(res.message || '').replace(/^renamed to:\s*/, '') || next;
  updateSession(id, { title: applied });
  return applied;
}

export async function execCommand(id, command, steerId = '') {
  const res = await api('POST', `/api/sessions/${id}/command`, { command, id: steerId || undefined }, { timeoutMs: 0 });
  if (res && res.newSessionId) {
    await loadSessions();
    const state = store.get();
    if (state.isMobile) {
      setActiveSession(res.newSessionId);
    } else {
      assignToTile(state.focusedTile, res.newSessionId);
    }
  }
  return res;
}

// fetchBranchPoints returns the conversation's branch targets (user/assistant
// turns) for the rewind picker.
export async function fetchBranchPoints(id) {
  return api('GET', `/api/sessions/${id}/branches`);
}

// branchTo rewinds the conversation to entryId, starting a new branch from that
// point. The server publishes a CommandExecuted event that reloads the message
// list over the WebSocket, so callers don't need to apply the result manually.
export async function branchTo(id, entryId, { before = false } = {}) {
  const res = await api('POST', `/api/sessions/${id}/branch`, before ? { entry_id: entryId, before: true } : { entry_id: entryId });
  // Rewinding from a message read in the past leaves that past: the new branch
  // is live (the WS 'branch' command closes it too; this does not wait for it).
  closeHistoryWindow(id);
  return res;
}

// rewindBeforeMessage — Rewind on one of YOUR messages: the conversation goes
// back to just before it (the previous answer stays) and the message returns to
// the composer, text and attachments, to be edited and sent again. Nothing is
// deleted; the old branch stays in the timeline. Throws when the server refuses
// (busy, not a user message), leaving the composer untouched.
export async function rewindBeforeMessage(id, entryId) {
  const res = await branchTo(id, entryId, { before: true });
  const message = res?.message;
  if (!message) return;
  const { files, missing: lost } = await rewoundFiles(id, message.attachments);
  // `unavailable` are files the server knows it kept only on disk.
  const missing = [...lost, ...(Array.isArray(message.unavailable) ? message.unavailable : [])];
  // The comment comes back, never the raw block; its mentions come back
  // highlighted. Sessions only on the server's say-so (session_mentions).
  const { comment: withQuotes, mentions } = rehydrateMentions(message.text, message.session_mentions);
  const { comment, quotes } = rehydrateQuotes(withQuotes);
  placeRewoundMessage(id, { text: comment, files, mentions, quotes });
  if (missing.length > 0) {
    addToast({
      sessionId: id,
      title: 'Some attachments could not come back',
      detail: `${missing.join(', ')} ${missing.length > 1 ? 'are' : 'is'} no longer available — attach again if needed.`,
      type: 'info',
    });
  }
}

// rewindToMessage — branch to one message straight from the transcript, the
// action behind a waypoint's rewind mark. Same call the RewindTimeline makes;
// it exists here so both screens share one failure story instead of writing
// their own. The message list refreshes itself off the WS 'branch' command, so
// there is nothing to do on success.
//
// With `edit` (your own messages) it is rewindBeforeMessage: back to just before
// the message, which returns to the composer. Without it (the owner's or the
// parent agent's messages, which are not yours to edit) the branch keeps the
// message, as before.
export function rewindToMessage(id, msgId, { edit = false } = {}) {
  const run = edit ? rewindBeforeMessage(id, msgId) : branchTo(id, msgId);
  return run.catch((e) =>
    addToast({
      title: 'Could not rewind',
      detail: String(e.message || e),
      type: 'error',
    })
  );
}

export async function execShell(id, command, silent) {
  // The server permits user shell commands to run for up to five minutes.
  const result = await api('POST', `/api/sessions/${id}/shell`, { command, silent }, { timeoutMs: 0 });
  const output = (result.output || '').replace(/\n$/, '');
  const isError = result.exit_code !== 0 || result.timed_out;

  const state = store.get();
  const sess = state.sessions[id];
  if (sess) {
    const toolMsg = {
      _type: 'tool_start',
      tool_call_id: 'shell_' + Date.now(),
      tool_name: 'bash',
      args: { command },
      status: isError ? 'error' : 'done',
      result: result.timed_out ? `${output}\n(timed out)` : output,
    };
    updateSession(id, { messages: [...sess.messages, toolMsg] });
  }

  if (result.delivery_error) {
    addToast({ title: 'Shell output not delivered', detail: result.delivery_error, type: 'error' });
  }

  return result;
}
