import { idleWithBackgroundJobs, sessionDisplayDotState, sessionTitle, waitsForYou, waitingItems } from "./util/format.js";
import { sessionRowReason } from "../layout/Sidebar/sessions.js";

// owners-model — the only logic the Owners surface needs, kept out of the
// components so it can be tested and so it can move to data/ unchanged when
// the surface leaves the catalogue.
//
// An owner is the project's standing agent: it keeps the book, starts the
// ordinary sessions of its codebase ("children") and reads their reports
// (pkg/owner/owner.go:1-13, pkg/serve/reports.go:310-383). Two things have to
// be derivable from a roster for the list and the panel to exist:
//
//   1. how the children are split into the four groups the owner reads
//   2. what a single owner row says about them, in one line

// The four groups, in the order they are read: what stops until you act, what
// finished while you were away, what is still moving, what is parked. Same
// order of urgency the session list already uses (Needs attention → Active →
// Saved), so the vocabulary does not fork.
export const CHILD_GROUPS = [
  { key: "waiting", label: "Waiting on you", attn: true },
  { key: "unread", label: "Finished, unread" },
  { key: "working", label: "Working" },
  { key: "idle", label: "Idle" },
];

// childGroup — which group one child belongs to. The precedence matters: a
// session that needs a permission AND has an unread result is still, first,
// something that has stopped. Reading it does not unblock it. Likewise a
// session that still runs is working even with an unread result; its dot keeps
// saying unseen. `state` is the display dot, so the real run state is `running`.
export function childGroup(child) {
  const state = child?.state || "idle";
  if (waitsOnYou(state)) return "waiting";
  if ((child?.running ?? state === "running") || child?.background) return "working";
  if (child?.unseen) return "unread";
  return "idle";
}

// waitsOnYou — the one test for "this session has stopped until the owner
// answers". Shared by the owner row and the LiveBar tally, so the two places
// that speak the state language cannot disagree about what waits.
export function waitsOnYou(state) {
  return state === "permission" || state === "error";
}

// groupChildren returns the non-empty groups, in CHILD_GROUPS order. Empty
// groups are dropped rather than drawn with a zero: a heading over nothing is
// furniture, which is the same rule the inbox's empty state follows.
export function groupChildren(children = []) {
  const buckets = new Map(CHILD_GROUPS.map((g) => [g.key, []]));
  for (const child of children) buckets.get(childGroup(child)).push(child);
  return CHILD_GROUPS
    .map((g) => ({ ...g, children: buckets.get(g.key) }))
    .filter((g) => g.children.length > 0);
}

// childrenSummary — the counts the owner surfaces need. "Waiting" is the
// subset that has stopped until someone answers, which is the only number that
// should ever pull the eye.
export function childrenSummary(children = []) {
  const live = children.filter((c) => (c.state || "idle") !== "saved");
  const waiting = children.filter((c) => childGroup(c) === "waiting");
  const unread = children.filter((c) => childGroup(c) === "unread");
  // Working counts every child that runs, read or not: an unseen result on a
  // running session does not stop it moving. `state` is the display dot, which
  // folds running+unseen into "unseen", so the row carries `running` apart.
  // A child idle with live background jobs counts too: the LiveBar tally lists it.
  const working = children.filter((c) => childGroup(c) === "working");
  const locked = waiting.filter((c) => c.lock);
  const failed = waiting.filter((c) => c.state === "error");
  return {
    locked: locked.length,
    failed: failed.length,
    live: live.length,
    working: working.length,
    waiting: waiting.length,
    unread: unread.length,
    // The reason line is coloured by what it says, exactly as the session row
    // does it (SessionRow.css `.zl-row-brief.tone-*`): yellow only when
    // something has stopped, mauve for a result nobody has read.
    tone: waiting.length > 0 ? "yellow" : unread.length > 0 ? "mauve" : "neutral",
  };
}

