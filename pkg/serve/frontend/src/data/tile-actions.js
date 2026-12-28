// tile-actions.js — tile tree manipulation and visibility management

import { closeTasksView, forgetTasksOrigin } from './tasks-view.js';
import { closeForYouView, forgetForYouOrigin } from './for-you.js';
import { closeSettingsView, forgetSettingsOrigin } from './settings-view.js';
import { acknowledgeVisibleAttentionThrough, syncConnections } from './api.js';
import { store, setState, updateSession, visibleSessionIds } from './store.js';
import { armReadAnchor, __resetReadAnchorsForTests } from './stream-read-anchor.js';
import { landingOrder } from './util/project-sessions.js';
import { rosterSessions } from './roster.js';
import {
  allTileIds, allSessionIds, findTile, tileCount,
  splitTileNode, removeTileNode, setTileSession, swapSessions,
  clearSession, setRatioAtPath, presetTree, splitRoot,
} from './tileTree.js';

export function applyPreset(presetId) {
  const state = store.get();
  const currentSessions = allSessionIds(state.tileTree);
  const tree = presetTree(presetId);
  const newTileIds = allTileIds(tree);
  let result = tree;
  for (let i = 0; i < Math.min(currentSessions.length, newTileIds.length); i++) {
    if (currentSessions[i]) {
      result = setTileSession(result, newTileIds[i], currentSessions[i]);
    }
  }
  const focused = newTileIds[0] || 1;
  setState({ tileTree: result, focusedTile: focused });
  autoFillTiles();
  afterVisibilityChange();
}

export function splitTile(tileId, direction) {
  const state = store.get();
  const tree = splitTileNode(state.tileTree, tileId, direction);
  setState({ tileTree: tree });
  const ids = allTileIds(tree);
  const oldIds = allTileIds(state.tileTree);
  const newId = ids.find(id => !oldIds.includes(id));
  if (newId) setState({ focusedTile: newId });
  autoFillTiles();
  afterVisibilityChange();
}

export function addPane(direction) {
  const state = store.get();
  const oldIds = allTileIds(state.tileTree);
  const tree = splitRoot(state.tileTree, direction);
  setState({ tileTree: tree });
  const ids = allTileIds(tree);
  const newId = ids.find(id => !oldIds.includes(id));
  if (newId) setState({ focusedTile: newId });
  autoFillTiles();
  afterVisibilityChange();
}

export function closeTile(tileId) {
  const state = store.get();
  if (tileCount(state.tileTree) <= 1) return;
  const tree = removeTileNode(state.tileTree, tileId);
  const ids = allTileIds(tree);
  const focused = ids.includes(state.focusedTile) ? state.focusedTile : ids[0];
  setState({ tileTree: tree, focusedTile: focused });
  afterVisibilityChange();
}

export function assignToTile(tileId, sessionId) {
  const state = store.get();
  const targetTile = findTile(state.tileTree, tileId);
  const targetSession = targetTile ? targetTile.sessionId : null;

  let sourceTileId = null;
  for (const tid of allTileIds(state.tileTree)) {
    const t = findTile(state.tileTree, tid);
    if (t && t.sessionId === sessionId) { sourceTileId = tid; break; }
  }

  let tree = state.tileTree;
  if (sourceTileId && targetSession && sourceTileId !== tileId) {
    tree = swapSessions(tree, sourceTileId, tileId);
  } else {
    tree = clearSession(tree, sessionId);
    tree = setTileSession(tree, tileId, sessionId);
  }
  setState({ tileTree: tree, focusedTile: tileId });
  afterVisibilityChange();
}

// focusTile marks a tile as focused. By default it also moves the keyboard
// caret into that tile's input (used by keyboard navigation, e.g. Ctrl+1/2).
//
// For pointer-driven selection pass { respectSelection: true }: the input is
// still focused (so keystrokes go to the tile you clicked, not the previously
// focused one) UNLESS the click produced/left an active text selection, in
// which case focusing is skipped so we don't collapse the selection.
export function focusTile(tileId, { focusInput = true, respectSelection = false } = {}) {
  const state = store.get();
  const ids = allTileIds(state.tileTree);
  if (!ids.includes(tileId)) return;
  setState({ focusedTile: tileId });
  if (!focusInput) return;
  if (respectSelection) {
    const sel = typeof window !== 'undefined' && window.getSelection && window.getSelection();
    if (sel && !sel.isCollapsed && String(sel).length > 0) return;
  }
  requestAnimationFrame(() => {
    const tile = document.querySelector(`[data-tile-id="${tileId}"]`);
    if (tile) {
      const ta = tile.querySelector('textarea');
      if (ta) ta.focus();
    }
  });
}

export function focusTileByIndex(idx) {
  const state = store.get();
  const ids = allTileIds(state.tileTree);
  if (idx >= 0 && idx < ids.length) focusTile(ids[idx]);
}

