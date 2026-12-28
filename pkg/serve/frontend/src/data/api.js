// api.js — fetch helpers + centralized WS manager

import { receiveReactions, receiveReactionTurn, cancelReactions } from './ws/reactions.js';
import { applyServerReadCursor } from './read-cursor.js';
import {
  handleWsInit, handleWsTextDelta, handleWsThinkingDelta,
  handleWsMessageStart,
  handleWsMessageEnd, handleWsToolStart, handleWsToolUpdate, handleWsToolEnd,
  handleWsToolCallStart, handleWsToolCallDelta,
  handleWsStateChange, handleWsPermissionRequest,
  handleWsPermissionResolved, handleWsAskResolved,
  handleWsSecretRequest, handleWsSecretResolved,
  handleWsConfigChange,
	 handleWsProviderExecution,
  handleWsSubagentCount, handleWsSubagentComplete, handleWsRunEnd,
  handleWsSubagentStart, handleWsSubagentEvent, handleWsSubagentEnd, handleWsSubagentUsage, handleWsSubagentTitle,
  handleWsBashJobStart, handleWsBashJobOutput, handleWsBashJobEnd, handleWsBashComplete,
  handleWsCommand,
  handleWsGoalChange, handleWsGoalIteration, handleWsGoalVerify, handleWsGoalEnd,
  handleWsAskUser, handleWsContextUpdate, handleWsSteer, handleWsSteerQueued, handleWsSteersRedirected, handleWsSteersCanceled,
  handleWsUserMessage,
  handleWsMcpChange,
  handleWsCommandQueued, handleWsCommandDequeued,
  handleWsSessionCost, handleWsCacheUsage, handleWsKeepAlive,
  handleWsRunTokens,
  handleWsAutoVerifyStart, handleWsAutoVerifyEnd, handleWsRateLimit,
  handleWsCompactionStart, handleWsCompactionEnd, handleWsBackgroundCompactionState, handleWsContextTrim,
  attentionNamespaceFromInit, attentionNamespaceTransition, adoptAttentionNamespace,
} from './ws-handlers.js';
import { batchUpdates, store, updateSession } from './store.js';
import { watchPresence } from './presence.js';
import {
  beginHistoryHydration, canAppendHistoryDelta, confirmHistoryHydrationInit,
  finishHistoryHydration, lastDurableHistoryAnchor,
} from './history-hydration.js';
import { recoverNativeAuthorization } from './native-auth.js';
import { setDownSince } from './connection.js';
import { TOO_LONG, UNREACHABLE, fromGateway, unanswered } from './request-error.js';

export const REQUEST_HEADERS = Object.freeze({ 'Content-Type': 'application/json', 'X-Moa-Request': '1' });
export const DEFAULT_API_TIMEOUT_MS = 15000;
// An MCP restart tears the old process tree down and then dials the new one,
// which the backend allows up to serverStartTimeout (15s) for the dial alone,
// on top of graceful teardown. The default 15s client deadline would abort a
// slow-but-valid restart and mislabel it as failed, so restart uses a longer,
// coherent timeout.
export const MCP_RESTART_TIMEOUT_MS = 30000;
// MCP OAuth start/finish talk to the remote authorization server (up to 45s on
// the backend) and finish then waits up to 20s more for the reconnect.
export const MCP_OAUTH_TIMEOUT_MS = 75000;
// A live socket normally sends init immediately, but on a weak mobile link a
// large one takes far longer than any fixed deadline that still catches a dead
// socket quickly: a 12 s deadline from socket creation cut every attempt short
// and restarted the download from zero, forever. The server therefore sends a
// large init as parts (init_chunks=1), and this deadline restarts on every sign
// of progress (open, announcement, part). It only expires when nothing at all
// arrives for this long — a proxy or half-open transport that swallowed the
// init — and then keeps the cached transcript legible but marked stale. Only an
// authoritative init may acknowledge its attention.
export const INIT_IDLE_TIMEOUT_MS = 20000;
export const FAST_LINK_OPEN_MS = 250;
// A request that has waited this long is a reason to ask whether the sockets
// still carry traffic; it keeps waiting for its own deadline.
const SLOW_REQUEST_MS = 5000;
const UNOPENED_MS = 2000;
// `heavy` requests carry files: they fill a weak uplink for as long as they
// last, so a slow answer meanwhile means nothing.
let uploads = 0;

