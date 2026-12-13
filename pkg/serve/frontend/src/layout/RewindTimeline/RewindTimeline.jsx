import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import {
  ArrowDown,
  ArrowUp,
  Check,
  ChevronDown,
  ChevronRight,
  CornerUpLeft,
  GitBranch,
  Layers,
  PencilLine,
  Search,
  UserRound,
  X,
} from "lucide-preact";
import { Sheet } from "../../components/Sheet/Sheet.jsx";
import { Field, Spinner } from "../../primitives/index.js";
import { fetchBranchPoints, branchTo, rewindBeforeMessage } from "../../data/session-actions.js";
import { addToast } from "../../data/notifications.js";
import { registerOverlay } from "../../data/overlays.js";
import { clockHHMM } from "../../data/util/clock.js";
import { highlightParts } from "../../data/message-search.js";
import {
  normalizeBranchPoints,
  currentPathTipId,
  isJumpable,
  foldSearch,
  groupDays,
  matchingPoints,
} from "../../data/rewind-model.js";
import "./RewindTimeline.css";

const PAGE_SIZE = 60;
const time = (p) => clockHHMM(p.timestampMs);
function author(p) {
  if (p.editable) return "You";
  if (p.role === "assistant") return "moa";
  if (p.source === "remote_mcp") return "Remote MCP";
  return p.source === "subagent_parent" ? "Parent agent" : "Owner";
}
function snippet(label, q) {
  if (!label) return "(no message)";
  if (!q) return label;
  return highlightParts(label.replaceAll("\u00a0", " "), [q]).map((part) =>
    part.hit ? <mark>{part.text}</mark> : part.text,
  );
}
function Mark({ p }) {
  return (
    <span
      class={`rw-point-icon ${p.editable ? "rw-human" : p.role === "user" ? "rw-user" : ""}`}
      aria-hidden="true"
    >
      {p.editable ? (
        <UserRound size={15} strokeWidth={2} />
      ) : p.role === "user" ? (
        <Layers size={14} />
      ) : (
        <svg width="19" height="19" viewBox="0 0 20 20">
          <path
            fill="currentColor"
            fill-rule="evenodd"
            d="M10 1.6c5.4 0 8.6 3.2 8.6 8.8 0 5.3-2.8 7.6-8.6 7.6s-8.6-2.3-8.6-7.6c0-5.6 3.2-8.8 8.6-8.8Zm-3.8 7v3.2a1.05 1.05 0 0 0 2.1 0V8.6a1.05 1.05 0 0 0-2.1 0Zm5.5 0v3.2a1.05 1.05 0 0 0 2.1 0V8.6a1.05 1.05 0 0 0-2.1 0Z"
          />
        </svg>
      )}
    </span>
  );
}
function ForkButton({ p, expanded, toggle }) {
  return (
    <button
      class="rw-branch"
      aria-expanded={expanded}
      aria-controls={expanded ? "fork" + p.entryId : undefined}
      onClick={() => toggle(p.entryId)}
    >
      <span>
        <GitBranch size={13} strokeWidth={2} />
        {p.children.length} branches
        <ChevronDown size={13} />
      </span>
    </button>
  );
}
function Branches({ p, choose, disabled }) {
  const paths = [...p.children].sort((a, b) => +b.isCurrentPath - +a.isCurrentPath);
  return (
    <div id={"fork" + p.entryId} class="rw-paths" role="group" aria-label="Branch continuations">
      {paths.map((start) => {
        const active = start.isCurrentPath;
        return (
          <button
            class="rw-path"
            key={start.entryId}
            disabled={active || disabled}
            onClick={() => choose(start.endId, false)}
            aria-label={
              (active ? "Current branch" : "Switch to branch") + ": " + (start.label || "(no message)")
            }
          >
            <span class="rw-path-main">
              <span class="rw-path-info">
                <strong>{active ? "Current branch" : "Earlier branch"}</strong>
                <time>{time(start)}</time>
              </span>
              <span class="rw-path-text">{start.label || "(no message)"}</span>
            </span>
            {active ? <Check class="rw-go" size={16} /> : <ChevronRight class="rw-go" size={16} />}
          </button>
        );
      })}
    </div>
  );
}
function Point({ p, tip, q, expanded, toggle, choose, disabled, warn }) {
  const here = p.entryId === tip,
    edit = p.editable,
    can = !disabled && isJumpable(p, tip);
  return (
    <li
      class={
        "rw-point " +
        (edit ? "rw-mine" : "rw-theirs") +
        (expanded ? " rw-expanded" : "") +
        (!p.isCurrentPath ? " rw-is-alt" : "")
      }
    >
      <div class="rw-point-face">
        <button
          class="rw-target"
          onClick={() => (edit && p.midTurn ? warn(p) : choose(p.entryId, edit))}
          disabled={!can}
          aria-label={`${author(p)}, ${time(p)}: ${p.label || "(no message)"} — ${edit ? "Rewind and edit" : here ? "Current position" : "Jump here"}`}
        />
        <Mark p={p} />
        <div class="rw-point-main">
          <div class="rw-point-info">
            <strong>{author(p)}</strong>
            {here ? (
              <span class="rw-current">Current</span>
            ) : (
              !p.isCurrentPath && <span class="rw-older">Earlier branch</span>
            )}
            {p.children.length > 1 && <ForkButton p={p} expanded={expanded} toggle={toggle} />}
            <time>{time(p)}</time>
          </div>
          <span class="rw-blurb">{snippet(p.label, q)}</span>
        </div>
        {can && (
          <span class="rw-intent" aria-hidden="true">
            {edit ? <PencilLine size={14} /> : <CornerUpLeft size={14} />}
            {edit ? "Edit" : "Jump here"}
          </span>
        )}
      </div>
      {expanded && <Branches p={p} choose={choose} disabled={disabled} />}
    </li>
  );
}