export function swapTiles(id1, id2) {
  const state = store.get();
  if (id1 === id2) return;
  const tree = swapSessions(state.tileTree, id1, id2);
  setState({ tileTree: tree, focusedTile: id2 });
  afterVisibilityChange();
}

export function resizeSplit(path, ratio) {
  const state = store.get();
  const tree = setRatioAtPath(state.tileTree, path, ratio);
  setState({ tileTree: tree });
}

export function setActiveSession(id) {
  setState({ activeSession: id });
  afterVisibilityChange();
}

// leavePlaces closes the open place (For you, Events, Tasks, Settings) so the
// conversation under it is what shows.
// A place left this way lands on the conversation, never on the place it was
// opened from.
export function leavePlaces() {
  const state = store.get();
  forgetTasksOrigin();
  forgetForYouOrigin();
  forgetSettingsOrigin();
  if (state.view === 'tasks') closeTasksView();
  if (state.view === 'foryou') closeForYouView();
  if (state.view === 'settings') closeSettingsView();
  if (state.inboxOpen) setState({ inboxOpen: false });
}

// openSession brings a session into view regardless of layout — used by push
// notification routing (?session= on cold start, postMessage on warm focus).
// Returns false if the session isn't loaded so the caller can fall back.
export function openSession(id) {
  const state = store.get();
  if (!state.sessions[id]) return false;
  // A session opened from anywhere (the sidebar, the palette, a toast, a
  // task's "Asked by") is shown: whatever place was open gives the screen back.
  leavePlaces();
  if (state.isMobile) setActiveSession(id);
  else assignToTile(state.focusedTile, id);
  return true;
}

export function toggleSound() {
  const state = store.get();
  setState({ soundEnabled: !state.soundEnabled });
}

export function setMobile(isMobile) { setState({ isMobile }); }

export function autoFillTiles() {
  const state = store.get();
  const assigned = new Set(allSessionIds(state.tileTree));
  const available = landingOrder(state.sessions, state.owners?.list)
    .filter(id => !assigned.has(id));

  if (available.length === 0) return;

  let tree = state.tileTree;
  let changed = false;
  for (const tileId of allTileIds(tree)) {
    if (available.length === 0) break;
    const tile = findTile(tree, tileId);
    if (tile && !tile.sessionId) {
      tree = setTileSession(tree, tileId, available.shift());
      changed = true;
    }
  }
  if (changed) {
    setState({ tileTree: tree });
    afterVisibilityChange();
  }
}

export function autoSelectMobile() {
  const state = store.get();
  if (state.activeSession && state.sessions[state.activeSession]) return;
  const [first] = landingOrder(state.sessions, state.owners?.list);
  if (first) {
    setState({ activeSession: first });
    afterVisibilityChange();
  }
}

// landingKey names the SET of conversations the app may land on. Landing is
// re-decided when it changes, not when the roster's size does: a conversation
// that turns live in place — an owner woken by a report, a saved session
// resumed from another client — keeps the count but must still pull an empty
// screen onto it. Sorted, so recency churn alone never re-decides.
export function landingKey(state) {
  return landingOrder(state.sessions, state.owners?.list).sort().join(',');
}

// watchLanding re-lands whenever the layout, the roster size or the landing set
// changes. It waits for `sessionsLoaded`, which bootstrap only sets once both
// the sessions and the owners have answered: deciding earlier could show the
// empty state for work whose owner is not known yet.
//
// On desktop a change of the landing set alone only fills the FOCUSED pane when
// it is empty — that is the empty state. Other empty panes keep being filled
// only when a session is created or deleted: a pane the user emptied on purpose
// is not refilled because some conversation woke up elsewhere.
export function watchLanding() {
  let last = null;
  let lastLanding = null;
  let seen = null;
  let seenRoster = null;
  const check = (s) => {
    if (!s.sessionsLoaded) return;
    // Every stream token is a store update; only the inputs of the key matter,
    // and a token is not one of them (rosterSessions).
    const roster = rosterSessions(s.sessions);
    if (seen && seenRoster === roster && seen.owners === s.owners && seen.isMobile === s.isMobile) return;
    seen = s;
    seenRoster = roster;
    const key = `${s.isMobile ? 1 : 0}|${Object.keys(s.sessions).length}`;
    const landing = landingKey(s);
    if (key === last && landing === lastLanding) return;
    const layoutOrCount = key !== last;
    last = key;
    lastLanding = landing;
    if (s.isMobile) autoSelectMobile();
    else if (layoutOrCount) autoFillTiles();
    else fillFocusedIfEmpty();
  };
  check(store.get());
  return store.subscribe(check);
}

function fillFocusedIfEmpty() {
  const state = store.get();
  const tile = findTile(state.tileTree, state.focusedTile);
  if (!tile || tile.sessionId) return;
  const assigned = new Set(allSessionIds(state.tileTree));
  const next = landingOrder(state.sessions, state.owners?.list).find(id => !assigned.has(id));
  if (!next) return;
  setState({ tileTree: setTileSession(state.tileTree, tile.id, next) });
  afterVisibilityChange();
}