export async function api(method, path, body, { timeoutMs = DEFAULT_API_TIMEOUT_MS, cache, headers, onResponseHeaders, signal, heavy = false } = {}) {
	const controller = timeoutMs > 0 ? new AbortController() : null;
	const reqHeaders = headers ? { ...REQUEST_HEADERS, ...headers } : REQUEST_HEADERS;
	const opts = { method, headers: reqHeaders };
  if (body) opts.body = JSON.stringify(body);
  if (cache) opts.cache = cache;
  if (controller || signal) opts.signal = controller?.signal || signal;

  let timedOut = false;
  let timer = null;
  if (controller) {
    timer = setTimeout(() => {
      timedOut = true;
      controller.abort();
    }, timeoutMs);
  }

  if (heavy) uploads++;
  const slow = setTimeout(() => { if (!uploads) doubtSockets(); }, SLOW_REQUEST_MS);
  // No answer, or one cut short: nothing is known about what was asked for.
  const answer = async (promise) => {
    try {
      return await promise;
    } catch (e) {
      if (!timedOut) doubtSockets();
      throw unanswered(UNREACHABLE, { name: e?.name });
    }
  };

  try {
    const r = await answer(fetch(path, opts));
    if (timedOut) throw new Error('request aborted');
    if (!r.ok) {
      if (r.status === 401) void recoverNativeAuthorization();
      // Carry the HTTP status on the error: a caller can then tell a REJECTION
      // the server actually answered (409 busy, 503 queue full) from a request
      // that never got an answer (aborted fetch, network failure), which proves
      // nothing about the operation's outcome.
      const body = await answer(r.text());
      if (fromGateway(r.status, body)) {
        doubtSockets();
        throw unanswered(UNREACHABLE, { status: r.status });
      }
      const error = new Error(`${r.status}: ${body}`);
      error.status = r.status;
      attachStructuredError(error, body);
      throw error;
    }
    if (r.status === 204) {
      onResponseHeaders?.(r.headers);
      return null;
    }
    const text = await answer(r.text());
    const parsed = text ? JSON.parse(text) : null;
    onResponseHeaders?.(r.headers);
    return parsed;
  } catch (e) {
    if (timedOut) {
      doubtSockets();
      throw unanswered(TOO_LONG, { name: 'TimeoutError' });
    }
    throw e;
  } finally {
    if (timer !== null) clearTimeout(timer);
    clearTimeout(slow);
    if (heavy) uploads--;
  }
}

// attachStructuredError — additive: a JSON error body of the shape
// {"error": "<copy>", "error_detail": {provider, class, action}} also lands on
// the error as `userMessage` and `detail`. The message keeps its old
// "<status>: <body>" form, so plain-text callers read exactly what they did.
export function attachStructuredError(error, body) {
  if (typeof body !== 'string' || body.trimStart()[0] !== '{') return error;
  let parsed;
  try { parsed = JSON.parse(body); } catch { return error; }
  if (!parsed || typeof parsed !== 'object') return error;
  if (typeof parsed.error === 'string' && parsed.error) error.userMessage = parsed.error;
  if (typeof parsed.code === 'string' && parsed.code) error.code = parsed.code;
  if (typeof parsed.provider === 'string') error.provider = parsed.provider;
  const detail = parsed.error_detail;
  if (detail && typeof detail === 'object' && typeof detail.class === 'string') {
    error.detail = {
      provider: typeof detail.provider === 'string' ? detail.provider : '',
      class: detail.class,
      action: typeof detail.action === 'string' ? detail.action : '',
    };
  }
  return error;
}

export function getVersion() {
  return api('GET', '/api/version', null, { cache: 'no-store' });
}

// --- Centralized WS Manager ---

const connections = new Map();    // sessionId → socket entry (see openWs)
const pendingTimers = new Map();  // sessionId → timeoutId (for reconnects awaiting retry)
const hydrationTimers = new Map(); // sessionId → timeoutId (waiting for WS init)
const wantedIds = new Set();      // sessions that should have a connection
const forceFullInit = new Set();  // session IDs whose cached delta base was absent
const lost = new Map();           // sessionId → since when it has no live socket
watchPresence({
  connections: () => Array.from(connections, ([id, entry]) => [id, entry.ws]),
  getState: store.get,
  subscribe: store.subscribe,
});
const attentionAcknowledgements = new Map(); // occurrence → confirmed POST
// Delay before the next automatic retry. It survives replacements that open a
// socket at once (foreground, network return, Retry), so a link that keeps
// failing still backs off; only an accepted init resets it.
const retryBackoff = new Map(); // sessionId → ms
const INITIAL_BACKOFF = 1000;
const MAX_BACKOFF = 16000;
// Work that should not compete with a pending init for a weak link's
// bandwidth (roster, inbox, catalog…): run once no visible socket is waiting
// for its init. Any failed or timed-out attempt releases it at once, even with
// other sockets still pending, so staggered failing retries cannot hold it
// back indefinitely.
const afterInits = new Map(); // key → callback
const afterFastOpens = new Map(); // key → callback

function cursorAcknowledgementKey(sessionId, seq, namespace) {
  return `cursor:${sessionId}:${seq}:${namespace}`;
}

