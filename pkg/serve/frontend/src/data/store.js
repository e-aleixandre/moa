// store.js — immutable snapshot store with pub/sub

import { loadBookDrafts } from './book-draft.js';
import {
  initIds, allTileIds, allSessionIds, tileCount,
} from './tileTree.js';
import { pruneDrawerCollapsed, isOrdinarySession, COLLAPSIBLE_SECTIONS, SIDEBAR_MODES } from './util/project-sessions.js';
import { ARTIFACTS_CLOSED } from './artifacts-model.js';
import { rosterSessions } from './roster.js';

const STORAGE_KEY = 'moa-next-ui-state';

// The session panel's closed slice. It lives here rather than in
// data/session-panel.js because the initial state must not import the
// controller that reads this store back.
export const SESSION_PANEL_CLOSED = Object.freeze({
  ownerSessionId: null,
  open: false,
  page: 'root',
});

// The project owners' slice at rest (see data/owners.js). It lives here for
// the same reason the session panel's does: the initial state must not import
// the controller that reads this store back.
export const OWNERS_INITIAL = Object.freeze({
  list: [],
  loaded: false,
  error: null,
  retrying: false,
  // The owner whose dossier is open, and its book. The book is fetched per
  // owner and dropped when another one is opened: it is a listing on disk, and
  // a stale one would offer a Save against content nobody is looking at.
  bookOwnerId: null,
  bookStatus: 'idle', // 'idle' | 'loading' | 'ready' | 'error'
  bookFiles: [],
  bookError: null,
  // Unsaved text of the project summary, by owner, with the text and revision
  // it started from: leaving the page or the app keeps it (data/book-draft.js).
  bookDrafts: loadBookDrafts(),
  // The file open inside the Book tab, with its content once read.
  openOwnerId: null,
  openPath: null,
  openBody: '',
  openEditable: false,
  openRevision: '',
  openStatus: 'idle',
});

// The global tasks' slice (see data/tasks.js). Server state, never persisted:
// the database is the authority and every invalidation re-reads it.
export const TASKS_INITIAL = Object.freeze({
  list: [],
  counts: Object.freeze({ open_requests: 0, you: 0, backlog: 0, agents: 0 }),
  revision: 0,
  loaded: false,
  error: null,
  agents: false,
  // The session the Tasks view is narrowed to (opened from its status line),
  // or null for every task.
  session: null,
  projects: [],
  bySession: {},
  details: {},
  // A task's thread (GET /api/tasks/{id}/comments) while its detail shows:
  // { [id]: { comments, loaded } }.
  threads: {},
  // The reply typed in a task's thread and not yet sent: { [id]: text }. It
  // lives here, not in the composer, because the composer unmounts whenever
  // the foot shows something else (an edit, a closing note).
  threadDrafts: {},
  newSince: 0,
  // Done since you last looked, per list ('' is the global view, else a
  // session id): marks are the stored "last opened" moments (what the status
  // line counts from); visits are what the open list counted from.
  marks: {},
  visits: {},
  // The stored mark each visit started from, raw (0: never opened), which the
  // dots of new requests count from.
  rawVisits: {},
});

// The share picker's closed slice (see data/share.js). Same reason it lives
// here rather than in the controller: the initial state must not import the
// module that reads this store back.
export const SHARE_CLOSED = Object.freeze({
  id: '',
  status: 'idle', // 'idle' | 'loading' | 'ready'
  title: '',
  text: '',
  url: '',
  files: [],
});

