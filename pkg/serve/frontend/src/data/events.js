// events.js — wake-on-event: the event inbox on the client.
//
// The inbox is its own surface (a pushed screen on mobile, a second list in
// the Spine), not a group inside the session list: a session is something you
// are working in, an event is something waiting to be filed, and mixing them
// made the list mean two things at once.
//
// Events still ride the existing session poll rather than a timer of their
// own: the inbox names the sessions an event can be sent to, so refreshing the
// two apart would let them disagree about what is open.

import { api, NOT_MODIFIED } from './api.js';
import { store, setState, visibleSessionIds } from './store.js';
import { requestMessageJump } from './message-search.js';
import { loadSessions, resumeSession } from './session-actions.js';
import { openSession } from './tile-actions.js';
import { navigate } from './router.js';
import { isPlaceView } from './places.js';
import { saveEventHook } from './event-hooks.js';
import { addToast, removeToast } from './notifications.js';
import { basename, modelCodename, projectKey, projectLabel, sessionTitle } from './util/format.js';
import { isOrdinarySession, ownerForProject } from './util/project-sessions.js';

// relAge is the session list's clock, kept identical to Sidebar/sessions.js and
// the mobile chrome's: an event's age must not read like a different clock.
function relAge(at) {
  const ms = eventCreatedAt(at);
  if (!ms) return '';
  const min = Math.floor((Date.now() - ms) / 60000);
  if (min < 1) return 'now';
  if (min < 60) return `${min}m`;
  const h = Math.floor(min / 60);
  if (h < 24) return `${h}h`;
  return `${Math.floor(h / 24)}d`;
}

// Event.Created is time.Time on the server, so /api/events encodes it as an
// ISO timestamp. Catalog fixtures use epoch milliseconds; accept both at the
// transport boundary instead of making their sort order depend on coercion.
function eventCreatedAt(at) {
  const ms = typeof at === 'number' ? at : Date.parse(at);
  return Number.isFinite(ms) ? ms : 0;
}

function sameEvents(prev, next) {
  if (prev === next) return true;
  if (!prev || !next || prev.length !== next.length) return false;
  return prev.every((event, i) => event.id === next[i].id
    && event.state === next[i].state
    && event.routed_to === next[i].routed_to
    && event.session_id === next[i].session_id
    && event.message_id === next[i].message_id
    && event.queued === next[i].queued
    && event.pending_reason === next[i].pending_reason);
}

// ── the inbox surface's open/closed state ───────────────────────────────────
// One flag for both layouts: Events is a place over whatever view is current
// (the main area on the desktop, a full screen on the phone), so a toast can
// open it without knowing which layout it is talking to. Opening it from
// another place replaces that place.
export function openInbox() {
  if (isPlaceView(store.get().view)) navigate(null);
  setState({ inboxOpen: true, hooksAt: null });
}
export function closeInbox() { setState({ inboxOpen: false }); }
export function toggleInbox() {
  if (store.get().inboxOpen) closeInbox();
  else openInbox();
}

// PENDING_REASON_COPY is why a row is still waiting. Tokens match
// events.PendingReason on the server; unknown values are hidden, not shown raw.
export const PENDING_REASON_COPY = {
  inbox: 'Its hook keeps events here. Choose where to send it.',
  no_session: 'No session is open in its folder.',
  many_sessions: 'Several sessions are open. Choose one.',
  session_unavailable: 'Its session could not take it. Choose another.',
  owner_unavailable: 'Its hook could not find the owner. Choose one.',
  delivery_failed: 'It could not be delivered. Send it again.',
  session_busy: 'The chat was busy when it arrived. Send it when you want.',
  rate_limited: 'Too many events arrived this hour. Send it when you want.',
};

export function pendingReasonLabel(reason) {
  return PENDING_REASON_COPY[reason] || '';
}

// isOpenEventCandidate matches serve.isOpenEventCandidate: live, not error,
// not waiting on a permission, not saved.
export function isOpenEventCandidate(session) {
  if (!session?.id) return false;
  switch (session.state) {
    case 'error':
    case 'permission':
    case 'saved':
      return false;
    default:
      return true;
  }
}

export function eventCreateSpec(event) {
  const spec = {};
  if (event?.create_model) spec.model = event.create_model;
  if (event?.create_thinking) spec.thinking = event.create_thinking;
  return spec;
}

