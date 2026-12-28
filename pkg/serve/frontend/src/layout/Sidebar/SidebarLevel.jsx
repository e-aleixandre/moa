import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { Archive, Search, X } from "lucide-preact";
import { Field } from "../../primitives/Field/Field.jsx";
import { OwnerAvatarFor } from "../../components/Owners/OwnerAvatar.jsx";
import { PendingReports, reportCount } from "../../components/Owners/PendingReports.jsx";
import { hasOpenLayer } from "../../data/overlay-layers.js";
import { hasBlockingOverlay } from "../../data/overlays.js";
import { ownerSignal, ownerState } from "../../data/owners-model.js";
import { matchIndex, searchIndex } from "../../data/util/project-sessions.js";
import { projectName, shortPath } from "../../data/util/format.js";
import { usePageEscape } from "../../hooks/usePageEscape.js";
import { useGrowingList } from "../../hooks/useGrowingList.js";
import { useSteadyList } from "../../hooks/useSteadyList.js";
import "./SidebarLevel.css";

// SidebarLevel — the sidebar's second level: what is put away (the closed
// owners, the saved sessions) is a screen of its own inside the column, one
// tap away from the list of what is open.
//
// It is the phone's Settings stack (GlobalSettings.jsx, useEdgeSwipeBack) one
// size down: the list stays mounted underneath, so going back finds it exactly
// where it was, scroll included.
//
// The filter is not the one the head used to have (see Sidebar.jsx): that one
// shortened the list in front of you, this one searches a list of hundreds
// that you came here to look through.

const count = (n) => n.toLocaleString("en-US");