export function syncConnections(visibleIds) {
  wantedIds.clear();
  for (const id of visibleIds) wantedIds.add(id);
  for (const id of lost.keys()) if (!wantedIds.has(id)) lost.delete(id);
  tellLost();

  // Close connections and cancel pending reconnects for sessions no longer visible
  for (const [id, entry] of connections) {
    if (!wantedIds.has(id)) settleAndClose(id, entry);
  }
  for (const id of pendingTimers.keys()) {
    if (!wantedIds.has(id)) {
      cancelReconnect(id);
    }
  }
  // A conversation opened again later starts with a quick first retry.
  for (const id of retryBackoff.keys()) {
    if (!wantedIds.has(id)) retryBackoff.delete(id);
  }
  // Open connections for newly visible sessions (that aren't already connecting/pending)
  for (const id of visibleIds) {
    if (!connections.has(id) && !pendingTimers.has(id)) {
      openWs(id);
    }
  }
  flushAfterInits();
}

function initsPending() {
  for (const entry of connections.values()) {
    if (!entry.initDone) return true;
  }
  return false;
}

function allPendingOpenedFast() {
  let sawPending = false;
  for (const entry of connections.values()) {
    if (entry.initDone) continue;
    sawPending = true;
    if (entry.ws.readyState !== 1 || !(entry.openLatencyMs <= FAST_LINK_OPEN_MS)) return false;
  }
  return sawPending;
}

function flushAfterFastOpens() {
  if (afterFastOpens.size === 0 || !allPendingOpenedFast()) return;
  const entries = [...afterFastOpens.entries()];
  afterFastOpens.clear();
  for (const [key, fn] of entries) {
    afterInits.delete(key);
    fn();
  }
}

// afterFastLinkOrInit runs small (~1 KB delta) foreground refreshes in parallel
// with init once every pending socket opens quickly (<= FAST_LINK_OPEN_MS,
// proving the link is not a high-latency weak mobile pipe). On a slow link
// (> FAST_LINK_OPEN_MS, e.g. 750 ms RTT / 2.5 KB/s) it falls back to
// afterPendingInits so 100% of the link goes to the open conversation's init.
export function afterFastLinkOrInit(key, fn) {
  if (!initsPending() || allPendingOpenedFast()) {
    afterFastOpens.delete(key);
    afterInits.delete(key);
    fn();
    return;
  }
  afterFastOpens.set(key, fn);
  afterInits.set(key, () => {
    afterFastOpens.delete(key);
    fn();
  });
}

// afterPendingInits runs fn now, or once every visible socket has its init
// (or one of them has given up on it). Registering the same key again replaces
// the previous callback, so a repeated poll tick runs once. Callers re-check
// their own preconditions (visibility, polling) when fn finally runs.
export function afterPendingInits(key, fn) {
  afterFastOpens.delete(key);
  if (!initsPending()) {
    afterInits.delete(key);
    fn();
    return;
  }
  afterInits.set(key, fn);
}

function flushAfterInits({ failed = false } = {}) {
  if (afterInits.size === 0 || (!failed && initsPending())) return;
  const callbacks = [...afterInits.values()];
  afterInits.clear();
  afterFastOpens.clear();
  for (const fn of callbacks) fn();
}

// reconnectAll tears down every live socket and reopens the wanted ones
// immediately, keeping the retry backoff earned by earlier failures. Call it
// when the app returns to the foreground or regains network: a socket may be
// silently half-open (no close event ever fired), so the normal
// onclose→backoff path would never trigger and the session would sit frozen
// until a manual reload.
export function reconnectAll() {
  const ids = [...wantedIds];
  // Remove ownership before close so an asynchronous onclose cannot schedule
  // a competing retry. Explicitly settle first: a superseded socket's close
  // handler deliberately bails out, but its hydration/timer must not leak
  // into the replacement socket's fresh grace window.
  // Network return is not proof of recovery. A confirmed failure stays
  // visible through both queued and in-flight retries until an accepted init.
  batchUpdates(() => {
    const stale = id => !!store.get().sessions[id]?.historyStale;
    for (const [id, entry] of connections) settleAndClose(id, entry, { stale: stale(id) });
    for (const id of pendingTimers.keys()) cancelReconnect(id, { stale: stale(id) });
    for (const id of ids) openWs(id, stale(id) ? 'automatic' : 'reconnect');
  });
}

// How long a probed socket has to show it still carries traffic. A live one
// answers within a round trip, or sooner with whatever was queued for it.
export const PROBE_TIMEOUT_MS = 3000;
const PROBE_FRAME = JSON.stringify({ type: 'probe' });