function loadPersistedState() {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    if (raw) {
      const value = JSON.parse(raw);
      if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
      return {
        tileTree: value.tileTree && typeof value.tileTree === 'object' ? value.tileTree : undefined,
        focusedTile: typeof value.focusedTile === 'number' ? value.focusedTile : undefined,
        soundEnabled: typeof value.soundEnabled === 'boolean' ? value.soundEnabled : undefined,
        groupByProject: typeof value.groupByProject === 'boolean' ? value.groupByProject : undefined,
        sidebarMode: SIDEBAR_MODES.includes(value.sidebarMode) ? value.sidebarMode : undefined,
        drawerCollapsed: value.drawerCollapsed && typeof value.drawerCollapsed === 'object' && !Array.isArray(value.drawerCollapsed)
          ? Object.fromEntries(Object.entries(value.drawerCollapsed).filter(([, collapsed]) => typeof collapsed === 'boolean'))
          : undefined,
        collapsedSections: value.collapsedSections && typeof value.collapsedSections === 'object' && !Array.isArray(value.collapsedSections)
          ? Object.fromEntries(Object.entries(value.collapsedSections)
            .filter(([key, collapsed]) => COLLAPSIBLE_SECTIONS.includes(key) && typeof collapsed === 'boolean'))
          : undefined,
      };
    }
  } catch (_) { /* ignore */ }
  return {};
}

function persistState(s) {
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify({
      tileTree: s.tileTree,
      focusedTile: s.focusedTile,
      soundEnabled: s.soundEnabled,
      groupByProject: s.groupByProject,
      sidebarMode: s.sidebarMode,
      drawerCollapsed: s.drawerCollapsed,
      collapsedSections: s.collapsedSections,
    }));
  } catch (_) { /* ignore */ }
}

const persisted = loadPersistedState();

// Migrate from old format or restore tree
import { createTile } from './tileTree.js';
let initialTree;
if (persisted.tileTree) {
  initialTree = persisted.tileTree;
  initIds(initialTree);
} else {
  initialTree = createTile();
}

const initialIds = allTileIds(initialTree);
const initialFocused = initialIds.includes(persisted.focusedTile)
  ? persisted.focusedTile
  : initialIds[0] || 1;