export function eventCreateActionLabel(event, { specs = [], defaultModel = '' } = {}) {
  const raw = event?.create_model || defaultModel;
  const spec = (specs || []).find((item) => item.id === raw || item.catalogId === raw || item.alias === raw);
  const name = spec?.codename || modelCodename(raw) || raw;
  const thinking = event?.create_thinking || '';
  if (name && thinking) return `New session · ${name} ${thinking}`;
  if (name) return `New session · ${name}`;
  return 'New session';
}

// ── arrival announcements ───────────────────────────────────────────────────
// A poll that brings ids nobody has seen is the only moment an event is news.
// The first poll of a session is NOT news: everything in it is history the
// user is opening the app to read.
let knownIds = null;
let burst = null; // { toastId, count, at } — the 60 s coalescing window
let lastEventsEtag = '';

const BURST_WINDOW_MS = 60000;

export function __resetEventAnnouncementsForTests() {
  knownIds = null;
  burst = null;
  lastEventsEtag = '';
}

// announceArrivals toasts what just arrived. Delivered events point at their
// session, pending ones at the inbox. More than one inside a minute collapses
// into a single count: a burst of alerts must not become a wall of toasts.
export function announceArrivals(arrivals, { visible = [], now = Date.now() } = {}) {
  // Never toast for the conversation already on screen: the event's own block
  // is right there, and a toast would announce something already visible.
  const news = (arrivals || []).filter((event) => !(event.routed_to && visible.includes(event.routed_to)));
  if (news.length === 0) return null;

  const coalescing = burst && now - burst.at < BURST_WINDOW_MS;
  const count = (coalescing ? burst.count : 0) + news.length;
  if (coalescing) removeToast(burst.toastId);

  if (count > 1) {
    const toastId = addToast({
      title: `${count} new events`,
      detail: 'waiting in Events',
      type: 'info',
      onOpen: openInbox,
    });
    burst = { toastId, count, at: now };
    return toastId;
  }

  const [event] = news;
  const delivered = event.state === 'routed' && event.routed_to;
  const target = delivered ? store.get().sessions?.[event.routed_to] : null;
  const toastId = addToast({
    title: `${event.source} · ${event.title || 'event'}`,
    detail: delivered ? `→ ${target ? sessionTitle(target) : 'session'}` : 'waiting in Events',
    type: 'info',
    ...(delivered ? { sessionId: event.routed_to } : { onOpen: openInbox }),
  });
  burst = { toastId, count: 1, at: now };
  return toastId;
}

// loadEvents refreshes the inbox. A failure keeps the previous list — an event
// that is still waiting must not vanish because one poll failed — but it is
// also RECORDED, which is the part that used to be missing: the failure only
// reached console.error, so a first load that never succeeded left the surface
// showing "Nothing waiting." A user reading that has been told the inbox is
// empty when the truth is that we could not ask.
//
// Two facts come out of every attempt and the surface needs both:
//   eventsLoaded  — has this client EVER seen the real list? (false + error =
//                   nothing to show and no right to claim empty)
//   eventsError   — is the list on screen still current? (a list plus an error
//                   is stale data, worth showing, but not worth trusting)
export async function loadEvents() {
  try {
    const ifNoneMatch = store.get().eventsLoaded && knownIds !== null ? lastEventsEtag : '';
    const events = await api('GET', '/api/events', null, {
      ifNoneMatch,
      onResponseHeaders: (h) => { lastEventsEtag = h?.get?.('ETag') || ''; },
    });
    if (events === NOT_MODIFIED) {
      setState({ eventsLoaded: true, eventsError: null, eventsCheckedAt: Date.now() });
      return;
    }
    const list = Array.isArray(events) ? events : [];
    const first = knownIds === null;
    const previous = knownIds || new Set();
    knownIds = new Set(list.map((event) => event.id));
    if (!first) {
      const arrivals = list.filter((event) => !previous.has(event.id));
      if (arrivals.length > 0) {
        announceArrivals(arrivals, { visible: visibleSessionIds(store.get()) });
      }
    }
    const patch = { eventsLoaded: true, eventsError: null, eventsCheckedAt: Date.now() };
    if (!sameEvents(store.get().events, list)) patch.events = list;
    setState(patch);
  } catch (e) {
    // The message is kept as the user's evidence, not as a log line: the
    // surface prints the request that failed so the report is checkable.
    setState({ eventsError: eventLoadErrorMessage(e) });
  }
}