// ownerRowState maps the owner's CONVERSATION to the dot the list already
// speaks. The API sends session_state (pkg/serve/owners.go:37-44); an owner
// with no session yet has none, and a saved one is drawn like any parked
// session — that is, not drawn (SessionRow.css `.zl-dot.is-saved`).
export function ownerRowState(owner) {
  const state = owner?.session_state || "";
  if (state === "running" || state === "permission" || state === "error") return state;
  if (state === "saved") return "saved";
  return "idle";
}

/* ── What an owner's row says ─────────────────────────────────────────────

   Four things an owner can be, and they are NOT the four a session can be:
     idle    — standing by. Its line says what its children are doing, and
               says nothing when none of them work or wait (see ownerLine).
     working — it is doing something of its own (reading reports, writing the
               book). Blue, the product's running colour.
     asks    — its own conversation stopped on a question or an error. Amber.
     unread  — it wrote something nobody has read. Mauve, which is what mauve
               already means here (SessionRow.css `.zl-dot.is-unseen`).

   Children that have stopped are a SEPARATE clause on the same line, always
   amber, because they are about different conversations: an owner can be idle
   while two of its sessions are blocked, and merging the two into one badge
   loses which one you have to go and unblock. */

// `saved` is last and is NOT an alarm: a parked owner asks for nothing, the
// same thing the saved session dot says by not being drawn.
export const OWNER_URGENCY = { asks: 0, unread: 1, working: 2, idle: 3, saved: 4 };

// The dot vocabulary is the session list's, so one column never speaks two
// languages about the same colour.
const OWNER_DOT = { asks: "permission", unread: "unseen", working: "running", idle: "idle", saved: "saved" };

// ownerState narrows the owner's conversation to the four words its row uses.
// `unseen` travels on the owner row (see ownerRows below): the owner's own
// session is hidden from GET /api/sessions, so it is only known once that
// conversation has been loaded — absent, the row simply does not claim it.
export function ownerState(owner) {
  const state = ownerRowState(owner);
  if (state === "permission" || state === "error") return "asks";
  if (state === "saved") return "saved";
  if (owner?.unseen) return "unread";
  if (state === "running") return "working";
  return "idle";
}

export function ownerDotState(owner) {
  return OWNER_DOT[ownerState(owner)];
}

// ownerLine — the second line of an owner row, as PIECES rather than a string:
// the state clause takes the state's colour and the waiting clause is always
// amber, so a working owner with two blocked children reads as one blue fact
// and one amber fact instead of one line in a compromise colour.
//
// An idle owner's line is its children's state said in words, never one mark
// per session (decisions/lenguaje-de-estado.md): "4 working" in blue when any
// run and "N waiting on you" in amber beside or instead of it. When nothing
// works or waits there is no lead at all (`lead` is null) and the row is the
// name alone: a count of stopped sessions ("6 live", "6 idle") is a number
// that asks nothing, and the owner decided the row should not spend a line on
// it. The owner's dot keeps speaking only about the owner. `stated` marks
// a lead that is the owner's own sentence, which is what sends the waiting
// clause down to the third line (OwnerRow.jsx).
export function ownerLine(owner) {
  const state = ownerState(owner);
  const summary = childrenSummary(owner?.children || []);
  // The owner's own reason, when its conversation is in the store: "Needs your
  // answer" rather than a bare "Asks you", so the row can be decided from.
  const own = owner?.ownReason || "";
  const lead =
    // A request to talk is the owner asking for you now; amber like every
    // "waiting on you", and said before what its conversation is doing.
    owner?.wantsToTalk && state !== "asks" ? { tone: "yellow", text: "wants to talk" }
    : state === "asks" ? { tone: "yellow", text: own || "Asks you" }
      : state === "working" ? { tone: "blue", text: own || "Working…" }
        : state === "unread" ? { tone: "mauve", text: own || "Wrote to you · not read yet" }
          // A parked owner does not count sessions it is no longer watching
          // ("6 live" under shut eyes is two claims at once), and says nothing
          // either: stopped reads as the bare name everywhere
          // (decisions/lenguaje-de-estado.md), and its shut eyes already say it.
          : state === "saved" ? null
            : summary.working > 0 ? { tone: "blue", text: `${summary.working} working` }
              : null;
  const stated = state === "asks" || state === "working" || state === "unread" || !!owner?.wantsToTalk;
  // Everything that waits is a password: say so, it is what blocks them.
  const tail = summary.waiting === 0 ? ""
    : summary.locked === summary.waiting ? `${summary.locked} needs a password`
      : `${summary.waiting} waiting on you`;
  return { lead, tail, stated };
}