// releaseStaleSaved drops any session that is currently `saved` (closed) from
// the places that decide what the conversation surface shows: desktop tiles and
// the mobile activeSession. Called once at bootstrap, BEFORE autoFillTiles /
// autoSelectMobile / afterVisibilityChange run, so a persisted focusedTile that
// restored a now-saved session doesn't render it as if open — nor get silently
// auto-resumed (a server-side side effect we must never trigger on page load).
// The user picks what to resume from the empty state; we never do it for them.
export function releaseStaleSaved() {
  const state = store.get();
  const patch = {};

  let tree = state.tileTree;
  let changed = false;
  for (const sid of allSessionIds(tree)) {
    const sess = state.sessions[sid];
    if (sess && sess.state === 'saved') {
      tree = clearSession(tree, sid);
      changed = true;
    }
  }
  if (changed) patch.tileTree = tree;

  const active = state.activeSession;
  if (active && (!state.sessions[active] || state.sessions[active]?.state === 'saved')) {
    patch.activeSession = null;
  }

  if (Object.keys(patch).length > 0) setState(patch);
}

// Lazy import to break the circular dependency: session-actions → tile-actions
// → session-actions (via resumeSession). We load it dynamically on first use.
let _resumeSession = null;
async function getResumeSession() {
  if (!_resumeSession) {
    const mod = await import('./session-actions.js');
    _resumeSession = mod.resumeSession;
  }
  return _resumeSession;
}

const resumingIds = new Set();

// afterVisibilityChange auto-resumes a saved session that becomes visible — but
// ONLY after the first (bootstrap) pass. On bootstrap a persisted focusedTile /
// activeSession may point at a session that is now saved (closed); resuming it
// then would be a page-load side effect (server process, cost) and would show a
// closed session as if open. So the first pass RELEASES stale saved sessions
// instead (EMPTY-STATE-SPEC §1.2) and the user resumes intentionally from the
// empty state. Every later pass (an intentional open/tap/DnD makes a saved
// session visible) resumes as before.
let booted = false;
let previouslyVisible = new Set();

// Test-only: reset the bootstrap guard so a test can exercise the first-pass
// (release-not-resume) branch deterministically regardless of order.
export function __resetBootForTests() {
  booted = false;
  previouslyVisible.clear();
  __resetReadAnchorsForTests();
}

export function afterVisibilityChange() {
  const bootstrapPass = !booted;
  let state = store.get();
  let visible = visibleSessionIds(state);

  if (!booted) {
    booted = true;
    releaseStaleSaved();
    state = store.get();
    visible = visibleSessionIds(state);
  } else {
    for (const id of visible) {
      const sess = state.sessions[id];
      if (sess?.state === 'saved' && !resumingIds.has(id)) {
        resumingIds.add(id);
        getResumeSession().then(resume =>
          resume(id)
            .catch(e => console.error('Auto-resume failed for', id, e))
            .finally(() => resumingIds.delete(id))
        );
      }
    }
  }

  // Arm before syncConnections / acknowledgement can recognize the badge as
  // read. The first bootstrap pass merely records restored visibility: only a
  // later user-driven transition into view may consume this one-shot intent.
  if (!bootstrapPass) {
    for (const id of visible) {
      if (!previouslyVisible.has(id)) armReadAnchor(state.sessions[id]);
    }
  }
  previouslyVisible = new Set(visible);

  const connectable = visible.filter(id => state.sessions[id]?.state !== 'saved');
  // Opening a socket synchronously marks its retained history pending. Do that
  // before considering an unread badge: tapping a stale transcript must not
  // acknowledge the result until init makes the history authoritative.
  // Store-level presentation transitions are also exercised by non-DOM unit
  // tests. There is no socket endpoint in that environment; the acknowledgement
  // pass below remains meaningful, while connection ownership is browser-only.
  if (typeof location !== 'undefined') syncConnections(connectable);

  if (typeof document === 'undefined' || !document.hidden) {
    const current = store.get();
    for (const id of visibleSessionIds(current)) {
      const sess = current.sessions[id];
      // Only a confirmed authoritative init makes a selected transcript read.
      // A cached or stale one leaves the occurrence alone until its own init
      // lands, so a badge is never cleared for content this client never got.
      if (sess?.historyHydrated) {
        if (sess.attentionNamespace) {
          const throughSeq = sess.readCandidateSeq || sess.ackedThroughSeq || 0;
          // Stay behind the sequence gate: a retry must not clear attention
          // that the init did not render.
          if (throughSeq) {
            acknowledgeVisibleAttentionThrough(id, throughSeq, sess.attentionNamespace).catch(() => {});
          }
		}
      }
    }
  }
}