function Heading({ onClose }) {
  return (
    <header class="rw-top">
      <h1>Rewind</h1>
      <button class="rw-dismiss" aria-label="Close rewind" onClick={onClose}>
        <X size={18} />
      </button>
    </header>
  );
}

// Keep the DOM bounded even after traversing the entire history. Search and
// filters always see all points, not just the current page.
export function Timeline({ points, choose, disabled, onClose }) {
  const [term, setTerm] = useState("");
  const [filter, setFilter] = useState("All");
  const [newest, setNewest] = useState(true);
  const [expanded, expand] = useState(null);
  const [page, setPage] = useState(0);
  const [warning, warn] = useState(null);
  const list = useRef(null),
    field = useRef(null),
    cancel = useRef(null),
    previous = useRef(null);
  const q = foldSearch(term.trim());
  const tip = useMemo(() => currentPathTipId(points), [points]);
  // Resending the first message creates siblings without a visible parent.
  // Offer their common start once, without inventing a jump/edit target.
  const roots = useMemo(() => points.filter((p) => p.isRoot), [points]);
  const rootFork = roots.length > 1 ? { entryId: "conversation-start", children: roots } : null;
  const showStart = rootFork && !page && filter !== "You" && (!q || roots.some((p) => p.search.includes(q)));
  const forks = useMemo(() => points.filter((p) => p.children.length > 1).length, [points]) + (rootFork ? 1 : 0);
  const toggle = (id) => expand(expanded === id ? null : id);
  const results = useMemo(() => matchingPoints(points, filter, q, newest), [points, filter, q, newest]);
  const start = page * PAGE_SIZE;
  const days = groupDays(results.slice(start, start + PAGE_SIZE));
  useEffect(() => {
    if (globalThis.matchMedia?.("(min-width:769px)").matches) field.current?.focus({ preventScroll: true });
  }, []);
  useLayoutEffect(() => {
    list.current.scrollTop = 0;
    expand(null);
  }, [page, results]);
  useLayoutEffect(() => {
    if (warning) cancel.current.focus();
    else if (previous.current) {
      previous.current.focus();
      previous.current = null;
    }
  }, [warning]);
  useLayoutEffect(() => {
    if (!expanded) return;
    const paths = list.current.querySelector(".rw-paths");
    if (!paths) return;
    const bounds = paths.getBoundingClientRect(),
      pane = list.current.getBoundingClientRect();
    if (bounds.bottom > pane.bottom)
      list.current.scrollBy(0, Math.min(bounds.top - pane.top, bounds.bottom - pane.bottom + 12));
  }, [expanded]);
  function search(text) {
    setTerm(text);
    setPage(0);
  }
  function select(name) {
    setFilter(name);
    setPage(0);
  }
  function goToPage(index) {
    setPage(index);
    list.current.focus({ preventScroll: true });
  }
  function onKey(e) {
    if (e.isComposing) return;
    if (e.key === "Escape" && (warning || expanded || term)) {
      e.preventDefault();
      e.stopPropagation();
      if (warning) warn(null);
      else if (expanded) {
        list.current.querySelector(".rw-branch[aria-expanded=true]")?.focus();
        expand(null);
      } else {
        search("");
        field.current.focus();
      }
      return;
    }
    if (warning) return;
    if ((e.key === "/" && e.target !== field.current) || ((e.metaKey || e.ctrlKey) && e.key === "f")) {
      e.preventDefault();
      field.current.focus();
      field.current.select();
      return;
    }
    if (e.key === "Enter" && e.target === field.current) {
      e.preventDefault();
      list.current.querySelector(".rw-target:enabled")?.focus();
      return;
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const buttons = [...list.current.querySelectorAll("button:enabled")];
    if (!buttons.length) return;
    e.preventDefault();
    const index = buttons.indexOf(e.target);
    const next = index < 0 ? 0 : Math.min(index + (e.key === "ArrowDown" ? 1 : -1), buttons.length - 1);
    if (next < 0) field.current.focus();
    else {
      buttons[next].focus({ preventScroll: true });
      buttons[next].scrollIntoView({ block: "nearest" });
    }
  }
  return (
    <div class="rw-timeline" onKeyDown={onKey}>
      <Heading onClose={onClose} />
      {warning && (
        <div class="rw-warning">
          <h2>Rewind and edit?</h2>
          <p>{warning.label}</p>
          <p>Work in progress will leave this branch, but stays in Rewind.</p>
          <button disabled={disabled} onClick={() => choose(warning.entryId, true)}>
            Rewind and edit
          </button>
          <button ref={cancel} onClick={() => warn(null)}>
            Cancel
          </button>
        </div>
      )}
      <div class={`rw-browser${filter === "Forked" ? " rw-forked" : ""}`} hidden={!!warning}>
        <Field
          class="rw-search"
          inputRef={field}
          aria-label="Search messages"
          type="text"
          spellCheck="false"
          autoComplete="off"
          placeholder={`Search ${points.length.toLocaleString("en-US")} messages`}
          value={term}
          onInput={(e) => search(e.currentTarget.value)}
          leading={<Search size={18} />}
          trailing={
            term ? (
              <button
                aria-label="Clear search"
                onClick={() => {
                  search("");
                  field.current.focus();
                }}
              >
                <X size={16} />
              </button>
            ) : (
              <kbd>/</kbd>
            )
          }
        />
        <div class="rw-filters">
          <div class="rw-tabs" role="group" aria-label="Filter messages">
            {["All", "You", "Forked"].map((name) => (
              <button key={name} aria-pressed={name === filter} onClick={() => select(name)}>
                {name}
                {name === "Forked" && <small>{forks}</small>}
              </button>
            ))}
          </div>
          <button
            class="rw-order"
            onClick={() => {
              setNewest(!newest);
              setPage(0);
            }}
          >
            {newest ? <ArrowDown size={14} /> : <ArrowUp size={14} />}
            {newest ? "Newest first" : "Oldest first"}
          </button>
        </div>
        <div ref={list} class="rw-results" tabIndex={-1}>
          {showStart && (
            <div class="rw-start">
              <div class="rw-point-info">
                <strong>Conversation start</strong>
                <ForkButton p={rootFork} expanded={expanded === rootFork.entryId} toggle={toggle} />
              </div>
              {expanded === rootFork.entryId && <Branches p={rootFork} choose={choose} disabled={disabled} />}
            </div>
          )}
          {days.map(({ day, title, points }, i) => (
            <section class="rw-group" key={day}>
              <h2>
                {title}
                {i === 0 && q && (
                  <span class="rw-match-count" aria-live="polite">
                    {results.length} {results.length === 1 ? "match" : "matches"}
                  </span>
                )}
              </h2>
              <ol>
                {points.map((p) => (
                  <Point
                    key={p.entryId}
                    {...{ p, tip, q, choose, disabled }}
                    warn={(point) => {
                      previous.current = document.activeElement;
                      warn(point);
                    }}
                    toggle={toggle}
                    expanded={expanded === p.entryId}
                  />
                ))}
              </ol>
            </section>
          ))}
          {!results.length && !showStart && (
            <div class="rw-no-match" role="status">
              No matching messages
              <button
                onClick={() => {
                  search("");
                  select("All");
                  field.current.focus();
                }}
              >
                Clear filters
              </button>
            </div>
          )}
          {results.length > PAGE_SIZE && (
            <div class="rw-pages">
              <button disabled={!page} onClick={() => goToPage(page - 1)}>
                Previous
              </button>
              <span>
                {start + 1}–{Math.min(start + PAGE_SIZE, results.length)} of {results.length}
              </span>
              <button disabled={start + PAGE_SIZE >= results.length} onClick={() => goToPage(page + 1)}>
                Next
              </button>
            </div>
          )}
        </div>
        <footer class="rw-hints">
          <span class="rw-touch-copy">
            {expanded
              ? "Choose a branch to continue. Nothing is deleted."
              : filter === "You"
                ? "Tap a message to edit it in the composer."
                : "Tap your message to edit or a reply to jump back."}
          </span>
          <span class="rw-key-copy">
            <span>
              <kbd>↑</kbd>
              <kbd>↓</kbd> Navigate
            </span>
            <span>
              <kbd>↵</kbd> {filter === "You" ? "Edit message" : "Select"}
            </span>
            <span>
              <kbd>esc</kbd> Close
            </span>
          </span>
          <span class="rw-safety">Your current branch is kept.</span>
        </footer>
      </div>
    </div>
  );
}

function RewindContent({ sessionId, onClose, disabled }) {
  const [points, setPoints] = useState(null);
  const [error, setError] = useState(false);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    let cancelled = false;
    fetchBranchPoints(sessionId)
      .then((data) => {
        if (!cancelled) setPoints(normalizeBranchPoints(data));
      })
      .catch(() => {
        if (!cancelled) setError(true);
      });
    return () => {
      cancelled = true;
    };
  }, [sessionId]);
  async function choose(id, edit) {
    if (busy || disabled) return;
    setBusy(true);
    try {
      if (edit) await rewindBeforeMessage(sessionId, id);
      else await branchTo(sessionId, id);
      onClose?.();
    } catch (e) {
      addToast({ title: "Could not rewind", detail: String(e.message || e), type: "error" });
      setBusy(false);
    }
  }
  if (!points?.length)
    return (
      <>
        <Heading onClose={onClose} />
        <div class="rw-state" role="status">
          {error ? (
            "Couldn't load the rewind timeline."
          ) : points ? (
            "No branch points yet."
          ) : (
            <>
              <Spinner size={16} />
              Loading branch points…
            </>
          )}
        </div>
      </>
    );
  return <Timeline onClose={onClose} points={points} choose={choose} disabled={disabled || busy} />;
}

export function RewindTimeline({ open, onClose, sessionId, disabled }) {
  useEffect(() => {
    if (open) return registerOverlay("rewind-timeline");
  }, [open]);
  return (
    <Sheet open={open} class="rw-travel" ariaLabel="Rewind" onClose={onClose}>
      {sessionId && (
        <RewindContent key={sessionId} sessionId={sessionId} disabled={disabled || !open} onClose={onClose} />
      )}
    </Sheet>
  );
}