// ownerSignal — the ONE clause a sidebar owner row says, with its tone. The
// same facts as ownerLine, but picked by priority instead of listed, so every
// row has a single line 2 and a single dot colour: waiting on you (amber) >
// unread (mauve) > working (blue) > nothing. Null means the row is the bare
// name (decisions/lenguaje-de-estado.md): an owner whose sessions all stopped
// asks nothing and says nothing.
export function ownerSignal(owner) {
  const state = ownerState(owner);
  const summary = childrenSummary(owner?.children || []);
  const total = owner?.waitingCount || 0;
  // More than one thing across its team: the number For you and the owner's
  // own bar give. One alone still says which.
  // A session with an error is beside that number, in its own word.
  const failed = summary.failed > 0 ? ` · ${summary.failed} stopped` : "";
  if (total > 1 && summary.locked !== total) return { text: `${total} need you${failed}`, tone: "yellow" };
  if (state === "asks") return { text: owner?.ownReason || "Asks you", tone: "yellow" };
  if (owner?.wantsToTalk) return { text: "wants to talk", tone: "yellow" };
  if (summary.waiting > 0) {
    const n = summary.waiting - summary.failed;
    if (n === 0) return { text: failed.slice(3), tone: "yellow" };
    if (summary.locked === n) return { text: n === 1 ? "1 needs a password" : `${n} need a password`, tone: "yellow" };
    return { text: `${n === 1 ? "1 needs you" : `${n} need you`}${failed}`, tone: "yellow" };
  }
  if (state === "unread") return { text: "Finished · unread", tone: "mauve" };
  // Same count as ownerLine's "N working": running children plus idle ones
  // with background jobs. A parked owner is not watching any of them.
  const working = state !== "saved" && summary.working > 0 ? `${summary.working} working` : "";
  // An incoming batch is not a running turn. Keep any working headcount,
  // but never compete with a question, unread result or the owner's own run.
  if (state !== "working" && owner?.pendingReports?.count > 0) {
    return { text: working, tone: working ? "blue" : "neutral", reports: owner.pendingReports };
  }
  if (working) return { text: working, tone: "blue" };
  if (state === "working") return { text: "Working", tone: "blue" };
  return null;
}

// worstOwnerState — what a COLLAPSED Owners heading shows beside its count.
// The most urgent of what it is hiding, and nothing else: a collapsed section
// has one line to say "there is something in here", and a second mark would
// make it a summary of the list you asked not to see.
export function worstOwnerState(owners = []) {
  let worst = null;
  for (const owner of owners) {
    const state = ownerState(owner);
    const waiting = childrenSummary(owner.children || []).waiting > 0;
    const urgent = waiting && OWNER_URGENCY[state] > OWNER_URGENCY.asks ? "asks" : state;
    if (!worst || OWNER_URGENCY[urgent] < OWNER_URGENCY[worst]) worst = urgent;
  }
  return worst && worst !== "idle" ? OWNER_DOT[worst] : null;
}