// probeConnections checks, without reopening anything, that every wanted
// session socket still carries traffic: page code never sees protocol pings,
// and after a network switch iOS can keep a dead socket OPEN indefinitely.
// Resolves true only if each one is open, past its init, and its probe_ack arrives
// within the deadline. Anything else — nothing wanted, a socket closed,
// connecting or waiting for a retry, a server too old to answer — resolves
// false, and the caller reconnects as before.
export function probeConnections(timeoutMs = PROBE_TIMEOUT_MS) {
  if (wantedIds.size === 0 || pendingTimers.size > 0) return Promise.resolve(false);
  const entries = [];
  for (const id of wantedIds) {
    const entry = connections.get(id);
    if (!entry || !entry.initDone || entry.ws.readyState !== 1) return Promise.resolve(false);
    entries.push(entry);
  }
  return Promise.all(entries.map((entry) => probe(entry, timeoutMs))).then((answers) => answers.every(Boolean));
}

// probe asks one socket. A second question before the answer shares it.
function probe(entry, timeoutMs = PROBE_TIMEOUT_MS) {
  return new Promise((resolve) => {
    const earlier = entry.onTraffic;
    const settle = (alive) => {
      clearTimeout(timer);
      if (entry.onTraffic === settle) entry.onTraffic = null;
      resolve(alive);
      earlier?.(alive);
    };
    const timer = setTimeout(() => settle(false), timeoutMs);
    entry.onTraffic = settle;
    try { entry.ws.send(PROBE_FRAME); } catch (_) { settle(false); }
  });
}

// A visible conversation is without a live socket from the moment one closes,
// does not open or stops carrying traffic, until a frame arrives on another:
// opening is not enough, it can close again with nothing said.
function markLost(id, at = Date.now()) {
  if (!wantedIds.has(id) || lost.has(id) || asleep.has(id)) return;
  lost.set(id, at);
  tellLost();
}
function markHeard(id) {
  if (lost.delete(id)) tellLost();
}
// setAsleep — the conversations the server answers it has saved, not running:
// it refuses their sockets, and that says nothing about the connection.
let asleep = new Set();
export function setAsleep(ids) {
  asleep = new Set(ids);
  for (const id of asleep) lost.delete(id);
  tellLost();
}
const tellLost = () => setDownSince(lost.size ? Math.min(...lost.values()) : null);
// A socket refused before its init may be a server that restarted and no longer
// has the conversation loaded, which only the roster can tell.
let onRefused = null;
export function onSocketRefused(fn) { onRefused = fn; }

// doubtSockets — something else got no answer. The sockets may be half-open,
// which no event tells: ask the open ones, and replace those that do not answer.
let asking = false;
export async function doubtSockets() {
  const asked = [...connections].filter(([, entry]) => entry.initDone && entry.ws.readyState === 1);
  if (asking || globalThis.document?.visibilityState === 'hidden' || !asked.length) return;
  asking = true;
  const at = Date.now();
  const alive = await Promise.all(asked.map(([, entry]) => probe(entry)));
  asking = false;
  asked.forEach(([id, entry], i) => {
    // Closed or replaced meanwhile: that says it all.
    if (alive[i] || connections.get(id) !== entry) return;
    markLost(id, at);
    retryHistoryHydration(id);
  });
}

// retryConnection — the user asked not to wait for the next automatic try.
export const retryConnection = () => reconnectAll();

export function acknowledgeVisibleAttentionThrough(sessionId, throughSeq, namespace = '') {
  const session = store.get().sessions[sessionId];
  const hidden = typeof document !== 'undefined' && document.hidden;
  if (!session || hidden || !namespace) return Promise.resolve(false);
  if (session.attentionNamespace && session.attentionNamespace !== namespace) return Promise.resolve(false);
  if ((session.ackedThroughSeq || 0) >= throughSeq) {
    commitCursorAcknowledgement(sessionId, throughSeq, namespace);
    return Promise.resolve(true);
  }
  const key = cursorAcknowledgementKey(sessionId, throughSeq, namespace);
  const inFlight = attentionAcknowledgements.get(key);
  if (inFlight) return inFlight;
  const acknowledgement = api(
    'POST',
    `/api/sessions/${sessionId}/read?through_seq=${throughSeq}&attention_namespace=${encodeURIComponent(namespace)}`,
  )
    .then(() => {
      commitCursorAcknowledgement(sessionId, throughSeq, namespace);
      return true;
    })
    .finally(() => attentionAcknowledgements.delete(key));
  attentionAcknowledgements.set(key, acknowledgement);
  return acknowledgement;
}

function commitCursorAcknowledgement(sessionId, throughSeq, namespace) {
  const session = store.get().sessions[sessionId];
  if (!session || session.attentionNamespace !== namespace) return;
  const ackedThroughSeq = Math.max(session.ackedThroughSeq || 0, throughSeq);
  const unseen = (session.unseenSeq || 0) > ackedThroughSeq ? session.unseen : false;
  if (session.ackedThroughSeq === ackedThroughSeq && session.unseen === unseen) return;
  updateSession(sessionId, {
    ackedThroughSeq,
    unseen,
  });
}

