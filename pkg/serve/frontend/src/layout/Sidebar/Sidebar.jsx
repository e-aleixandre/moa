import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { Check, ChevronDown } from "lucide-preact";
import { useFlip } from "../../hooks/useFlip.js";
import { useLongPress } from "../../hooks/useLongPress.js";
import { useStore } from "../../hooks/useStore.js";
import { voiceCallSupported } from "../../data/voice-call-session.js";
import { InboxView } from "../../components/InboxView/InboxView.jsx";
import { SessionCardMenu, cardMenuActions } from "../../components/SessionCardMenu/SessionCardMenu.jsx";
import { Sheet } from "../../components/Sheet/Sheet.jsx";
import { SessionRow, Dot } from "../../components/SessionRow/SessionRow.jsx";
import { paletteShortcut } from "../../data/util/shortcut.js";
import {
  attentionKind,
  groupProjectSessions,
  hiddenProjectSavedCount,
  partitionByAttention,
  previewSavedSessions,
  projectCollapsed,
  sectionCollapsed,
  visibleProjectSessions,
} from "../../data/util/project-sessions.js";
import { projectName } from "../../data/util/format.js";
import { ownerState, splitOwners, worstOwnerState } from "../../data/owners-model.js";
import { OwnerAvatarFor } from "../../components/Owners/OwnerAvatar.jsx";
import { OwnerRow, SectionHead } from "../../components/Owners/OwnerRow.jsx";
import { TasksGlyph } from "../../components/Tasks/TasksGlyph.jsx";
import { attentionLabel, useProviderStatus } from "../../data/providers.js";
import { forYouCount, toggleForYouView, unreadNewsCount } from "../../data/for-you.js";
import { ForYouDoor } from "../../components/ForYou/ForYouDoor.jsx";
import "./Sidebar.css";

// Sidebar — the other sessions. Markup and CSS are the catalogue's
// (catalog/zones-lab.jsx `Sidebar` / `SessionList` / `Monogram`, zones-lab.css
// the `.zl-side-head` / `.zl-list` / `.zl-side-add` / `.zl-side-foot` block),
// MOVED here rather than imitated: the classes travelled with the rules, so
// the column IS the accepted design instead of a translation of it. The
// catalogue imports this component now, which is what makes one definition
// rather than two.
//
// What is NOT the catalogue's is everything the prototype never had, grafted
// on top: the real roster, search that FILTERS, ⌘K that JUMPS, the inbox
// taking over the list, session lifecycle menus, the saved-tail cap, and the
// folder accordion. The densities differ in presentation only: 272px docked
// on the desktop, a 300px sheet on the phone (the chassis is SessionDrawer);
// the ⌘K keycap only where there is a keyboard.
//
// Four pieces, top to bottom:
//   1. head  — the wordmark, search and New, one row of 44px (40 docked) icons
//   2. doors — For you · Events · Tasks, equal chips with their counts
//   3. list  — the groups and their rows (or the inbox, on the desktop)
//   4. foot  — Settings and the short version: the things about the APP

// The two ORDERS the sessions can take. The switch (OrderSwitch, on the Active
// heading) says how the list is SORTED, and nothing else: the project owners are a SECTION of that list
// (docs/owners.md), because an owner is not an ordering of your sessions and
// making it the third stop here asked one control to answer two questions.
const ORDERS = [
  ["recent", "Recent", "Sort by recent", ByRecentIcon],
  ["project", "By project", "Group by project", ByProjectIcon],
];

const ATTENTION_RANK = { permission: 0, error: 1, unseen: 2 };

function PlusIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M8 3.5v9M3.5 8h9" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" />
    </svg>
  );
}

function SearchIcon() {
  return (
    <svg class="zl-search-ico" viewBox="0 0 16 16" aria-hidden="true">
      <circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.6" />
      <path d="M10.5 10.5L14 14" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
    </svg>
  );
}

function InboxIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M9 1.8 3.5 9h3.7L6.6 14.2 12.5 7H8.7z" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round" />
    </svg>
  );
}

function GearIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      {/* Eight teeth, generated rather than drawn by hand: the first attempt
          chained arcs by eye and they did not meet at the bottom. These are
          two radii and one angle stepped eight times, so every tooth is the
          same tooth and the outline closes. */}
      <circle cx="8" cy="8" r="2.6" fill="none" stroke="currentColor" stroke-width="1.5" />
      <path d="M7.01 1.07 L8.99 1.07 L9.33 2.82 L10.72 3.40 L12.20 2.40 L13.60 3.80 L12.60 5.28 L13.18 6.67 L14.93 7.01 L14.93 8.99 L13.18 9.33 L12.60 10.72 L13.60 12.20 L12.20 13.60 L10.72 12.60 L9.33 13.18 L8.99 14.93 L7.01 14.93 L6.67 13.18 L5.28 12.60 L3.80 13.60 L2.40 12.20 L3.40 10.72 L2.82 9.33 L1.07 8.99 L1.07 7.01 L2.82 6.67 L3.40 5.28 L2.40 3.80 L3.80 2.40 L5.28 3.40 L6.67 2.82 Z" fill="none" stroke="currentColor" stroke-width="1.3" stroke-linejoin="round" />
    </svg>
  );
}