// eventLoadErrorMessage is what the failed inbox row says under its title. A
// bare Error keeps its message ("502: ..." from api()); anything without one
// falls back to naming the request, never to an empty line.
function eventLoadErrorMessage(e) {
  const message = String(e?.message || e || '').trim();
  return message ? `GET /api/events · ${message}` : 'GET /api/events failed';
}

// inboxStatus is the ONE place that decides which of the four things the inbox
// is allowed to say. The surface renders the answer; it does not re-derive it,
// so the desktop spine and the phone screen cannot disagree about whether the
// list on screen is true.
//
//   'loading' — nothing known yet and no failure to report
//   'error'   — never loaded AND the last attempt failed: no list, and saying
//               "empty" here is the lie this exists to prevent
//   'stale'   — a list was loaded once and the last attempt failed: show it,
//               and say since when it stopped being current
//   'ready'   — the list on screen is what the server last said
export function inboxStatus(state) {
  const loaded = !!state?.eventsLoaded;
  const error = state?.eventsError || null;
  if (!loaded) return error ? 'error' : 'loading';
  return error ? 'stale' : 'ready';
}

// inboxHealth is what the surfaces are handed: the status plus the two facts a
// failed or stale inbox has to state (what failed, and when the list was last
// true). Kept next to inboxCards so a chrome selector can compare it cheaply.
export function inboxHealth(state) {
  return {
    status: inboxStatus(state),
    error: state?.eventsError || '',
    checkedAt: state?.eventsCheckedAt || null,
    retrying: !!state?.eventsRetrying,
  };
}

export function inboxHealthSig(health) {
  return [
    health?.status || '',
    health?.error || '',
    health?.checkedAt || '',
    health?.retrying ? 'retrying' : '',
  ].join('\0');
}

// retryEvents is the Retry button's action. It does NOT clear the recorded
// failure first: on a stale list that would drop the "not updating" strip and
// put it back a second later, which reads as the list flickering between true
// and false. The attempt is announced with its own flag instead, so the button
// can say it is working while what is on screen keeps telling the truth.
export function retryEvents() {
  if (store.get().eventsRetrying) return Promise.resolve();
  setState({ eventsRetrying: true });
  return loadEvents().finally(() => setState({ eventsRetrying: false }));
}

export function loadEventDetail(id) {
  return api('GET', `/api/events/${encodeURIComponent(id)}`);
}

// Like a palette result, let the stream land locally or load ?around=.
export async function openEventSession(id, messageId) {
  if (store.get().sessions[id]?.state === 'saved') {
    try {
      await resumeSession(id);
    } catch {
      return; // resumeSession already showed the error.
    }
    closeInbox();
  } else if (!openSession(id)) return;
  if (messageId) requestMessageJump(id, messageId);
}

// settleEvent marks an event as decided locally the moment it is acted on, so
// it cannot be acted on twice while the next poll is on its way. The row stays
// in the list: the inbox keeps its history, it does not empty itself.
function settleEvent(id, patch) {
  setState({
    events: store.get().events.map((event) => (event.id === id ? { ...event, ...patch } : event)),
  });
}

function routeFailureToast(e) {
  addToast({
    title: 'Could not send event',
    detail: String(e.message || e),
    type: 'error',
  });
}

// routeEvent sends an event to a session and opens that session, which is
// where the event now lives. The row stays pending until the server agrees —
// an optimistic settle would close a decision that never happened.
export async function routeEvent(id, sessionId) {
  try {
    const event = await api('POST', `/api/events/${encodeURIComponent(id)}/route`, { session_id: sessionId });
    if (event) settleEvent(id, event);
    await loadSessions();
    const target = event?.routed_to || sessionId;
    if (target) {
      closeInbox();
      openSession(target);
    }
    return event;
  } catch (e) {
    routeFailureToast(e);
    throw e;
  }
}