function clearHistoryHydrationTimer(sessionId) {
  const timer = hydrationTimers.get(sessionId);
  if (timer !== undefined) clearTimeout(timer);
  hydrationTimers.delete(sessionId);
}

// A dropped live socket is not a failed refresh. Keep one grace window
// across the first backoff and its retry, without retaining read authority.
function failHistoryHydration(sessionId, persistent) {
  clearHistoryHydrationTimer(sessionId);
  if (store.get().sessions[sessionId]?.historyStale ||
      (!globalThis.document?.hidden && (persistent || globalThis.navigator?.onLine === false))) {
    finishHistoryHydration(sessionId, { stale: true });
    return;
  }
  const messages = store.get().sessions[sessionId]?.messages;
  beginHistoryHydration(sessionId, {
    reconnecting: true, deltaResume: !!lastDurableHistoryAnchor(messages),
  });
}

// A pending retry now owns the hydration boundary even without a socket.
function cancelReconnect(sessionId, { stale = false } = {}) {
  const timer = pendingTimers.get(sessionId);
  if (timer === undefined) return;
  clearTimeout(timer);
  pendingTimers.delete(sessionId);
  finishHistoryHydration(sessionId, { stale });
}

// A full init that did not arrive is still what this transcript needs. Asking
// for a delta again would only have it rejected again, and each rejection
// clears the backoff the failures are earning.
function keepFullInit(sessionId, entry) {
  if (entry.fullInit && !entry.initDone) forceFullInit.add(sessionId);
}

function scheduleReconnect(sessionId) {
  if (!wantedIds.has(sessionId) || pendingTimers.has(sessionId)) return;
  const delay = retryBackoff.get(sessionId) ?? INITIAL_BACKOFF;
  retryBackoff.set(sessionId, Math.min(delay * 2, MAX_BACKOFF));
  const timer = setTimeout(() => {
    pendingTimers.delete(sessionId);
    if (wantedIds.has(sessionId) && !connections.has(sessionId)) {
      openWs(sessionId, 'automatic');
    }
  }, delay);
  pendingTimers.set(sessionId, timer);
}

// Retry an explicitly stale transcript immediately instead of waiting for the
// normal reconnect backoff. Closing the old socket makes any late event from it
// harmless: its handlers no longer own the entry in connections.
export function retryHistoryHydration(sessionId, { fullInit = false } = {}) {
  if (!wantedIds.has(sessionId)) return false;
  if (fullInit) forceFullInit.add(sessionId);
  // Roster changes and forced full snapshots also use this path. Only an
  // already failed refresh should return to Retry if this attempt fails.
  const retrying = retryBackoff.has(sessionId) && store.get().sessions[sessionId]?.historyStale;
  cancelReconnect(sessionId);
  const entry = connections.get(sessionId);
  // This close is intentionally superseded, so it cannot settle hydration
  // through onclose. Clear its boundary before opening the replacement.
  if (entry) settleAndClose(sessionId, entry);
  openWs(sessionId, retrying ? 'manual' : 'reconnect');
  return true;
}

// settleAndClose removes a socket's ownership, settles its hydration boundary
// and timer, and closes it. Once ownership is removed the socket's own
// onclose/onmessage handlers bail out, so nothing from it can leak into a
// replacement connection.
function settleAndClose(sessionId, entry, { stale = false } = {}) {
  connections.delete(sessionId);
  const onTraffic = entry.onTraffic;
  entry.onTraffic = null;
  if (onTraffic) onTraffic(false);
  clearHistoryHydrationTimer(sessionId);
  finishHistoryHydration(sessionId, { stale });
  try { entry.ws.close(); } catch (_) { /* a replacement or absence is fine */ }
}

// (Re)start the init deadline: called when the socket is created and on every
// sign that its init is still arriving. On expiry the socket is abandoned
// right away rather than on its onclose, which a browser may only fire after a
// close handshake stuck behind the same slow link.
function noteInitProgress(sessionId, entry) {
  clearHistoryHydrationTimer(sessionId);
  hydrationTimers.set(sessionId, setTimeout(() => {
    if (connections.get(sessionId) !== entry) return;
    connections.delete(sessionId);
    keepFullInit(sessionId, entry);
    markLost(sessionId);
    failHistoryHydration(sessionId, true);
    try { entry.ws.close(); } catch (_) { /* already closing */ }
    scheduleReconnect(sessionId);
    flushAfterInits({ failed: true });
  }, INIT_IDLE_TIMEOUT_MS));
}

