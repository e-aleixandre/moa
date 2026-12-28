import { focusedSessionId } from "../../data/selectors.js";
import { forYouSlice } from "../../data/for-you.js";
import { waitingByOwner } from "../../data/for-you-session.js";
import { sessionDisplayDotState, sessionTitle, shortPath } from "../../data/util/format.js";
import { attentionKind, ordinarySessions } from "../../data/util/project-sessions.js";
import { wantsToTalkIds } from "../../data/call-requests-model.js";
import { ownerRows } from "../../data/owners-model.js";
import { ownersHealth, ownersSlice } from "../../data/owners.js";
import { allTileIds, findTile } from "../../data/tileTree.js";
import { inboxCards, inboxHealth, inboxHealthSig, inboxPendingCount, inboxSig } from "../../data/events.js"; // wake-on-event
import { silentMinutes, silenceAge } from "../../data/silence.js";
import { clockBucket, memoRefs, rosterSessions, sameBy } from "../../data/roster.js";

function relAge(updated) {
  if (!updated) return "";
  const diff = Date.now() - updated;
  const min = Math.floor(diff / 60000);
  if (min < 1) return "now";
  if (min < 60) return `${min}m`;
  const h = Math.floor(min / 60);
  if (h < 24) return `${h}h`;
  const d = Math.floor(h / 24);
  return `${d}d`;
}

/* ── The second line of a session row ─────────────────────────────────────
   It says WHY the session wants you, not what the conversation was about.
   The list is a queue of things to do; the summary of the talk is inside the
   session, one click away, and it never told you whether to open it.

   Nothing here is a new datum: the reason is the display state that already
   colours the dot (sessionDisplayDotState) narrowed through attentionKind,
   which is the same predicate the Needs attention group partitions with — so
   the group and the sentence can never disagree. The elapsed minutes come
   from runStartedAtMs, already in the store for the live bar's timer.

   A session with no reason (idle, saved) returns null and the row falls back
   to its path: two lines is the budget, and the more useful datum wins. */
const REASON_TONE = { permission: "yellow", error: "red", unseen: "mauve" };

function runningFor(sess, now) {
  const started = sess.runStartedAtMs || 0;
  if (!started) return "";
  const min = Math.floor(Math.max(0, now - started) / 60000);
  if (min < 1) return "";
  if (min < 60) return `${min}m`;
  return `${Math.floor(min / 60)}h`;
}

export function sessionRowReason(sess, now = Date.now()) {
  if (!sess) return null;
  const kind = attentionKind(sess);
  // A session blocked only on a password says so: it will not move until it is
  // entered, which "Needs your answer" does not tell. Same row, same tone.
  if (kind === "permission" && sess.secretIds?.length > 0 && !sess.pendingPerm && !sess.pendingAsk) {
    return { text: "Needs password", tone: REASON_TONE.permission, lock: true };
  }
  if (kind === "permission") return { text: "Needs your answer", tone: REASON_TONE.permission };
  if (kind === "error") return { text: "Stopped with an error", tone: REASON_TONE.error };
  // Its turn ended to wait for its owner: that says more than "answered".
  if (sess.ownerQuestion && sess.state !== "running") return { text: `Waiting for ${sess.ownerQuestion.owner}`, tone: "neutral" };
  if (kind === "unseen") return { text: "Answered · not read yet", tone: REASON_TONE.unseen };
  if (sessionDisplayDotState(sess) === "running") {
    const quiet = silentMinutes(sess, now);
    if (quiet > 0) return { text: `No activity · ${silenceAge(quiet)}`, tone: "yellow" };
    const age = runningFor(sess, now);
    return { text: age ? `Running · ${age}` : "Running", tone: "neutral" };
  }
  return null;
}

export function sessionRowBrief(sess) {
  return sessionRowReason(sess)?.text || "";
}

function toSpineRow(s, extra = {}, precomputedWhen) {
  const reason = sessionRowReason(s);
  return {
    id: s.id,
    title: sessionTitle(s),
    state: sessionDisplayDotState(s),
    unseen: !!s.unseen,
    when: precomputedWhen !== undefined ? precomputedWhen : relAge(s.updated),
    brief: reason?.text || "",
    briefTone: reason?.tone || "",
    briefLock: !!reason?.lock,
    path: reason ? "" : (shortPath(s.cwd) || s.cwd || ""),
    origin: s.origin || undefined,
    detachedOwnerId: s.detachedOwnerId,
    cwd: s.cwd || "",
    updated: s.updated || 0,
    ...extra,
  };
}

let savedSpineRowCache = new WeakMap();
let lastDesktopSavedRows = null;