// ownersWaiting — how many owners want something from you, for the door's
// badge. An owner wants you when its own conversation asked, or when one of
// its children has stopped: both land on the same person.
export function ownersWaiting(owners = []) {
  return owners.filter((o) => {
    const state = ownerRowState(o);
    if (state === "permission" || state === "error") return true;
    return childrenSummary(o.children || []).waiting > 0;
  }).length;
}

// waitingChildren — the few children an owner row can afford to show under
// itself, so the Owners MODE can be used for triage without opening a dossier.
// Only what has stopped is offered: a running session under an owner row would
// be the session list printed a second time, and the mode exists beside that
// list rather than instead of it. Capped, because the row must stay a row.
export function waitingChildren(owner, max = 3) {
  return (owner?.children || []).filter((c) => childGroup(c) === "waiting").slice(0, max);
}

// bookTree — the book as it is read, not as it is stored. PROJECT.md is the
// index and always first (pkg/owner/owner.go:46, the only file injected into a
// child's prompt); the rest are grouped by their directory so decisions/ and
// areas/ read as the sections the template promises (owner.go:311-315).
//
// Loose files come BEFORE the directories and carry no heading: a headed
// section followed by headless rows makes those rows look like the tail of
// the section above, which is what people.md did under "DECISIONS/".
export function bookTree(files = []) {
  const index = files.filter((f) => f.path === "PROJECT.md");
  const rest = files.filter((f) => f.path !== "PROJECT.md");
  const sections = [];
  for (const file of rest) {
    const slash = file.path.indexOf("/");
    const dir = slash === -1 ? "" : file.path.slice(0, slash);
    let section = sections.find((s) => s.dir === dir);
    if (!section) {
      section = { dir, label: dir ? `${dir}/` : "", files: [] };
      sections.push(section);
    }
    section.files.push(file);
  }
  sections.sort((a, b) => (a.dir === "" ? -1 : b.dir === "" ? 1 : 0));
  return { index, sections };
}


/* ── The owner rows, from the store ───────────────────────────────────────

   The selector that turns the roster the app already holds into the rows both
   the list and the dossier draw. The children of an owner are the sessions
   whose `ownerId` matches — the backend resolves that, because it needs
   core.CodebaseKey — and everything ABOUT a child (its dot, its reason line,
   its age) comes from the very projection the session list uses, so the two
   surfaces can never disagree about which session is waiting. */

// ownerChildRow is one child in the owner's surfaces, in the SessionRow shape.
export function ownerChildRow(sess, now = Date.now()) {
  const reason = sessionRowReason(sess, now);
  return {
    id: sess.id,
    title: sessionTitle(sess),
    state: sessionDisplayDotState(sess),
    running: sess.state === "running",
    background: idleWithBackgroundJobs(sess),
    unseen: !!sess.unseen,
    when: relAge(sess.updated, now),
    brief: reason?.text || "",
    briefTone: reason?.tone || "",
    lock: !!reason?.lock,
    updated: sess.updated || 0,
  };
}

function relAge(updated, now) {
  if (!updated) return "";
  const min = Math.floor((now - updated) / 60000);
  if (min < 1) return "now";
  if (min < 60) return `${min}m`;
  const h = Math.floor(min / 60);
  if (h < 24) return `${h}h`;
  return `${Math.floor(h / 24)}d`;
}

// ownWaiting — what the owner's own conversation waits for. Until it is in the
// store, the owners list says it.
function ownWaiting(own, mine) {
  return mine ? waitingItems(mine) : (own.open_question_ids?.length || 0) + (own.session_state === "permission" ? 1 : 0);
}