// readInitTransport turns what arrives before init into the init event. A
// large init comes as an init_begin announcement plus binary parts that
// concatenate to its JSON; each part is progress. Returns the event to route,
// or null while the init is still incomplete or the socket was closed for a
// malformed transfer.
function readInitTransport(sessionId, entry, data) {
  const reject = () => { entry.ws.close(); return null; };
  const parts = entry.initParts;
  if (typeof data !== 'string') {
    const bytes = new Uint8Array(data);
    if (!parts || bytes.byteLength === 0 || parts.received + bytes.byteLength > parts.bytes) return reject();
    parts.chunks.push(bytes);
    parts.received += bytes.byteLength;
    if (parts.chunks.length < parts.expected) {
      noteInitProgress(sessionId, entry);
      return null;
    }
    entry.initParts = null;
    if (parts.received !== parts.bytes) return reject();
    const joined = new Uint8Array(parts.bytes);
    let offset = 0;
    for (const chunk of parts.chunks) {
      joined.set(chunk, offset);
      offset += chunk.byteLength;
    }
    const evt = JSON.parse(new TextDecoder().decode(joined));
    return evt?.type === 'init' ? evt : reject();
  }
  const evt = JSON.parse(data);
  if (evt.type === 'init_begin') {
    const expected = evt.data?.parts;
    const total = evt.data?.bytes;
    if (parts || !Number.isInteger(expected) || expected < 1 || !Number.isInteger(total) || total < expected) return reject();
    entry.initParts = { expected, bytes: total, received: 0, chunks: [] };
    noteInitProgress(sessionId, entry);
    return null;
  }
  // Nothing may interleave with the parts of an init.
  return parts ? reject() : evt;
}