function mapSavedSpineRow(s) {
  const when = relAge(s.updated);
  const cached = savedSpineRowCache.get(s);
  if (
    cached
    && cached.when === when
    && cached.title === s.title
    && cached.cwd === s.cwd
    && cached.updated === s.updated
    && cached.unseen === !!s.unseen
    && cached.origin === s.origin
    && cached.detachedOwnerId === s.detachedOwnerId
    && cached.questionIds === s.questionIds
    && cached.secretIds === s.secretIds
    && cached.ownerQuestion === s.ownerQuestion
  ) {
    return cached.row;
  }
  const row = toSpineRow(s, { saved: true }, when);
  savedSpineRowCache.set(s, {
    when, title: s.title, cwd: s.cwd, updated: s.updated,
    unseen: !!s.unseen, origin: s.origin, detachedOwnerId: s.detachedOwnerId,
    questionIds: s.questionIds, secretIds: s.secretIds, ownerQuestion: s.ownerQuestion,
    row,
  });
  return row;
}

// spineSessions — open vs saved, newest first. Optional paneOf (session id →
// "P1") is the grid's badge; conversation view omits it.
export function spineSessions(sessions, paneOf) {
  // The owners' own conversations are in the roster but never in this list:
  // they are reached from the sidebar's Owners mode.
  const all = ordinarySessions(Object.values(sessions || {}));
  const activeList = [];
  const savedList = [];
  for (const s of all) {
    if (s.state === "saved") savedList.push(s);
    else activeList.push(s);
  }
  activeList.sort((a, b) => (b.updated || 0) - (a.updated || 0));
  savedList.sort((a, b) => (b.updated || 0) - (a.updated || 0));
  const active = activeList.map((s) => toSpineRow(s, paneOf?.get(s.id) ? { pane: paneOf.get(s.id) } : {}));
  const mappedSaved = new Array(savedList.length);
  let sameAsLast = lastDesktopSavedRows !== null && lastDesktopSavedRows.length === savedList.length;
  for (let i = 0; i < savedList.length; i++) {
    const row = mapSavedSpineRow(savedList[i]);
    mappedSaved[i] = row;
    if (sameAsLast && row !== lastDesktopSavedRows[i]) sameAsLast = false;
  }
  const saved = sameAsLast ? lastDesktopSavedRows : mappedSaved;
  lastDesktopSavedRows = saved;
  return { active, saved };
}

export function paneBadges(tileTree) {
  const paneOf = new Map();
  if (!tileTree) return paneOf;
  for (const [i, tileId] of allTileIds(tileTree).entries()) {
    const tile = findTile(tileTree, tileId);
    if (tile && tile.sessionId) paneOf.set(tile.sessionId, `P${i + 1}`);
  }
  return paneOf;
}

// activeOwnerIdOf — the owner whose own conversation is the one on screen.
// Read from the session rather than stored: the pane is the single source of
// "where you are", and a second field could disagree with it.
export function activeOwnerIdOf(state) {
  const id = state?.isMobile ? state.activeSession : focusedSessionId(state);
  const sess = id ? state.sessions[id] : null;
  if (!sess || (sess.kind || "") !== "owner") return null;
  const own = (ownersSlice(state).list || []).find((o) => o.session_id === sess.id);
  return own ? own.id : null;
}

export function focusedTileSessionId(state) {
  const t = findTile(state.tileTree, state.focusedTile);
  return t ? t.sessionId : null;
}

function spineRowSig(row) {
  return [
    row.id, row.title, row.state, row.unseen ? 1 : 0, row.when, row.brief, row.briefLock ? 1 : 0,
    row.path, row.origin || "", row.detachedOwnerId || "", row.pane || "", row.saved ? 1 : 0,
  ].join("\0");
}

function spineListSig(list) {
  return (list || []).map(spineRowSig).join("\n");
}

export function ownersSig(list) {
  return (list || []).map((o) => [
    o.id, o.name, o.session_state || "", o.unseen ? 1 : 0, o.wantsToTalk ? 1 : 0, o.updated || 0, o.ownReason || "", o.waitingCount || 0,
    o.avatar?.shape || "", o.avatar?.color || "", o.avatar?.tone || "",
    o.pendingReports?.count, o.pendingReports?.due_at,
    o.savedChildrenCount ?? "", o.lastChildUpdated || 0,
    (o.children || []).map((c) => c.id + c.state + (c.unseen ? 1 : 0) + (c.background ? "b" : "") + (c.brief || "")).join(","),
  ].join("\0")).join("\n");
}