// ownerRows joins the owners with their children. Sorted by name, which is how
// the list is scanned: one owner per project, so the name identifies it.
//
// The owner's OWN conversation is picked out of the same roster when it is
// there: it is hidden from GET /api/sessions and only loaded once you open it
// (data/owners.js loadOwnerSessions). Its live state, unseen flag and reason
// win over the GET /api/owners snapshot, which is only a fallback before that
// conversation has been loaded.
export function ownerRows(owners = [], sessions = {}, now = Date.now(), wantsToTalk = null) {
  const byOwner = new Map();
  const childrenWaiting = new Map();
  for (const sess of Object.values(sessions || {})) {
    if ((sess?.kind || "") === "owner") {
      continue;
    }
    if (!sess?.ownerId) continue;
    if (!byOwner.has(sess.ownerId)) byOwner.set(sess.ownerId, []);
    byOwner.get(sess.ownerId).push(ownerChildRow(sess, now));
    childrenWaiting.set(sess.ownerId, (childrenWaiting.get(sess.ownerId) || 0) + waitingItems(sess));
  }
  for (const list of byOwner.values()) list.sort((a, b) => b.updated - a.updated);
  return owners.map((own) => {
    const mine = own.session_id ? sessions?.[own.session_id] : null;
    // The reason of the owner's OWN conversation, read with the kind stripped:
    // attentionKind refuses an owner on purpose — that is what keeps it out of
    // Needs attention — but the sentence it produces is exactly what this row
    // paints instead. Same projection as a session row, one place, so the two
    // can never describe the same stopped conversation differently.
    const state = mine?.state || own.session_state;
    // A turn can fail after leaving a question open. A loaded prompt has
    // its own reason; a roster-only question uses the row's "Asks you".
    const waiting = waitsForYou(mine);
    const asks = waiting || own.open_question_ids?.length > 0;
    let reason = mine ? sessionRowReason({ ...mine, kind: "" }, now) : null;
    if (state === "error" && !waiting) {
      reason = asks ? null : sessionRowReason({ state }, now);
    }
    return {
      ...own,
      pendingReports: mine ? mine.pendingReports : own.pending_reports,
      session_state: asks ? "permission" : state,
      children: byOwner.get(own.id) || [],
      unseen: mine ? !!mine.unseen : !!own.unseen,
      waitingCount: ownWaiting(own, mine) + (childrenWaiting.get(own.id) || 0),
      ownReason: reason?.text || "",
      updated: mine?.updated || 0,
      // A live request to talk (data/call-requests-model.js wantsToTalkIds).
      wantsToTalk: !!wantsToTalk?.has(own.id),
    };
  });
}

/* ── The closed owners ────────────────────────────────────────────────────

   "Closed" is what it is for a session: the conversation is not loaded. Those
   owners leave the column for one grouped row. After a restart every owner is
   closed until it is opened or woken by a report or an event. */

// An owner nobody has touched for a week and that asks for nothing leaves the
// column for a "Dormant" row of its own, apart from the closed ones: it is
// loaded, just quiet. It comes back by itself the moment anything about it
// needs a glance — a question, an unread result, work in motion, a call.
export const DORMANT_AFTER_MS = 7 * 24 * 60 * 60 * 1000;

export function isDormantOwner(owner, now = Date.now()) {
  if (ownerState(owner) !== "idle" || owner.wantsToTalk || owner.pendingReports?.count > 0) return false;
  const summary = childrenSummary(owner.children || []);
  if (summary.waiting + summary.unread + summary.working > 0) return false;
  const last = Math.max(owner.updated || 0, ...(owner.children || []).map((c) => c.updated || 0));
  // No timestamp at all means nothing is known about it: it stays visible.
  return last > 0 && now - last > DORMANT_AFTER_MS;
}

export function splitOwners(owners = [], now = Date.now()) {
  const top = [];
  const closed = [];
  const dormant = [];
  for (const owner of owners) {
    if (owner.session_state === "saved") closed.push(owner);
    else if (isDormantOwner(owner, now)) dormant.push(owner);
    else top.push(owner);
  }
  return { top, closed, dormant };
}

// ownerOfSession finds the owner row a session belongs to, for the chip.
export function ownerOfSession(owners = [], sess) {
  if (!sess?.ownerId) return null;
  return owners.find((o) => o.id === sess.ownerId) || null;
}