// Unconfirmed foreground and online replacements start fresh visually, not in the
// transport backoff. Either kind of retry can confirm a persistent failure.
function openWs(sessionId, reason = 'open') {
  const retry = reason === 'automatic' || reason === 'manual';
  pendingTimers.delete(sessionId);
  const cached = store.get().sessions[sessionId]?.messages || [];
  const cachedBase = lastDurableHistoryAnchor(cached)?.id;
  // delete() reports whether a full init was forced, consuming the flag.
  const skipDelta = forceFullInit.delete(sessionId);
  const useDeltaResume = !skipDelta && !!cachedBase;
  beginHistoryHydration(sessionId, {
    deltaResume: useDeltaResume,
    reconnecting: reason === 'reconnect' || reason === 'manual',
    automaticRetry: reason === 'automatic',
  });
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  let ws;
  try {
    const params = new URLSearchParams();
    if (useDeltaResume) params.set('since_msg', cachedBase);
    params.set('init_chunks', '1');
    // Lets the server skip text this client already streamed (message_end
    // when every delta arrived, run_end always); message_end still carries
    // it when a delta was lost, and an empty text keeps the streamed one.
    params.set('stream', '2');
    const query = params.size > 0 ? `?${params}` : '';
    ws = new WebSocket(`${proto}//${location.host}/api/sessions/${sessionId}/ws${query}`);
  } catch (_) {
    // Preserve the forced-full decision for the retry: the flag was consumed
    // above but this attempt never reached the server.
    if (skipDelta) forceFullInit.add(sessionId);
    markLost(sessionId);
    failHistoryHydration(sessionId, retry);
    scheduleReconnect(sessionId);
    flushAfterInits({ failed: true });
    return;
  }
  ws.binaryType = 'arraybuffer';
  const createdAt = Date.now();
  const entry = {
    ws,
    lastSeq: 0,
    attentionNamespace: '',
    initDone: false,
    initParts: null,
    openLatencyMs: Infinity,
    fullInit: skipDelta,
  };
  connections.set(sessionId, entry);
  noteInitProgress(sessionId, entry);
  // A socket the network swallows neither opens nor closes for many seconds.
  const unopened = setTimeout(() => { if (connections.get(sessionId) === entry && ws.readyState === 0) markLost(sessionId); }, UNOPENED_MS);

  ws.onopen = () => {
    clearTimeout(unopened);
    if (connections.get(sessionId) === entry && !entry.initDone) {
      entry.openLatencyMs = Math.max(0, Date.now() - createdAt);
      noteInitProgress(sessionId, entry);
      flushAfterFastOpens();
    }
  };

  ws.onmessage = (e) => {
    if (connections.get(sessionId)?.ws !== ws) return;
    markHeard(sessionId);
    let evt;
    if (entry.initDone) {
      if (typeof e.data !== 'string') {
        ws.close();
        return;
      }
      evt = JSON.parse(e.data);
      // Only the answer proves the link: a frame received before it died can
      // still be dispatched after the probe went out.
      if (evt.type === 'probe_ack') { entry.onTraffic?.(true); return; }
    } else {
      evt = readInitTransport(sessionId, entry, e.data);
      if (!evt) return;
    }
    if (evt.type === 'init') {
      const namespace = attentionNamespaceFromInit(evt.data);
      if (!namespace) {
        ws.close();
        return;
      }
      const namespaceTransition = attentionNamespaceTransition(
        store.get().sessions[sessionId], namespace, { allowCrossProcess: false },
      );
      if (!namespaceTransition.accepted) {
        ws.close();
        return;
      }
      // Only roster snapshots can choose between unordered server processes.
      // A live socket may still advance an ordered incarnation in its process.
      let rejectedDelta = false;
      batchUpdates(() => {
        adoptAttentionNamespace(sessionId, namespace);
        // A server only emits delta_base after validating its tree path, but a
        // client may have evicted or locally rewritten that prefix. Never append
        // a suffix to a different transcript: retry once without a resume token.
        if (evt.data?.delta_base && !canAppendHistoryDelta(store.get().sessions[sessionId]?.messages || [], evt.data.delta_base)) {
          rejectedDelta = true;
          return;
        }
        entry.lastSeq = evt.data?.last_seq ?? evt.seq ?? 0;
        entry.attentionNamespace = namespace;
        clearHistoryHydrationTimer(sessionId);
        confirmHistoryHydrationInit(sessionId, { deltaBase: !!evt.data?.delta_base });
        handleWsInit(sessionId, evt.data);
      });
      if (rejectedDelta) {
        forceFullInit.add(sessionId);
        // The server is there: what earlier failures earned does not apply.
        retryBackoff.delete(sessionId);
        ws.close();
        return;
      }
      entry.initDone = true;
      retryBackoff.delete(sessionId);
      flushAfterInits();
      return;
    }
    // A socket's init stamps every later frame with the runtime incarnation
    // that emitted it. Never let an old socket's bus sequence be interpreted
    // against a cursor namespace adopted from a newer roster snapshot.
    if (store.get().sessions[sessionId]?.attentionNamespace !== entry.attentionNamespace) {
      const namespaceTransition = attentionNamespaceTransition(
        store.get().sessions[sessionId], entry.attentionNamespace, { allowCrossProcess: false },
      );
      if (!namespaceTransition.accepted) {
        ws.close();
        return;
      }
      adoptAttentionNamespace(sessionId, entry.attentionNamespace);
    }
    // Bus sequences intentionally retain ordinary numeric ordering here. A
    // uint64 wrap cannot occur in a plausible server-process lifetime, and
    // JSON Numbers lose integer precision far before it, so a modular client
    // comparison would not be correct without a protocol-wide BigInt/string
    // migration. Zero is the ambiguous wrap value: fail closed and reconnect
    // rather than rendering it as an unsequenced live event.
    if (evt.type !== 'init' && evt.seq === 0) {
      ws.close();
      return;
    }
    if (evt.type !== 'init' && evt.seq > 0) {
      if (evt.seq <= entry.lastSeq) return;
      entry.lastSeq = evt.seq;
    }
    routeEvent(sessionId, evt);
  };

  ws.onclose = () => {
    clearTimeout(unopened);
    const current = connections.get(sessionId);
    if (current?.ws !== ws) return; // superseded
    connections.delete(sessionId);
    keepFullInit(sessionId, current);
    const onTraffic = current.onTraffic;
    current.onTraffic = null;
    if (onTraffic) onTraffic(false);
    if (!wantedIds.has(sessionId)) return; // intentionally removed
    markLost(sessionId);
    failHistoryHydration(sessionId, retry && !current.initDone);
    scheduleReconnect(sessionId);
    if (!current.initDone && !asleep.has(sessionId)) onRefused?.();
    flushAfterInits({ failed: true });
  };

  ws.onerror = () => {
    ws.close(); // triggers onclose → reconnect
  };
}