let state = {
  sessions: {},

  // sessionsLoaded flips true after the first loadSessions() resolves, so the
  // conversation screen can distinguish LOADING (no fetch yet) from EMPTY (fetch
  // returned no visible session). Set by the App bootstrap.
  sessionsLoaded: false,

  // Cold start omits parked saved sessions until a surface needs the full archive.
  savedSessionsLoaded: false,
  savedSessionsLoading: false,
  savedSessionsError: null,
  savedCounts: null,
  missingSessions: {},

  usage: null, // global plan usage snapshot from /api/usage (null until first poll)

  // modelCatalog — the shared /api/models resource (see data/model-catalog.js).
  // Ephemeral like `usage`: server state, never persisted, so a stale catalog
  // can never mislabel a thinking meter.
  modelCatalog: { status: 'idle', entries: null },

  tileTree: initialTree,
  focusedTile: initialFocused,
  soundEnabled: persisted.soundEnabled || false,

  // Overview: group the session list by working directory when true. Named
  // groupByProject before the UI settled on "folder"; the key is persisted, so
  // renaming it would silently drop the preference of anyone who set it.
  groupByProject: persisted.groupByProject || false,
  // sidebarMode — which ORDER the sidebar's sessions take: 'recent' or
  // 'project'. It is a way of LOOKING at your work, so it is chosen and kept,
  // and it is persisted beside groupByProject rather than replacing it: the
  // boolean is what the rest of the list code reads, and dropping it would
  // silently reset the preference of anyone who set it.
  sidebarMode: persisted.sidebarMode || (persisted.groupByProject ? 'project' : 'recent'),
  drawerCollapsed: persisted.drawerCollapsed || {},
  // collapsedSections — the Recent list's own accordion (Owners and
  // Active), persisted beside the folder one for the same reason: folding a
  // section on the phone and finding it open on the desktop is the same list
  // disagreeing with itself.
  collapsedSections: persisted.collapsedSections || {},

  isMobile: false,
  // The one voice call of this client (data/voice-call-session.js), or null.
  voiceCall: null,
  // Owners asking to talk (data/call-requests.js): the server's full list.
  callRequests: { list: [], loaded: false },

  // view — which screen is showing: null = single conversation (or mobile),
  // 'grid' = pane grid. Seeded from the URL.
  view: (() => {
    try {
      if (typeof location === 'undefined') return null;
      return new URLSearchParams(location.search).get('view') || null;
    } catch (_) { return null; }
  })(),

  activeSession: null,

  // wake-on-event: events from GET /api/events — pending AND settled, since
  // the inbox keeps its history. inboxOpen is the inbox surface's own state:
  // the mobile push and the desktop spine swap read the same flag, so a toast
  // can open the inbox without knowing which layout it is talking to.
  events: [],
  inboxOpen: false,
  // The hooks events come in through (data/event-hooks.js), and where their
  // page is open inside Events: null, or { page, name }.
  eventHooks: { loaded: false, error: null, publicUrl: '', hooks: [] },
  hooksAt: null,
  // A request to open Settings on one provider (data/settings-view.js).
  settingsFocus: null,
  // A phone place is showing a page inside itself (data/places.js setPlaceSub).
  placeSub: false,
  // What the inbox is allowed to CLAIM about itself. Without these three the
  // surface cannot tell "nothing arrived" from "I could not ask": a failed
  // first load left `events` at [] and the view said "Nothing waiting.",
  // which is the app inventing an answer it does not have.
  //   eventsLoaded    — a GET /api/events has succeeded at least once
  //   eventsError     — the message of the LAST failed load, cleared on success
  //   eventsCheckedAt — when the last SUCCESSFUL load happened (ms)
  eventsLoaded: false,
  eventsError: null,
  eventsCheckedAt: null,
  // A retry in flight. Only the button reads it: the list keeps saying what is
  // still true while the request is out.
  eventsRetrying: false,

  // Command palette (⌘K). Lives in the store so the global mount in
  // app.jsx and the per-screen Spine buttons (onSearch/onNewSession) read and
  // write the same state rather than standing up a second pub/sub system.
  // paletteOpen toggles the overlay; paletteStep picks the initial step
  // ('search' | 'create') when it opens.
  paletteOpen: false,
  paletteStep: 'search',

  // Message search (data/message-search.js): the conversation whose search
  // bar is open, and the pending jump to a message.
  messageSearch: null,
  messageJump: null,

  // The project owners (see data/owners.js). Server state like `events`:
  // never persisted, so a stale roster can never offer an owner that is gone.
  owners: OWNERS_INITIAL,

  // Mobile session drawer. In the store for the same reason the palette is:
  // the empty state and the command palette both need to send the user into
  // it (see data/drawer.js). drawerStep is 'list' | 'new'.
  drawerOpen: false,
  drawerStep: 'list',

  // Artifacts drawer — ONE ephemeral, global slice (see data/artifacts.js).
  // It holds the conversation that owns the drawer, what it shows and the
  // state of its list request. The collection is server state and is refetched
  // on every open, so it deliberately does not live in session metadata.
  artifacts: ARTIFACTS_CLOSED,

  // Session panel — the same shape of ephemeral, global slice (see
  // data/session-panel.js): which conversation's dossier is open and which
  // page inside it. Never persisted: it is a place you are looking, not a
  // preference.
  sessionPanel: SESSION_PANEL_CLOSED,

  // Something shared into moa from another app, waiting for the owner to say
  // which session it belongs to (see data/share.js). Ephemeral by nature: the
  // durable copy is the service worker's, and it is dropped the moment the
  // share lands in a composer or the picker is dismissed.
  share: SHARE_CLOSED,

  // Global tasks (see data/tasks.js).
  tasks: TASKS_INITIAL,

  // Payloads handed to a specific session's composer: { [sessionId]: { id,
  // text, files } }. Keyed by session because the composer is mounted per
  // session and may not exist yet when the choice is made — picking a saved
  // session resumes it first, and its composer mounts a beat later.
  composerDrops: {},
  quoteDrafts: {},
  // The element picked in Live Preview, waiting in a session's composer.
  previewRefs: {},
};

let listeners = new Set();

export const store = {
  get() { return state; },
  subscribe(fn) {
    listeners.add(fn);
    return () => listeners.delete(fn);
  },
};