function ChevronIcon() {
  return (
    <svg class="sl-chev" viewBox="0 0 16 16" aria-hidden="true">
      <path d="M6 3.5L10.5 8 6 12.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

function BackIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M10 3.5L5.5 8l4.5 4.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

// LevelDoor — the row that leads to a level. The heading of a section turns
// its chevron and stays; this one keeps it at the far right, after the count,
// where every row that opens another screen has it.
export function LevelDoor({ label, name = label, n, waiting = 0, icon = null, onOpen }) {
  const needs = waiting > 0 ? (waiting === 1 ? "1 needs you" : `${waiting} need you`) : "";
  return (
    <button
      type="button"
      class={`sl-door${icon ? "" : " is-bare"}`}
      aria-label={`${name}, ${count(n)}${needs ? `, ${needs}` : ""}`}
      onClick={(e) => onOpen(e.currentTarget)}
    >
      {icon && <span class="sl-door-ico" aria-hidden="true">{icon}</span>}
      <span class="sl-door-main">
        <span class="sl-door-label">{label}</span>
        {needs && <span class="sl-needs">{needs}</span>}
      </span>
      <span class="sl-door-n zl-data">{count(n)}</span>
      <ChevronIcon />
    </button>
  );
}

// `alone` — outside the Owners section, where "Closed" would not say what.
export function OwnersDoor({ owners, dormant = 0, waiting, alone = false, onOpen }) {
  return (
    <LevelDoor
      label={dormant > 0 ? "Dormant and closed" : alone ? "Closed owners" : "Closed"}
      name={dormant > 0 ? "Dormant and closed owners" : "Closed owners"}
      n={owners.length}
      waiting={waiting}
      onOpen={onOpen}
      icon={owners.slice(0, 2).map((o) => (
        <span class="sl-face" key={o.id}><OwnerAvatarFor owner={o} state={ownerState(o)} size={20} /></span>
      ))}
    />
  );
}

export function SavedDoor({ n, project, onOpen }) {
  return (
    <LevelDoor
      label="Saved"
      name={project ? `Saved sessions in ${project}` : "Saved sessions"}
      n={n}
      icon={project ? null : <Archive size={18} />}
      onOpen={onOpen}
    />
  );
}

// LevelFrame — head, filter and list. `edge` is the stack's back gesture; its
// `back` is what ‹ and Escape run too, so every way out is the same movement.
//
// The level covers the list that says what needs you, so its head keeps saying
// it: `waiting` is the number on For you, and only that; `failed` counts the
// sessions stopped by an error, which For you does not list.
function LevelFrame({
  edge, phone, title, total, found, loading = false, error = null, onRetry, waiting = 0, failed = 0, placeholder,
  query, onQuery, onFirst, none, listRef, children,
}) {
  const titleRef = useRef(null);
  const inputRef = useRef(null);
  const headRef = useRef(null);
  const filtering = query.trim() !== "";
  const stopped = failed > 0 ? `${count(failed)} stopped with an error` : "";

  // A pointer came here to look something up, so the field takes the keyboard.
  // On the phone that would raise the keyboard over the list you just asked
  // for: there the title takes the focus and announces where you are.
  const focusEntry = () => (phone ? titleRef : inputRef).current?.focus({ preventScroll: true });
  useEffect(focusEntry, []);
  useSteadyList(listRef, focusEntry);

  // The drawer is modal, and Android's Back sends its Escape to the document.
  // Docked, the key belongs to the conversation unless the focus is in here.
  usePageEscape(phone, edge.back);
  const onKeyDown = (e) => {
    if (e.defaultPrevented) return;
    if (e.key === "Escape") {
      if (phone || hasOpenLayer() || hasBlockingOverlay()) return;
      e.preventDefault();
      e.stopPropagation();
      edge.back();
      return;
    }
    if (e.key === "Enter" && e.target === inputRef.current) {
      e.preventDefault();
      if (phone) inputRef.current.blur();
      else if (filtering) onFirst?.();
      return;
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const rows = [...listRef.current.querySelectorAll(".zl-row")];
    const at = rows.indexOf(e.target);
    if (at < 0 && e.target !== inputRef.current) return;
    const next = at + (e.key === "ArrowDown" ? 1 : -1);
    if (at < 0 && next < 0) return;
    e.preventDefault();
    (next < 0 ? inputRef.current : rows[next])?.focus();
  };

  const setQuery = (value) => {
    onQuery(value);
    listRef.current.scrollTop = 0;
  };
  const clear = () => {
    setQuery("");
    inputRef.current?.focus({ preventScroll: true });
  };

  return (
    <div
      class={`sl-level${edge.dragging ? " is-swiping" : ""}`}
      role="group"
      aria-label={title}
      /* A press on anything that takes no focus itself leaves it in here, where
         Escape works. */
      tabIndex={-1}
      ref={edge.screenRef}
      onKeyDown={onKeyDown}
      {...edge.swipeBind}
    >
      <div class="sl-top" ref={headRef}>
        <div class="sl-head">
          <button
            type="button"
            class="sl-back"
            onClick={edge.back}
            aria-label={["Back", waiting > 0 && `${waiting} waiting on you`, stopped].filter(Boolean).join(", ")}
          >
            <BackIcon />
            {waiting > 0 && <span class="sl-back-n zl-data" aria-hidden="true">{waiting > 9 ? "9+" : waiting}</span>}
          </button>
          <span class="sl-head-main">
            <span class="sl-title" role="heading" aria-level="2" tabIndex={-1} ref={titleRef}>{title}</span>
            {stopped && <span class="sl-stopped">{stopped}</span>}
          </span>
          <span class="sl-n zl-data" role="status" aria-label={filtering && !loading ? `${count(found)} of ${count(total)}` : undefined}>
            {filtering && !loading ? `${count(found)}/${count(total)}` : count(total)}
          </span>
        </div>
        <Field
          variant="inset"
          size={phone ? "lg" : "md"}
          class="sl-filter"
          type="search"
          enterkeyhint="search"
          autocomplete="off"
          autocapitalize="off"
          spellcheck={false}
          placeholder={placeholder}
          aria-label={placeholder}
          value={query}
          onInput={(e) => setQuery(e.currentTarget.value)}
          inputRef={inputRef}
          leading={<Search size={16} />}
          trailing={query && (
            <button type="button" class="sl-clear" aria-label="Clear filter" onClick={clear}><X size={16} aria-hidden="true" /></button>
          )}
        />
      </div>
      <div
        class="zl-list sl-list"
        ref={listRef}
        onScroll={(e) => headRef.current?.toggleAttribute("data-scrolled", e.currentTarget.scrollTop > 0)}
        /* Scrolling the results puts the keyboard away, as in any iOS search. */
        onTouchMove={() => { if (document.activeElement === inputRef.current) inputRef.current.blur(); }}
      >
        {(() => {
          const statusNote = loading
            ? <div class="sl-none" role="status"><p>Loading saved sessions…</p></div>
            : error ? (
              <div class="sl-none" role="alert">
                <p>Couldn’t load saved sessions</p>
                {onRetry && <button type="button" class="sl-none-clear" onClick={onRetry}>Try again</button>}
              </div>
            ) : null;
          if (found > 0) return <>{children}{statusNote}</>;
          return statusNote || (
            <div class="sl-none">
              <p>{none}{filtering && <> matches <q>{query.trim()}</q></>}</p>
              {filtering && <button type="button" class="sl-none-clear" onClick={clear}>Clear filter</button>}
            </div>
          );
        })()}
      </div>
    </div>
  );
}

function useFilter(items, textOf) {
  const [query, setQuery] = useState("");
  const wanted = query.trim() !== "";
  const index = useMemo(() => (wanted ? searchIndex(items, textOf) : null), [items, wanted]);
  const found = useMemo(() => (index ? matchIndex(items, index, query) : items), [items, index, query]);
  return { query, setQuery, found };
}

/* ── The owners you are not using ─────────────────────────────────────── */

const ownerText = (owner) => owner.name;

function lastUsed(updated) {
  if (!updated) return "";
  const min = Math.floor((Date.now() - updated) / 60000);
  if (min < 60) return min < 1 ? "now" : `${min}m`;
  const h = Math.floor(min / 60);
  return h < 24 ? `${h}h` : `${Math.floor(h / 24)}d`;
}

function AwayOwnerRow({ owner, phone, active, onOpen, menu, press }) {
  const age = lastUsed(owner.updated);
  const signal = ownerSignal(owner);
  const needs = signal?.tone === "yellow" ? signal.text : "";
  const pending = owner.pendingReports?.count > 0;
  const closed = owner.session_state === "saved";
  const says = needs || (pending ? `${reportCount(owner.pendingReports.count)} pending` : age && `last used ${age === "now" ? "now" : `${age} ago`}`);
  return (
    <div class="zl-session is-menu ofl-omenu sl-owner" data-owner={owner.id} role="listitem" {...press}>
      <span class="zl-row-slot">
        <button
          type="button"
          class={`zl-row${active ? " is-current" : ""}`}
          onClick={() => onOpen(owner)}
          aria-current={active ? "true" : undefined}
          aria-label={`${owner.name}, project owner, ${closed ? "closed" : "dormant"}${says ? `, ${says}` : ""}`}
        >
          <span class="sl-door-ico"><OwnerAvatarFor owner={owner} state={ownerState(owner)} size={phone ? 32 : 28} /></span>
          <span class="sl-owner-name">{owner.name}</span>
          {needs ? <span class="sl-needs">{needs}</span>
            : pending ? <PendingReports batch={owner.pendingReports} />
              : age && <span class="zl-row-when zl-data">{age}</span>}
        </button>
      </span>
      {menu}
    </div>
  );
}

export function OwnersLevel({ edge, phone, waiting, failed, waitingInside = false, dormant, closed, activeId, onOpen, menuFor, pressFor }) {
  const all = useMemo(() => [...dormant, ...closed], [dormant, closed]);
  const { query, setQuery, found } = useFilter(all, ownerText);
  const listRef = useRef(null);
  const isClosed = (o) => o.session_state === "saved";
  const groups = dormant.length > 0
    ? [["Dormant", found.filter((o) => !isClosed(o))], ["Closed", found.filter(isClosed)]].filter(([, list]) => list.length > 0)
    : [["", found]];
  // What the door announced is the first thing in here.
  if (waitingInside) groups.reverse();
  return (
    <LevelFrame
      edge={edge}
      phone={phone}
      title={dormant.length > 0 ? "Dormant and closed" : "Closed owners"}
      total={all.length}
      found={found.length}
      waiting={waiting}
      failed={failed}
      placeholder="Filter by name"
      query={query}
      onQuery={setQuery}
      onFirst={() => found[0] && onOpen(found[0])}
      none={query.trim() ? "No owner here" : "No closed owners"}
      listRef={listRef}
    >
      {groups.map(([label, list]) => (
        <div key={label} role="list" aria-label={label || undefined}>
          {label && <div class="zl-group" role="presentation"><span>{label}</span><span class="zl-group-n zl-data">{list.length}</span></div>}
          {list.map((owner) => (
            <AwayOwnerRow
              key={owner.id}
              owner={owner}
              phone={phone}
              active={owner.id === activeId}
              onOpen={onOpen}
              menu={menuFor(owner)}
              press={pressFor(owner.id)}
            />
          ))}
        </div>
      ))}
    </LevelFrame>
  );
}

/* ── The saved sessions ───────────────────────────────────────────────── */

// What a saved row can be found by is what it shows: its title, its project
// and its path without the home directory, which every one of them shares.
const sessionText = (s) => `${s.title} ${projectName(s.cwd)} ${shortPath(s.cwd, Infinity)}`;

export function SavedLevel({
  edge, phone, waiting, failed, sessions, totalCount, loading = false, error = null, onRetry, project = "", renderRow, onOpen,
}) {
  const { query, setQuery, found } = useFilter(sessions, sessionText);
  const listRef = useRef(null);
  const { n, endRef } = useGrowingList(listRef, found, query);
  // Another page only draws the rows that come in: the same element is the
  // same row to Preact, which does not look at it again.
  const drawn = useMemo(() => [], [found, renderRow]);
  while (drawn.length < n) {
    const i = drawn.length;
    drawn.push(renderRow(found[i], { role: "listitem", "aria-setsize": found.length, "aria-posinset": i + 1 }));
  }
  return (
    <LevelFrame
      edge={edge}
      phone={phone}
      title={project || "Saved"}
      total={totalCount ?? sessions.length}
      found={found.length}
      loading={loading}
      error={error}
      onRetry={onRetry}
      waiting={waiting}
      failed={failed}
      placeholder={project ? "Filter saved by title" : "Filter by title or project"}
      query={query}
      onQuery={setQuery}
      onFirst={() => found[0] && onOpen(found[0].id)}
      none={query.trim() ? "No saved session" : "No saved sessions"}
      listRef={listRef}
    >
      <div class={`sl-rows${project ? " is-line" : ""}`} role="list">{drawn.slice(0, n)}</div>
      <div ref={endRef} aria-hidden="true" />
    </LevelFrame>
  );
}