function routeEvent(sessionId, evt) {
  switch (evt.type) {
	case 'provider_execution':
	  handleWsProviderExecution(sessionId, evt.data);
	  break;
    case 'text_delta':
      handleWsTextDelta(sessionId, evt.data.delta);
      break;
    case 'thinking_delta':
      handleWsThinkingDelta(sessionId, evt.data.delta);
      break;
    case 'message_start':
      handleWsMessageStart(sessionId);
      break;
    case 'message_end':
      handleWsMessageEnd(sessionId, evt.data.text, evt.data.msg_id, evt.data.timestamp, evt.data.provider_source);
      break;
    case 'run_tokens':
      handleWsRunTokens(sessionId, evt.data);
      break;
    case 'tool_call_start':
      handleWsToolCallStart(sessionId, evt.data);
      break;
    case 'tool_call_delta':
      handleWsToolCallDelta(sessionId, evt.data);
      break;
    case 'tool_start':
      handleWsToolStart(sessionId, evt.data);
      break;
    case 'tool_update':
      handleWsToolUpdate(sessionId, evt.data);
      break;
    case 'tool_end':
      handleWsToolEnd(sessionId, evt.data);
      break;
    case 'state_change':
      handleWsStateChange(sessionId, evt.data, evt.seq);
      break;
    case 'permission_request':
      handleWsPermissionRequest(sessionId, evt.data, evt.seq);
      break;
    case 'ask_user':
      handleWsAskUser(sessionId, evt.data, evt.seq);
      break;
    case 'permission_resolved':
      handleWsPermissionResolved(sessionId, evt.data);
      break;
    case 'ask_resolved':
      handleWsAskResolved(sessionId, evt.data);
      break;
    case 'secret_request':
      handleWsSecretRequest(sessionId, evt.data, evt.seq);
      break;
    case 'secret_resolved':
      handleWsSecretResolved(sessionId, evt.data);
      break;
    case 'config_change':
      handleWsConfigChange(sessionId, evt.data);
      break;
    case 'subagent_count':
      handleWsSubagentCount(sessionId, evt.data.count);
      break;
    case 'subagent_complete':
      handleWsSubagentComplete(sessionId, evt.data);
      break;
    case 'subagent_start':
      handleWsSubagentStart(sessionId, evt.data);
      break;
    case 'subagent_title':
      handleWsSubagentTitle(sessionId, evt.data);
      break;
    case 'subagent_event':
      handleWsSubagentEvent(sessionId, evt.data);
      break;
    case 'subagent_end':
      handleWsSubagentEnd(sessionId, evt.data);
      break;
    case 'subagent_usage':
      handleWsSubagentUsage(sessionId, evt.data);
      break;
    case 'bash_job_start':
      handleWsBashJobStart(sessionId, evt.data);
      break;
    case 'bash_job_output':
      handleWsBashJobOutput(sessionId, evt.data);
      break;
    case 'bash_job_end':
      handleWsBashJobEnd(sessionId, evt.data);
      break;
    case 'bash_complete':
      handleWsBashComplete(sessionId, evt.data);
      break;
    case 'run_end':
      handleWsRunEnd(sessionId, evt.data, evt.seq);
      break;
    case 'command':
      handleWsCommand(sessionId, evt.data);
      break;
    case 'goal_change':
      handleWsGoalChange(sessionId, evt.data);
      break;
    case 'goal_iteration':
      handleWsGoalIteration(sessionId, evt.data);
      break;
    case 'goal_verify':
      handleWsGoalVerify(sessionId, evt.data);
      break;
    case 'goal_end':
      handleWsGoalEnd(sessionId, evt.data);
      break;
    case 'reaction':
      receiveReactionTurn(sessionId, evt.data);
      break;
    case 'reaction_queued':
      receiveReactions(sessionId, [evt.data]);
      break;
    case 'user_message':
      handleWsUserMessage(sessionId, evt.data);
      break;
    case 'steer':
      handleWsSteer(sessionId, evt.data);
      break;
    case 'steer_queued':
      handleWsSteerQueued(sessionId, evt.data);
      break;
    case 'steers_redirected':
      handleWsSteersRedirected(sessionId, evt.data?.steer_ids);
      break;
    case 'steers_canceled':
      cancelReactions(sessionId, evt.data?.discarded_steer_ids);
      handleWsSteersCanceled(sessionId, evt.data?.discarded_steer_ids, evt.data?.stop_id || evt.data?.recall_id);
      break;
    case 'command_queued':
      handleWsCommandQueued(sessionId, evt.data);
      break;
    case 'command_dequeued':
      handleWsCommandDequeued(sessionId, evt.data);
      break;
    case 'context_update':
      handleWsContextUpdate(sessionId, evt.data);
      break;
    case 'mcp_change':
      handleWsMcpChange(sessionId, evt.data);
      break;
    case 'session_cost':
      handleWsSessionCost(sessionId, evt.data);
      break;
    case 'read_cursor':
      applyServerReadCursor(sessionId, evt.data?.msg_id);
      break;
    case 'cache_usage':
      handleWsCacheUsage(sessionId, evt.data);
      break;
    case 'keepalive':
      handleWsKeepAlive(sessionId, evt.data);
      break;
    case 'ratelimit':
      handleWsRateLimit(sessionId, evt.data);
      break;
    case 'auto_verify_start':
      handleWsAutoVerifyStart(sessionId, evt.data);
      break;
    case 'auto_verify_end':
      handleWsAutoVerifyEnd(sessionId, evt.data);
      break;
    case 'compaction_start':
      handleWsCompactionStart(sessionId);
      break;
    case 'compaction_end':
      handleWsCompactionEnd(sessionId, evt.data);
      break;
    case 'background_compaction_state':
      handleWsBackgroundCompactionState(sessionId, evt.data);
      break;
    case 'context_trim':
      handleWsContextTrim(sessionId, evt.data);
      break;
  }
}