const sameOwners = sameBy(ownersSig);
const sameInbox = sameBy(inboxSig);
const sameSpineList = sameBy(spineListSig);

function desktopChromeEqual(a, b) {
  return a.activeId === b.activeId
    && a.sidebarMode === b.sidebarMode
    && a.activeOwnerId === b.activeOwnerId
    && a.ownersHealth?.status === b.ownersHealth?.status
    && a.ownersHealth?.error === b.ownersHealth?.error
    && a.ownersHealth?.retrying === b.ownersHealth?.retrying
    && sameOwners(a.owners, b.owners)
    && a.groupByProject === b.groupByProject
    && a.drawerCollapsed === b.drawerCollapsed
    && a.collapsedSections === b.collapsedSections
    && a.soundEnabled === b.soundEnabled
    && a.inboxOpen === b.inboxOpen // wake-on-event
    && a.inboxPending === b.inboxPending // wake-on-event
    && sameInbox(a.inbox, b.inbox) // wake-on-event
    && inboxHealthSig(a.inboxHealth) === inboxHealthSig(b.inboxHealth) // wake-on-event
    && sameSpineList(a.active, b.active)
    && sameSpineList(a.saved, b.saved);
}

// What the whole roster contributes to the sidebar. It reads every session,
// so it is recomputed only when a roster, the owners, the calls asking to
// talk, the events, the grid's panes or the wall-clock bucket (the rows print
// ages) change; a stream token changes none of them.
const desktopRoster = memoRefs((roster, paneTree, ownersList, callList, events, items, savedByOwner) => {
  const { active, saved } = spineSessions(roster, paneTree ? paneBadges(paneTree) : undefined);
  // The owners, joined with their children out of the roster this same
  // snapshot holds: one projection, so the dossier, the list and the inbox's
  // "send to the owner" destination can never disagree about which session
  // is waiting.
  const owners = ownerRows(ownersList, roster, undefined, wantsToTalkIds(callList), waitingByOwner(items, roster, ownersList), savedByOwner);
  const inbox = inboxCards(roster, events, owners); // wake-on-event
  return { active, saved, owners, inbox, inboxPending: inboxPendingCount(inbox) };
});

// selectDesktopChrome — roster the sidebar actually paints. Streaming text,
// tokens and messages are not on a row, so a token on any session returns the
// previous object (Object.is) and DesktopShell does not re-render.
export function selectDesktopChrome(state) {
  const inGrid = state.view === "grid";
  const savedByOwner = !state.savedSessionsLoaded ? state.savedCounts?.byOwner : null;
  const missingSessions = !state.savedSessionsLoaded ? state.missingSessions : null;
  const { active, saved, owners, inbox, inboxPending } = desktopRoster(
    rosterSessions(state.sessions), inGrid ? state.tileTree : null, ownersSlice(state).list, state.callRequests?.list, state.events, forYouSlice(state).items, savedByOwner, missingSessions, clockBucket(),
  );
  const next = {
    active,
    saved,
    inbox,
    // Whether that list can be believed. It travels WITH the list: a chrome
    // holding the rows but not their truthfulness is exactly what let the
    // surface say "Nothing waiting." after a load that never succeeded.
    inboxHealth: inboxHealth(state), // wake-on-event
    inboxOpen: !!state.inboxOpen, // wake-on-event
    // The count the foot's door shows. It travels with the list for the same
    // reason the health does: a chrome that held the rows but not their count
    // would make the door and the list disagree.
    inboxPending, // wake-on-event
    activeId: inGrid ? focusedTileSessionId(state) : focusedSessionId(state),
    owners,
    ownersHealth: ownersHealth(state),
    // Which owner's conversation is in the pane, so its row is marked.
    activeOwnerId: activeOwnerIdOf(state),
    sidebarMode: state.sidebarMode || (state.groupByProject ? "project" : "recent"),
    groupByProject: !!state.groupByProject,
    // The folder accordion is one persisted preference, not one per surface:
    // collapsing a folder on the phone and finding it open on the desktop was
    // the same list disagreeing with itself.
    drawerCollapsed: state.drawerCollapsed,
    // The Recent list's own accordion, beside the folder one.
    collapsedSections: state.collapsedSections,
    soundEnabled: !!state.soundEnabled,
  };
  const prev = selectDesktopChrome._prev;
  if (prev && desktopChromeEqual(prev, next)) return prev;
  selectDesktopChrome._prev = next;
  return next;
}

export function __resetDesktopChromeForTests() {
  selectDesktopChrome._prev = null;
  lastDesktopSavedRows = null;
  savedSpineRowCache = new WeakMap();
  desktopRoster.reset();
}