/* The two ways the list can be arranged. A clock for time, stacked folders
   for grouping -- the distinction has to survive at 14px with no label. */
function ByRecentIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <circle cx="8" cy="8" r="5.6" fill="none" stroke="currentColor" stroke-width="1.5" />
      <path d="M8 4.7V8l2.2 1.5" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

function ByProjectIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M1.9 5.1V3.4a.9.9 0 0 1 .9-.9h2.4l1.2 1.4h4.7a.9.9 0 0 1 .9.9v.3" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" />
      <rect x="1.9" y="6.2" width="12.2" height="7.3" rx="1" fill="none" stroke="currentColor" stroke-width="1.4" />
      <path d="M4.6 9.1h6.8M4.6 11.2h4.3" fill="none" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" />
    </svg>
  );
}

function ChevronIcon() {
  return (
    <svg class="zl-proj-chev" viewBox="0 0 16 16" aria-hidden="true">
      <path d="M6 3.5L10.5 8 6 12.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

// updateAvailable — the build this server runs has a newer release. The
// version itself lives in Settings (About); the foot only carries the hint.
export function updateAvailable(version) {
  return !!(version?.update_available && version?.latest);
}

// shortVersion — the leading semver of the running build ("v0.49.0" out of
// "v0.49.0-19-gfc45cedc"). The foot has one mono line for it; the full string
// lives in Settings › About and in this line's tooltip.
export function shortVersion(version) {
  const m = /^v?(\d+\.\d+\.\d+)/.exec(version?.current || "");
  return m ? `v${m[1]}` : "";
}

// SidebarDoors — the three places that are not a session, as equal chips under
// the head: For you, Events, Tasks. They used to be a row at the top of the
// list and two buttons in the foot; together they are one strip you can reach
// without scrolling, also when the inbox has taken the list.
//
// Counts are small badges on the chip's corner. For you and Events are amber
// ("waiting on you"); Tasks is grey: a request from an agent is not an alarm.
//
// wake-on-event: Events appears once anything has ever arrived — a permanent
// icon for someone with no hooks configured would be chrome that never does
// anything. It also appears when the inbox could NOT be read: with no list
// there is no way to know that nothing arrived, and hiding the door would hide
// the failure too. Tasks is always there (notes are yours to write even when
// no agent asked for anything).
export function SidebarDoors({
  forYou = {},
  inboxVisible = false, inboxOpen = false, inboxCount = 0, onInbox,
  tasksCount = 0, tasksOpen = false, onTasks,
  phone = false,
}) {
  return (
    <nav class="zl-doors" aria-label="Places">
      <ForYouDoor n={forYou.n} news={forYou.news} on={forYou.on} phone={phone} onOpen={forYou.onOpen} />
      {inboxVisible && (
        <button
          type="button"
          class={`zl-inbox${inboxOpen ? " is-on" : ""}`}
          aria-pressed={inboxOpen}
          aria-label={inboxCount > 0 ? `Events, ${inboxCount} waiting` : "Events"}
          onClick={onInbox}
        >
          <InboxIcon />
          Events
          {inboxCount > 0 && <span class="zl-inbox-n zl-data">{inboxCount > 9 ? "9+" : inboxCount}</span>}
        </button>
      )}
      {onTasks && (
        <button
          type="button"
          class={`zl-inbox tk-door${tasksOpen ? " is-on" : ""}`}
          aria-pressed={tasksOpen}
          aria-label={tasksCount > 0 ? `Tasks, ${tasksCount} request${tasksCount === 1 ? "" : "s"}` : "Tasks"}
          onClick={onTasks}
        >
          <TasksGlyph />
          Tasks
          {tasksCount > 0 && <span class="tk-door-n zl-data">{tasksCount > 99 ? "99+" : tasksCount}</span>}
        </button>
      )}
    </nav>
  );
}

// SidebarFoot — the foot is about the APP, not about a session: Settings on
// the left, the short version on the right. The full version string
// ("v0.42.0-19-gfc45cedc ↑ v0.44.0") broke onto three lines here once and
// pushed the doors aside; now it is the leading semver on one ellipsised mono
// line, the rest in Settings › About. The gear carries a dot when there is an
// update, and says so in its name, not only in colour.
export function SidebarFoot({ version = null, onSettings, providerAttention = 0 }) {
  const update = updateAvailable(version);
  // Two separate reasons to open Settings, each said in words: a provider
  // that needs the owner (red) and a newer release (the yellow dot).
  const reasons = [
    providerAttention > 0 ? attentionLabel(providerAttention) : "",
    update ? `update available: ${version.latest}` : "",
  ].filter(Boolean);
  const gearLabel = reasons.length ? `Settings, ${reasons.join(", ")}` : "Settings";
  const short = shortVersion(version);
  return (
    <div class="zl-side-foot">
      <button
        type="button"
        class={`zl-gear${update ? " has-update" : ""}${providerAttention > 0 ? " has-attn" : ""}`}
        aria-label={gearLabel}
        title={gearLabel}
        onClick={onSettings}
      >
        <GearIcon />
        <span class="zl-gear-word">Settings</span>
        {update && <span class="tk-gear-dot" aria-hidden="true" />}
        {providerAttention > 0 && (
          <span class="zl-gear-attn zl-data" aria-hidden="true">{providerAttention > 9 ? "9+" : providerAttention}</span>
        )}
      </button>
      {short && <span class="zl-ver zl-data" title={version.current}>{short}</span>}
    </div>
  );
}

// OrderSwitch — how the list is ordered, as a small text button ("Recent ⌄")
// that opens two choices. It sits on the Active heading because that is the
// list it orders; in By project there is no such heading and it is a thin row
// of its own. Outside click and Escape close it, focus returns to the button.
function OrderSwitch({ mode, onMode }) {
  const [open, setOpen] = useState(false);
  const rootRef = useRef(null);
  const triggerRef = useRef(null);
  const menuRef = useRef(null);
  const current = ORDERS.find(([id]) => id === mode) || ORDERS[0];

  useEffect(() => {
    if (!open) return undefined;
    const outside = (e) => { if (!rootRef.current?.contains(e.target)) setOpen(false); };
    document.addEventListener("pointerdown", outside);
    // Focus lands on the chosen item so the arrow keys and Escape work.
    requestAnimationFrame(() => menuRef.current?.querySelector('[aria-checked="true"]')?.focus());
    return () => document.removeEventListener("pointerdown", outside);
  }, [open]);

  const onKeyDown = (e) => {
    if (e.key === "Escape") {
      // Stopped here: the phone drawer closes itself on Escape too.
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
      triggerRef.current?.focus();
      return;
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    e.preventDefault();
    const items = [...menuRef.current.querySelectorAll('[role="menuitemradio"]')];
    const at = items.indexOf(document.activeElement);
    items[(at + (e.key === "ArrowDown" ? 1 : -1) + items.length) % items.length]?.focus();
  };

  return (
    <span class="zl-order" ref={rootRef}>
      <button
        type="button"
        ref={triggerRef}
        class="zl-order-btn"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={`Session order: ${current[1]}`}
        onClick={() => setOpen(!open)}
      >
        {current[1]}
        <ChevronDown size={13} aria-hidden="true" />
      </button>
      {open && (
        <div class="zl-order-menu" role="menu" aria-label="Session order" ref={menuRef} onKeyDown={onKeyDown}>
          {ORDERS.map(([id, label, hint, Icon]) => (
            <button
              type="button"
              role="menuitemradio"
              aria-checked={id === mode}
              aria-label={hint}
              title={label}
              class="zl-order-item"
              key={id}
              onClick={() => { setOpen(false); if (id !== mode) onMode?.(id); }}
            >
              <Icon />
              {label}
              {id === mode && <Check size={15} class="zl-order-check" aria-hidden="true" />}
            </button>
          ))}
        </div>
      )}
    </span>
  );
}

// RowActionsSheet — what the phone's long press opens: the ⋯ menu's actions as
// a bottom sheet titled with the row. One sheet at a time is the Sheet
// component's own rule (decisions/hojas-en-movil.md). Delete keeps its two
// steps: the first tap only asks, the confirmed label deletes.
function RowActionsSheet({ target, open, onClose, handlers }) {
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  useEffect(() => { if (!open) setConfirmingDelete(false); }, [open]);
  if (!target) return null;
  const { owner, item } = target;
  const session = owner ? { id: item.id, saved: item.session_state === "saved" } : item;
  const actions = cardMenuActions({
    session,
    owner,
    onClose: owner ? () => handlers.onCloseOwner?.(item) : handlers.onCloseSession,
    onReopen: owner ? () => handlers.onOpenOwner?.(item) : handlers.onReopenSession,
    onDelete: handlers.onDeleteSession,
    onCall: owner && handlers.onCallOwner && item.session_id ? () => handlers.onCallOwner(item) : undefined,
    callState: owner ? handlers.ownerCall(item) : "",
    confirmingDelete,
    onAskDelete: () => setConfirmingDelete(true),
  });
  const run = (action) => {
    if (action.closeOnClick !== false) onClose();
    action.onClick();
  };
  return (
    <Sheet open={open} onClose={onClose} title={owner ? item.name : item.title} class="rs-sheet">
      <div class="rs-actions" role="menu">
        {actions.map(({ id, icon: Icon, label, danger, disabled, title }) => (
          <button
            type="button"
            role="menuitem"
            class={`rs-action${danger ? " is-danger" : ""}`}
            key={id}
            disabled={disabled}
            title={title}
            onClick={() => run(actions.find((a) => a.id === id))}
          >
            {Icon && <Icon size={18} aria-hidden="true" />}
            {label}
          </button>
        ))}
      </div>
    </Sheet>
  );
}

function sectionWorst(section) {
  const kinds = section.sessions.map(attentionKind).filter(Boolean);
  if (!kinds.length) return null;
  return kinds.sort((a, b) => ATTENTION_RANK[a] - ATTENTION_RANK[b])[0];
}

// The same ⋯ menu as a session row, on an owner: a closed owner is a saved one.
function OwnerMenu({ owner, onClose, onReopen, onCall, callState }) {
  return (
    <SessionCardMenu
      owner
      session={{ id: owner.id, saved: owner.session_state === "saved" }}
      onClose={() => onClose?.(owner)}
      onReopen={() => onReopen?.(owner)}
      onCall={onCall ? () => onCall(owner) : undefined}
      callState={callState}
      scrollContainerSelector=".zl-list"
    />
  );
}

function closedAge(updated) {
  if (!updated) return "";
  const min = Math.floor((Date.now() - updated) / 60000);
  if (min < 60) return min < 1 ? "now" : `${min}m`;
  const h = Math.floor(min / 60);
  return h < 24 ? `${h}h` : `${Math.floor(h / 24)}d`;
}

// One line for a folded group of owners: faces and how many. `label` is what
// they are ("closed" when parked, "dormant" when loaded but quiet for a week).
function ClosedOwnersHead({ closed, open, onToggle, phone, label = "closed", faceState = "saved" }) {
  return (
    <button
      type="button"
      class={`ofl-fold${open ? " is-open" : ""}${phone ? " is-phone" : ""}`}
      aria-expanded={open}
      aria-label={`${closed.length} ${label}`}
      onClick={onToggle}
    >
      <span class="ofl-stack" aria-hidden="true">
        {closed.slice(0, 3).map((o) => (
          <span class="ofl-stack-face" key={o.id}><OwnerAvatarFor owner={o} state={faceState === "saved" ? "saved" : ownerState(o)} size={phone ? 20 : 18} /></span>
        ))}
      </span>
      <span class="ofl-fold-label"><span class="ofl-fold-n">{closed.length}</span> {label}</span>
      <svg class="ofl-fold-chev" viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
        <path d="M6 3.5L10.5 8 6 12.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
      </svg>
    </button>
  );
}

function ClosedOwnerRow({ owner, phone, active, onOpen, onClose, press }) {
  const age = closedAge(owner.updated);
  return (
    <div class="zl-session is-menu ofl-omenu ofl-cslot" data-owner={owner.id} {...press}>
      <span class="zl-row-slot">
        <button
          type="button"
          class={`zl-row ofl-crow${active ? " is-current" : ""}`}
          onClick={() => onOpen?.(owner)}
          aria-current={active ? "true" : undefined}
          aria-label={`${owner.name}, project owner, closed`}
        >
          <OwnerAvatarFor owner={owner} state={ownerState(owner)} size={phone ? 24 : 20} />
          <span class="ofl-crow-name">{owner.name}</span>
          {age && <span class="ofl-crow-age zl-row-when zl-data">{age}</span>}
        </button>
      </span>
      {onClose && !phone && <OwnerMenu owner={owner} onClose={onClose} onReopen={onOpen} />}
    </div>
  );
}

export function Sidebar({
  density = "desktop",
  version = null,
  // The roster. ONE row shape for both densities (sessions.js / chrome.js both
  // emit it): id, title, state, when, brief, briefTone, path, cwd.
  active = [],
  saved = [],
  newResults = [],
  activeId,
  onSelectSession,
  onNewSession,
  // The palette. Desktop only — it is what the ⌘K keycap opens.
  onSearch,
  onSettings,
  onCloseSession,
  onReopenSession,
  onDeleteSession,
  // mode — how this column's sessions are ORDERED: "recent" or "project".
  // groupByProject is derived from it and kept as a prop because the grouping
  // code and the persisted preference both still speak it.
  mode = "recent",
  onMode,
  collapsedProjects = {},
  onToggleProject,
  // The Recent list's own accordion: Owners, Active and Saved fold away and
  // the choice is persisted, exactly as the folder one is. Needs attention is
  // not in it — it is a promotion, not a list you keep.
  collapsedSections = {},
  onToggleSection,
  // wake-on-event: on the desktop the inbox is the sidebar's OTHER list and
  // takes over the same slot, so an event arriving never pushes the sessions
  // down. On the phone it is a handoff: the caller closes this and opens the
  // inbox screen, so `inboxOpen` stays false and only `onInbox` is used.
  inbox = [],
  inboxHealth,
  inboxOpen = false,
  inboxCount = 0,
  inboxVisible = false,
  onInbox,
  onRetryInbox,
  onRouteEvent,
  onRouteEventOwner,
  onNewSessionForEvent,
  onDismissEvent,
  onDismissEventSource,
  // Tasks: the door beside Inbox. tasksCount is the open requests only.
  tasksCount = 0,
  tasksOpen = false,
  onTasks,
  // For you: the first row of the list. The phone's drawer passes its own
  // handler, which closes the drawer before the page opens.
  onForYou,
  // The owners. They are a SECTION of this list rather than a mode of the
  // column: above everything in Recent, and the first row of their group in By
  // project. The column supplies the head and the foot either way.
  owners = [],
  activeOwnerId = null,
  onOpenOwner,
  // The owner menu's Call: calls that owner (data/voice-call-session.js).
  onCallOwner,
  // Close on an owner's ⋯ (the session menu, same gesture). Reopening is
  // opening it.
  onCloseOwner,
  // Creating an owner is no longer a page of this column: the shells own the
  // modal (desktop) / bottom sheet (phone) and this is just its door.
  onNewOwner,
}) {
  const phone = density === "phone";
  const providerAttention = useProviderStatus().attentionCount;
  const groupByProject = mode === "project";
  const [expandedProjects, setExpandedProjects] = useState(() => new Set());
  const [showAllSaved, setShowAllSaved] = useState(false);
  const hasMenu = !!(onCloseSession || onReopenSession || onDeleteSession);
  // On a phone there is no hover to reveal a ⋯ on every row: the row's actions
  // open from a long press instead, as a bottom sheet (RowActionsSheet).
  const [sheet, setSheet] = useState(null);
  const [sheetOpen, setSheetOpen] = useState(false);
  const bindPress = useLongPress((key) => {
    const id = key.slice(2);
    const item = key.startsWith("o:")
      ? owners.find((o) => o.id === id)
      : [...newResults, ...active, ...saved].find((x) => x.id === id);
    if (!item) return;
    setSheet({ owner: key.startsWith("o:"), item });
    setSheetOpen(true);
  }, { enabled: phone });
  const sessionPress = (id) => (hasMenu ? bindPress(`s:${id}`) : {});
  const ownerPress = (id) => (onCloseOwner ? bindPress(`o:${id}`) : {});
  const voiceCall = useStore((s) => s.voiceCall);
  const forYouN = useStore(forYouCount);
  const forYouNews = useStore(unreadNewsCount);
  const forYouOn = useStore((s) => s.view === "foryou");
  const ownerCall = (owner) => (!voiceCall?.active ? ""
    : voiceCall.sessionId === owner.session_id ? "here" : "elsewhere");
  const callable = !!onCallOwner && voiceCallSupported();

  // Nothing filters this list any more -- the palette is where you look for a
  // session -- so what is left is the roster as it stands.
  const { shownActive, shownSaved, hitCount, projectSections } = useMemo(() => {
    // The phone's selector lifts unread answers out of `active` into their own
    // `newResults` list (chrome.js:55). They go straight back in here: unread
    // IS one of the three ways a session waits for you, so it belongs in Needs
    // attention with the other two.
    const allActive = [...newResults, ...active];
    return {
      shownActive: allActive,
      shownSaved: saved,
      hitCount: allActive.length + saved.length,
      projectSections: groupProjectSessions([...allActive, ...saved], owners),
    };
  }, [newResults, active, saved, owners]);

  /* Saved sessions are deliberately not offered to the attention split: a saved
     session is parked on purpose, so it belongs under Saved even if it ended
     badly. */
  /* The exception is a saved session with an open question: it is not parked
     at all, it is waiting for an answer that will wake it, and after a restart
     every session is saved. It rises like an active one. */
  const savedAsking = shownSaved.filter((s) => s.state === "permission");
  const { needs: needsAttention, rest: restActive } = partitionByAttention(
    savedAsking.length ? [...shownActive, ...savedAsking] : shownActive,
  );
  const savedPreview = previewSavedSessions(
    savedAsking.length ? shownSaved.filter((s) => s.state !== "permission") : shownSaved,
    { expanded: showAllSaved, searching: false },
  );
  // The section accordion, and what a folded OWNERS heading shows beside its
  // count: the most urgent thing it is hiding, and nothing else.
  const sectionOpen = (key) => !sectionCollapsed(key, collapsedSections);
  // Closed owners leave the column for one grouped row; the ones that need
  // you stay in it (data/owners-model.js splitOwners).
  const { top: topOwners, closed: closedOwners, dormant: dormantOwners } = useMemo(() => splitOwners(owners), [owners]);
  const [closedOpen, setClosedOpen] = useState(false);
  const [dormantOpen, setDormantOpen] = useState(false);
  const ownersDot = worstOwnerState(topOwners);
  const renderOwner = (owner) => (
    <div
      class={`zl-session${onCloseOwner ? " is-menu ofl-omenu" : ""}`}
      key={`owner:${owner.id}`}
      data-flip={`owner:${owner.id}`}
      data-owner={owner.id}
      {...ownerPress(owner.id)}
    >
      <OwnerRow
        owner={owner}
        active={owner.id === activeOwnerId}
        onOpen={onOpenOwner}
        call={ownerCall(owner)}
      />
      {onCloseOwner && !phone && <OwnerMenu owner={owner} onClose={onCloseOwner} onReopen={onOpenOwner} onCall={callable && owner.session_id ? onCallOwner : undefined} callState={ownerCall(owner)} />}
    </div>
  );
  // The owner on screen is never hidden inside a fold.
  const dormantShown = dormantOpen || dormantOwners.some((o) => o.id === activeOwnerId);
  const ownersOpen = sectionOpen("owners");
  const activeOpen = sectionOpen("active");
  const savedOpen = sectionOpen("saved");

  // The order of the rows as rendered: a session that answers moves from
  // Active to Needs attention, a saved one rises to the top of Saved. useFlip
  // carries each row from its old slot to the new one instead of redrawing
  // it there (motion language, rule 4). Keyed by ids only, as one string: a
  // title or a timestamp changing must not re-measure a list that did not
  // move, and the partitions above are fresh arrays every render.
  const order = (groupByProject
    ? projectSections.flatMap((section) => section.sessions.map((s) => s.id))
    : [
      ...(ownersOpen ? topOwners.map((o) => `owner:${o.id}`) : []),
      ...needsAttention.map((s) => s.id),
      ...(activeOpen ? restActive.map((s) => s.id) : []),
      ...(savedOpen ? savedPreview.visible.map((s) => s.id) : []),
    ]
  ).join("\n");
  const listRef = useFlip([order, inboxOpen, collapsedProjects, collapsedSections, expandedProjects, showAllSaved]);

  const row = (s, underProject = false) => (
    <div class={`zl-session${hasMenu ? " is-menu" : ""}`} key={s.id} data-flip={s.id} {...sessionPress(s.id)}>
      <SessionRow
        title={s.title}
        state={s.state || (s.saved ? "saved" : "idle")}
        active={s.active ?? s.id === activeId}
        unseen={s.unseen}
        when={s.when || s.meta}
        brief={s.brief}
        briefTone={s.briefTone}
        briefLock={s.briefLock}
        path={s.brief ? undefined : s.path}
        /* A row with a brief has no path, so it names its project at the end
           of that line -- unless the heading above already did. */
        project={s.brief && !underProject ? projectName(s.cwd) || undefined : undefined}
        pane={s.pane}
        origin={s.origin}
        onClick={() => onSelectSession?.(s.id)}
      />
      {hasMenu && !phone && (
        <SessionCardMenu
          session={s}
          onClose={onCloseSession}
          onReopen={onReopenSession}
          onDelete={onDeleteSession}
          scrollContainerSelector=".zl-list"
        />
      )}
    </div>
  );

  return (
    <aside class={`zl-side-body${phone ? " is-phone" : ""}`}>
      {!inboxOpen && (
        <div class="zl-side-head">
          <span class="zl-side-title">moa</span>
          {/* One search, not two. This used to be a field that FILTERED this
              list, sitting beside a keycap that opened the palette — two ways
              to look for a session in a 272px column, and the weaker one held
              the better seat. The palette finds sessions, goes to projects and
              runs actions; filtering only ever shortened what was already in
              front of you, and still left you pointing at a row.

              So the head keeps the door and not the field. The door is an icon
              and not a labelled box, because the label never fitted: measured
              in the head, a box wanting 10+16+8+45("Search")+8+24(⌘K)+8 = 119px
              was handed 73, so the keycap sat on top of the word and the head
              read "S⌘Kch". The door is therefore the icon plus the bare chord
              (no word), on desktop only; the name lives in the tooltip and
              the accessible name. */}
          {onSearch ? (
            <button
              type="button"
              class="zl-search is-door"
              onClick={onSearch}
              aria-label={`Search ${paletteShortcut}`}
              title={`Search ${paletteShortcut}`}
            >
              <SearchIcon />
              {!phone && <kbd class="zl-search-kbd" aria-hidden="true">{paletteShortcut}</kbd>}
            </button>
          ) : (
            <span class="zl-search is-door is-inert" title="Search">
              <SearchIcon />
            </span>
          )}
          {/* New is a "+" in the head rather than a filled bar across the
              bottom. Starting a session is frequent but it is not the reason
              the sidebar exists -- the list is -- and a full-width accent
              button spent a whole row, plus the eye's first stop, on an action
              the palette also offers. As an icon it sits with the other things
              you DO here, and the list gets the room back. */}
          <button type="button" class="zl-side-add" onClick={onNewSession} title="New session" aria-label="New session">
            <PlusIcon />
          </button>
        </div>
      )}

      <SidebarDoors
        forYou={{ n: forYouN, news: forYouNews, on: forYouOn, onOpen: onForYou || toggleForYouView }}
        inboxVisible={inboxVisible}
        inboxOpen={inboxOpen}
        inboxCount={inboxCount}
        onInbox={onInbox}
        tasksCount={tasksCount}
        tasksOpen={tasksOpen}
        onTasks={onTasks}
        phone={phone}
      />

      {inboxOpen ? (
        <div class="zl-list is-inbox">
          <InboxView
            cards={inbox}
            health={inboxHealth}
            onRetry={onRetryInbox}
            onSend={onRouteEvent}
            onSendOwner={onRouteEventOwner}
            onNewSession={onNewSessionForEvent}
            onIgnore={onDismissEvent}
            onIgnoreSource={onDismissEventSource}
            onOpenSession={onSelectSession}
            onBack={onInbox}
          />
        </div>
      ) : (
        <div class="zl-list" ref={listRef}>
          {/* Where the order is switched when no Active heading carries it:
              By project has none. In Recent, with nothing loose active the
              switch is not drawn at all (an empty band above OWNERS). */}
          {groupByProject && (
            <div class="zl-order-row"><OrderSwitch mode={mode} onMode={onMode} /></div>
          )}

          {hitCount === 0 && (
            <button type="button" class="zl-empty-new" onClick={onNewSession}>
              + New session
            </button>
          )}

          {groupByProject ? projectSections.map((section) => {
            const canToggle = typeof onToggleProject === "function";
            const collapsed = canToggle ? projectCollapsed(section, collapsedProjects, false) : false;
            const expanded = expandedProjects.has(section.key);
            const shownSessions = visibleProjectSessions(section, expanded, false);
            const hiddenSaved = hiddenProjectSavedCount(section, expanded, false);
            const worst = sectionWorst(section);
            const sectionOwner = section.ownerId ? owners.find((o) => o.id === section.ownerId) || null : null;
            // The heading says the project's name, not its last two segments:
            // "moa" over ~/dev/moa/main, when the path beside it already has
            // the branch.
            const name = projectName(section.key) || section.label;
            const label = section.attention === "permission"
              ? `${section.label}, ${section.openCount} open, ${section.attentionCount} needs permission`
              : section.attention === "error"
                ? `${section.label}, ${section.openCount} open, ${section.attentionCount} has an error`
                : `${section.label}, ${section.openCount} open${section.savedCount ? `, ${section.savedCount} saved` : ""}`;
            const heading = (
              <>
                {canToggle && <ChevronIcon />}
                <span>{name}</span>
                {worst && <Dot state={worst} />}
                <span class="zl-proj-path zl-data">{section.path}</span>
                <span class="zl-group-n zl-data">{section.sessions.length}</span>
              </>
            );
            return (
              <div class={`zl-proj${collapsed ? "" : " is-open"}`} key={section.key}>
                {canToggle ? (
                  <button
                    type="button"
                    class="zl-group is-proj"
                    aria-expanded={!collapsed}
                    aria-label={label}
                    onClick={() => onToggleProject(section.key, !collapsed)}
                  >
                    {heading}
                  </button>
                ) : (
                  <div class="zl-group is-proj">{heading}</div>
                )}
                {!collapsed && (
                  <>
                    {/* The owner is the first row of its group. Not a section
                        of its own here: it belongs to this project, and the
                        heading has just named it. A project with no owner is
                        exactly what it is today. */}
                    {sectionOwner && (
                      <div
                        class={`zl-session${onCloseOwner ? " is-menu ofl-omenu" : ""}`}
                        data-owner={sectionOwner.id}
                        {...ownerPress(sectionOwner.id)}
                      >
                        <OwnerRow
                          owner={sectionOwner}
                          project
                          active={sectionOwner.id === activeOwnerId}
                          onOpen={onOpenOwner}
                          call={ownerCall(sectionOwner)}
                        />
                        {onCloseOwner && !phone && (
                          <OwnerMenu
                            owner={sectionOwner}
                            onClose={onCloseOwner}
                            onReopen={onOpenOwner}
                            onCall={callable && sectionOwner.session_id ? onCallOwner : undefined}
                            callState={ownerCall(sectionOwner)}
                          />
                        )}
                      </div>
                    )}
                    {shownSessions.map((s) => row(s, true))}
                    {hiddenSaved > 0 && (
                      <button
                        type="button"
                        class="zl-show-all"
                        onClick={() => setExpandedProjects((keys) => new Set(keys).add(section.key))}
                      >
                        Show all {hiddenSaved} saved
                      </button>
                    )}
                  </>
                )}
              </div>
            );
          }) : (
            <>
              {/* OWNERS first, above everything. They are what the sessions
                  below belong TO, and they are two or three rows: a section
                  that never grows can afford the top of the column. */}
              {onNewOwner && (
                <>
                  <SectionHead
                    label="Owners"
                    n={owners.length}
                    open={ownersOpen}
                    dot={ownersDot}
                    onToggle={() => onToggleSection?.("owners", ownersOpen)}
                    action={(
                      <button type="button" class="ow-sec-add" aria-label="New owner" title="New owner" onClick={onNewOwner}>
                        <PlusIcon />
                      </button>
                    )}
                  />
                  {ownersOpen && (
                    <>
                      {topOwners.map(renderOwner)}
                      {dormantOwners.length > 0 && (
                        <>
                          <ClosedOwnersHead
                            closed={dormantOwners}
                            label="dormant"
                            faceState="live"
                            open={dormantShown}
                            phone={phone}
                            onToggle={() => setDormantOpen(!dormantOpen)}
                          />
                          {dormantShown && <div class="ofl-folded">{dormantOwners.map(renderOwner)}</div>}
                        </>
                      )}
                      {closedOwners.length > 0 && (
                        <>
                          <ClosedOwnersHead
                            closed={closedOwners}
                            open={closedOpen}
                            phone={phone}
                            onToggle={() => setClosedOpen(!closedOpen)}
                          />
                          {closedOpen && (
                            <div class="ofl-folded">
                              {closedOwners.map((owner) => (
                                <ClosedOwnerRow
                                  key={`closed:${owner.id}`}
                                  owner={owner}
                                  phone={phone}
                                  active={owner.id === activeOwnerId}
                                  onOpen={onOpenOwner}
                                  onClose={onCloseOwner}
                                  press={ownerPress(owner.id)}
                                />
                              ))}
                            </div>
                          )}
                        </>
                      )}
                      {/* Empty, the section says what an owner IS in one line
                          and offers the action — inside the section, above a
                          list of real sessions. It does not take half the
                          column to explain a feature nobody asked for yet. */}
                      {owners.length === 0 && (
                        <p class="ow-sec-empty">
                          One standing agent per project: it keeps the project's book and reads what its sessions report.
                        </p>
                      )}
                    </>
                  )}
                </>
              )}
              {/* Needs attention comes second, and belongs to this view only:
                  grouped by folder, a session listed here AND inside its folder
                  is the same row printed twice, so there the alarm rides on the
                  folder heading instead. */}
              {needsAttention.length > 0 && (
                <>
                  <SectionHead label="Needs attention" n={needsAttention.length} attn />
                  {needsAttention.map((s) => row(s))}
                </>
              )}
              {restActive.length > 0 && (
                <>
                  <SectionHead
                    label="Active"
                    n={restActive.length}
                    open={activeOpen}
                    onToggle={() => onToggleSection?.("active", activeOpen)}
                    action={<OrderSwitch mode={mode} onMode={onMode} />}
                  />
                  {activeOpen && restActive.map((s) => row(s))}
                </>
              )}
              {shownSaved.length > 0 && (
                <>
                  <SectionHead
                    label="Saved"
                    n={shownSaved.length}
                    open={savedOpen}
                    onToggle={() => onToggleSection?.("saved", savedOpen)}
                  />
                  {savedOpen && savedPreview.visible.map((s) => row(s))}
                  {savedOpen && savedPreview.hidden > 0 && (
                    <button type="button" class="zl-show-all" onClick={() => setShowAllSaved(true)}>
                      Show all {shownSaved.length} saved
                    </button>
                  )}
                </>
              )}
            </>
          )}
        </div>
      )}


      <SidebarFoot version={version} providerAttention={providerAttention} onSettings={onSettings} />

      {phone && (
        <RowActionsSheet
          target={sheet}
          open={sheetOpen}
          onClose={() => setSheetOpen(false)}
          handlers={{ onCloseSession, onReopenSession, onDeleteSession, onCloseOwner, onOpenOwner, onCallOwner: callable ? onCallOwner : undefined, ownerCall }}
        />
      )}
    </aside>
  );
}