// The previous map goes first: it is the one the roster slot already holds, so
// only the new one pays for the comparison.
function rosterChanged(before, after) {
  const stable = rosterSessions(before);
  return rosterSessions(after) !== stable;
}

let batchDepth = 0;
let batchInitialState = null;

function commitStateChange(previous) {
  // A stream token replaces `sessions` without touching anything a folder is
  // made of, so the prune only runs when the roster itself changed.
  if (state.sessions !== previous.sessions && rosterChanged(previous.sessions, state.sessions)) {
    const savedByProject = !state.savedSessionsLoaded ? state.savedCounts?.byProject : null;
    const drawerCollapsed = pruneDrawerCollapsed(state.drawerCollapsed, Object.values(state.sessions), savedByProject);
    if (Object.keys(drawerCollapsed).length !== Object.keys(state.drawerCollapsed).length) state = { ...state, drawerCollapsed };
  }
  if (
    state.tileTree !== previous.tileTree ||
    state.focusedTile !== previous.focusedTile ||
    state.soundEnabled !== previous.soundEnabled ||
    state.groupByProject !== previous.groupByProject ||
    state.sidebarMode !== previous.sidebarMode ||
    state.drawerCollapsed !== previous.drawerCollapsed ||
    state.collapsedSections !== previous.collapsedSections
  ) {
    persistState(state);
  }
  listeners.forEach(fn => fn(state));
}

// batchUpdates coalesces synchronous setState/updateSession calls into one
// subscriber broadcast while keeping store.get() current after every write.
export function batchUpdates(fn) {
  if (batchDepth === 0) batchInitialState = state;
  batchDepth++;
  try {
    return fn();
  } finally {
    batchDepth--;
    if (batchDepth === 0) {
      const previous = batchInitialState;
      batchInitialState = null;
      if (state !== previous) commitStateChange(previous);
    }
  }
}

export function setState(patch) {
  const next = typeof patch === 'function' ? patch(state) : patch;
  if (!next || typeof next !== 'object') return;
  let changed = false;
  for (const key of Object.keys(next)) {
    if (!Object.is(state[key], next[key])) {
      changed = true;
      break;
    }
  }
  if (!changed) return;
  const previous = state;
  state = { ...state, ...next };
  if (batchDepth > 0) return;
  commitStateChange(previous);
}

export function updateSession(id, patch) {
  const sess = state.sessions[id];
  if (!sess) return;
  setState({
    sessions: { ...state.sessions, [id]: { ...sess, ...patch } },
  });
}

// --- Derived selectors ---

export function visibleSessionIds(s) {
  if (s.isMobile) {
    return s.activeSession ? [s.activeSession] : [];
  }
  return allSessionIds(s.tileTree);
}

export function isSessionInTile(s, sessionId) {
  return allSessionIds(s.tileTree).includes(sessionId);
}

export function sessionsByGroup(s) {
  const groups = {};
  for (const sess of Object.values(s.sessions)) {
    if (!isOrdinarySession(sess)) continue;
    const key = sess.cwd || 'Unknown';
    if (!groups[key]) groups[key] = [];
    groups[key].push(sess);
  }
  for (const arr of Object.values(groups)) {
    arr.sort((a, b) => (b.updated || 0) - (a.updated || 0));
  }
  return groups;
}

export function attentionCount(s) {
  return Object.values(s.sessions).filter(
    sess => isOrdinarySession(sess) && (sess.state === 'permission' || sess.state === 'error')
  ).length;
}

export const PARTIAL_SESSIONS = Symbol('partial-sessions');

export function hasDeferredSavedSessions(s = state) {
  return !s?.savedSessionsLoaded && s?.savedCounts !== null;
}

export function isSessionResolving(id, s = state) {
  if (!id || s?.sessions?.[id]) return false;
  if (s?.savedSessionsLoaded || s?.savedCounts === null) return false;
  return !s?.missingSessions?.[id];
}

export function getTileCount() {
  return tileCount(state.tileTree);
}