// routeEventToNewSession creates the session for the event. Model and thinking
// are sent only when chosen (source snapshot or an explicit override); omitting
// them lets the server apply its default rather than inventing "medium".
export async function routeEventToNewSession(id, spec) {
  try {
    const event = await api('POST', `/api/events/${encodeURIComponent(id)}/route`, {
      new: true,
      ...(spec?.model ? { model: spec.model } : {}),
      ...(spec?.thinking ? { thinking: spec.thinking } : {}),
    });
    if (event) settleEvent(id, event);
    await loadSessions();
    if (event?.routed_to) {
      closeInbox();
      openSession(event.routed_to);
    }
    return event;
  } catch (e) {
    routeFailureToast(e);
    throw e;
  }
}

// routeEventToOwner sends an event straight to the project's owner
// conversation — the same POST /api/events/{id}/route convention as
// routeEvent, with {owner_id} instead of {session_id}. The owner steers or
// starts a turn exactly like a session route does (pkg/serve/inbox.go
// RouteEventToOwner).
//
// `follow` is the hook the event came in through, when the user also wants its
// next events there. It changes first: if that fails nothing has been sent.
// If the event is what fails, the error says so (`followed`): the hook is
// already saved and only the event is left to send.
export async function routeEventToOwner(id, ownerId, follow = null) {
  if (follow) await saveEventHook(follow, { target: { kind: 'owner', id: ownerId } });
  try {
    const event = await api('POST', `/api/events/${encodeURIComponent(id)}/route`, { owner_id: ownerId });
    if (event) settleEvent(id, event);
    await loadSessions();
    const target = event?.routed_to;
    if (target) {
      closeInbox();
      openSession(target);
    }
    if (follow) addToast({ title: 'Future events will come here too', detail: follow.name, type: 'info' });
    return event;
  } catch (e) {
    routeFailureToast(e);
    if (follow) e.followed = true;
    throw e;
  }
}

export async function dismissEvent(id) {
  await api('POST', `/api/events/${encodeURIComponent(id)}/dismiss`);
  settleEvent(id, { state: 'dismissed', pending_reason: undefined });
}

// dismissSource is the bulk case: a source that fires all night is ignored in
// one gesture instead of one row at a time. Only what is still WAITING is
// touched — history is not rewritten.
export async function dismissSource(source) {
  const result = await api('POST', '/api/events/dismiss', { source });
  // The server dismisses this source atomically. Mirror every pending row now
  // rather than issuing one single-dismiss request per row, which can race a
  // fresh poll and does not use the bulk endpoint.
  setState({
    events: store.get().events.map((event) => (
      event.source === source && (event.state || 'new') === 'new'
        ? { ...event, state: 'dismissed', pending_reason: undefined }
        : event
    )),
  });
  return result;
}