// ── Can write to (tasks and direct messages) ─────────────────────────────────────────────────────
// An owner's one-way permission to send tasks to others (owner.json
// `can_send_tasks_to`, owner ids). An id the roster no longer knows is left
// out: deleting an owner removes it from every list on the server.

export function sendTargets(owner, owners = [], ids = owner?.can_send_tasks_to || []) {
  const byId = new Map((owners || []).map((o) => [o?.id, o]));
  const seen = new Set();
  const out = [];
  for (const id of ids || []) {
    if (seen.has(id) || id === owner?.id || !byId.has(id)) continue;
    seen.add(id);
    out.push(byId.get(id));
  }
  return out;
}

// sendCandidates — who "+ Add" offers: every other owner not already there.
export function sendCandidates(owner, owners = [], ids = []) {
  const taken = new Set(ids || []);
  return (owners || [])
    .filter((o) => o?.id && o.id !== owner?.id && !taken.has(o.id))
    .sort((a, b) => String(a.name || "").localeCompare(String(b.name || "")));
}

export function sameSendTargets(a = [], b = []) {
  const x = [...new Set(a || [])].sort();
  const y = [...new Set(b || [])].sort();
  return x.length === y.length && x.every((id, i) => id === y[i]);
}

// ownerEditBody — Edit owner's PATCH. The permission list travels only when
// it changed: omitted means unchanged, so an older server never sees it.
export function ownerEditBody(owner, { name, avatar, sendTo }) {
  const body = { name, avatar };
  if (sendTo && !sameSendTargets(sendTo, owner?.can_send_tasks_to || [])) body.can_send_tasks_to = [...new Set(sendTo)];
  return body;
}

// overviewFilterCounts — counts powering the filterable pills in OwnerOverview.
// `idle` folds both unread-finished and idle sessions into the secondary
// "Idle & finished" bucket so active work (waiting + running) stays prominent.
export function overviewFilterCounts(children = []) {
  const list = Array.isArray(children) ? children : [];
  let waiting = 0;
  let working = 0;
  let unread = 0;
  let idle = 0;
  for (const child of list) {
    const g = childGroup(child);
    if (g === "waiting") waiting += 1;
    else if (g === "working") working += 1;
    else if (g === "unread") unread += 1;
    else idle += 1;
  }
  return {
    all: list.length,
    waiting,
    working,
    unread,
    idle: unread + idle,
  };
}

// resolveOverviewFilter falls back to "all" when the selected filter bucket
// empties live (e.g. the last waiting session finishes), avoiding a blank view.
export function resolveOverviewFilter(filter, counts) {
  if (!filter || filter === "all") return "all";
  return (counts?.[filter] || 0) > 0 ? filter : "all";
}

// filterOverviewChildren — splits an owner's children into the active groups
// (waiting, working) and the collapsible idle/finished bucket for Overview.
export function filterOverviewChildren(children = [], filter = "all") {
  const groups = groupChildren(children);
  const waiting = groups.find((g) => g.key === "waiting") || null;
  const working = groups.find((g) => g.key === "working") || null;
  const unread = groups.find((g) => g.key === "unread")?.children || [];
  const parked = groups.find((g) => g.key === "idle")?.children || [];
  const idleChildren = [...unread, ...parked];

  return {
    waiting: (filter === "all" || filter === "waiting") ? waiting : null,
    working: (filter === "all" || filter === "working") ? working : null,
    idleChildren: (filter === "all" || filter === "idle") ? idleChildren : [],
    unreadCount: unread.length,
    hasActive: !!(waiting || working),
  };
}

// backFromFile — what ‹ All files does from an open file: with unsaved edits
// the first tap asks ("ask"), the next one leaves; without them it just leaves.
export function backFromFile(dirty, armed) {
  return dirty && !armed ? 'ask' : 'leave';
}