// inboxCards projects the inbox: the event plus the open sessions of its
// project. An event without a project can only be sent to an existing session,
// so it offers every open one. The list is what makes the choice possible, so
// it is computed here — the surface only renders it, and the two cannot
// disagree about which sessions are live.
//
// Saved sessions are not candidates: an event delivered to a session nobody is
// running would sit unread with no turn behind it.
export function inboxCards(sessions, events, owners = []) {
  if (!events || events.length === 0) return [];
  // An owner's own conversation is never a SESSION destination (the backend
  // refuses one too) — it is offered separately below, as the project's
  // standing agent rather than one more session in the list.
  // Pre-filter and pre-project open candidates ONCE across the whole inbox
  // instead of scanning thousands of saved sessions for every event.
  const openTargets = [];
  const targetsByProject = new Map();
  const candidates = [];
  for (const s of Object.values(sessions || {})) {
    if (isOpenEventCandidate(s) && isOrdinarySession(s)) candidates.push(s);
  }
  candidates.sort((a, b) => (b.updated || 0) - (a.updated || 0));
  for (const s of candidates) {
    const card = {
      id: s.id,
      title: sessionTitle(s),
      state: s.state || 'idle',
      when: relAge(s.updated),
      brief: s.last,
      path: s.cwd,
      origin: s.origin,
    };
    openTargets.push(card);
    const pKey = projectKey(s.cwd);
    if (!targetsByProject.has(pKey)) targetsByProject.set(pKey, []);
    targetsByProject.get(pKey).push(card);
  }
  return events.map((event) => {
    const project = projectKey(event.project);
    const targets = project ? (targetsByProject.get(project) || []) : openTargets;
    // A settled event names where it went; if that session is gone from the
    // roster the row falls back to a generic phrase rather than an empty name.
    const sessionId = event.session_id || event.routed_to;
    const routedTo = sessionId ? sessions?.[sessionId] : null;
    const routedOwner = sessionId && owners.find((o) => o.session_id === sessionId);
    // The project's owner, offered as a destination only once it has a
    // conversation of its own to receive the event (resolveEventOwner on the
    // server requires the same thing).
    const projectOwner = project ? ownerForProject(owners, project) : null;
    const owner = projectOwner && projectOwner.session_id
      ? {
        id: projectOwner.id,
        name: projectOwner.name,
        avatar: projectOwner.avatar,
        codebase_key: projectOwner.codebase_key,
        session_state: projectOwner.session_state,
        unseen: projectOwner.unseen,
      }
      : null;
    // Every owner with a conversation can receive any event (the server
    // accepts any valid owner_id), so an event with no project — or whose
    // project owner is gone — is never stuck. The project's own owner leads.
    const ownerDests = owners
      .filter((o) => o.session_id)
      .map((o) => ({
        id: o.id,
        name: o.name,
        avatar: o.avatar,
        codebase_key: o.codebase_key,
        session_state: o.session_state,
        unseen: o.unseen,
        isProject: Boolean(owner && o.id === owner.id),
      }))
      .sort((a, b) => (Number(b.isProject) - Number(a.isProject))
        || String(a.name || '').localeCompare(String(b.name || '')));
    return {
      event,
      age: relAge(event.created),
      pending: (event.state || 'new') === 'new',
      sessions: targets,
      owner,
      owners: ownerDests,
      project,
      projectLabel: projectLabel(event.project),
      // Last path segment: the row's meta line, so "moa/main" in a 272px
      // column does not eat the age. The decision head keeps projectLabel.
      projectName: event.project ? basename(event.project) : '',
      routedToTitle: routedOwner?.name || (routedTo ? sessionTitle(routedTo) : ''),
      routedToOwner: Boolean(routedOwner || routedTo?.kind === 'owner'),
      routedToAvailable: Boolean(routedTo),
    };
  });
}

export function inboxPendingCount(cards) {
  return (cards || []).filter((card) => card.pending).length;
}

// inboxGroups is what the surface paints: one list, two sections, newest
// first inside each. Waiting is always present (the badge is its length);
// Settled is the receipt and only appears when there is history. There is
// no Pending/All filter — a filter hid the relationship between the badge
// and the list. Project is a datum on the row, not a third grouping level.
export function inboxGroups(cards) {
  if (!(cards || []).length) return [];
  const shown = cards
    .slice()
    .sort((a, b) => eventCreatedAt(b.event.created) - eventCreatedAt(a.event.created));
  const waiting = shown.filter((card) => card.pending);
  const settled = shown.filter((card) => !card.pending);
  const groups = [{ key: 'waiting', label: 'Waiting', attn: true, cards: waiting }];
  if (settled.length) groups.push({ key: 'settled', label: 'Settled', attn: false, cards: settled });
  return groups;
}

// inboxSig is the change signal the chrome selectors compare on: identity, the
// event's state, and the sessions its sheet would offer.
function destinationSig(o) {
  return [o.id, o.name, o.session_state, o.unseen ? '1' : '0', o.avatar?.shape, o.avatar?.color, o.avatar?.tone].join(':');
}

export function inboxSig(cards) {
  return (cards || [])
    .map((c) => [
      c.event.id,
      c.event.state || 'new',
      c.event.pending_reason || '',
      c.age || '',
      c.event.session_id || c.event.routed_to || '',
      c.event.message_id || '',
      c.event.queued ? 'queued' : '',
      c.routedToOwner ? 'owner' : '',
      c.routedToTitle || '',
      c.routedToAvailable ? 'available' : 'unavailable',
      c.sessions.map((s) => `${s.id}:${s.state}:${s.when}:${s.brief || ''}:${s.path || ''}:${s.origin || ''}`).join(','),
      c.owner ? destinationSig(c.owner) : '',
      (c.owners || []).map(destinationSig).join(','),
    ].join('\0'))
    .join('\n');
}
