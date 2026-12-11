import { useCallback, useEffect, useRef, useState } from "preact/hooks";
import { ChevronLeft, ChevronRight, Search } from "lucide-preact";
import {
  MIN_QUERY_CHARS, SEARCH_DEBOUNCE_MS, clearSearchHit, closeMessageSearch, queryTerms,
  requestMessageJump, searchSessionMessages, searchWhen,
} from "../../data/message-search.js";
import { SearchSnippet } from "./SearchSnippet.jsx";
import "./MessageSearch.css";

// MessageSearchBar — search inside the open conversation (owner or session).
// A thin bar under the head on the desktop, the phone's whole top bar on a
// phone; under it, the matches newest first. ↑/↓ choose, ↵ (or a tap) jumps
// to the message, ‹ › step and jump, Esc closes and gives focus back.
//
// It searches the session's whole transcript on the server (pkg/history),
// messages from before a compaction included, so it finds what the stream has
// not loaded; the jump (data/stream-message-jump.js) brings it into view.

export function resultAuthor(match, agentName = "moa") {
  if (match.role === "user") return match.author || "You";
  if (match.role === "ask_user") return "Answer";
  return agentName || "moa";
}

export function counterLabel(active, matches, total) {
  if (!matches.length) return "";
  const of = total > matches.length ? `${matches.length}+` : String(total || matches.length);
  return `${active + 1} / ${of}`;
}

export function MessageSearchBar({ sessionId, agentName = "moa", phone = false, focusSeq = 0 }) {
  const [query, setQuery] = useState("");
  const [result, setResult] = useState({ status: "idle", matches: [], total: 0, query: "" });
  const [active, setActive] = useState(0);
  const [listOpen, setListOpen] = useState(true);
  // Once the reader has gone to a match, closing leaves them there: Done.
  const [landed, setLanded] = useState(false);
  const inputRef = useRef(null);
  const rootRef = useRef(null);
  const listRef = useRef(null);
  const openerRef = useRef(null);
  const seqRef = useRef(0);

  useEffect(() => {
    openerRef.current = typeof document !== "undefined" ? document.activeElement : null;
    return () => clearSearchHit();
  }, []);
  // Opening it again (⌘F while it is open) goes back to the query.
  useEffect(() => {
    const timer = setTimeout(() => {
      inputRef.current?.focus?.();
      inputRef.current?.select?.();
    }, 0);
    return () => clearTimeout(timer);
  }, [focusSeq]);

  // Debounced: a request per pause, not per key; an answer to an older query
  // never replaces a newer one.
  useEffect(() => {
    const q = query.trim();
    const seq = ++seqRef.current;
    if (q.length < MIN_QUERY_CHARS) {
      setResult({ status: "idle", matches: [], total: 0, query: q });
      return undefined;
    }
    setResult((r) => ({ ...r, status: "loading" }));
    const timer = setTimeout(() => {
      searchSessionMessages(sessionId, q)
        .then((res) => {
          if (seq !== seqRef.current) return;
          setResult({ status: "done", matches: res?.matches || [], total: res?.total || 0, query: q });
          setActive(0);
          setListOpen(true);
        })
        .catch(() => {
          if (seq !== seqRef.current) return;
          setResult({ status: "error", matches: [], total: 0, query: q });
        });
    }, SEARCH_DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [query, sessionId]);

  // A click anywhere outside the bar folds the list away; the bar stays.
  useEffect(() => {
    const onDown = (e) => {
      if (rootRef.current && !rootRef.current.contains(e.target)) setListOpen(false);
    };
    document.addEventListener("pointerdown", onDown);
    return () => document.removeEventListener("pointerdown", onDown);
  }, []);

  // Keep the chosen row in view as the arrows move through a long list.
  useEffect(() => {
    const row = listRef.current?.querySelector?.(`[data-msearch-row="${active}"]`);
    row?.scrollIntoView?.({ block: "nearest" });
  }, [active, listOpen]);

  const close = useCallback(() => {
    closeMessageSearch();
    const opener = openerRef.current;
    if (opener && opener.isConnected && typeof opener.focus === "function") opener.focus();
  }, []);

  const { matches } = result;
  const jumpTo = useCallback((index) => {
    const match = matches[index];
    if (!match) return;
    setActive(index);
    // Choosing a message hands the screen to it: only the bar stays.
    setListOpen(false);
    setLanded(true);
    requestMessageJump(sessionId, match.id, { terms: queryTerms(result.query) });
  }, [matches, sessionId, result.query]);

  const step = useCallback((delta) => {
    if (!matches.length) return;
    jumpTo((active + delta + matches.length) % matches.length);
  }, [active, matches.length, jumpTo]);

  const onKeyDown = (e) => {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      close();
      return;
    }
    if (!matches.length) return;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      setListOpen(true);
      const delta = e.key === "ArrowDown" ? 1 : -1;
      setActive((i) => (i + delta + matches.length) % matches.length);
      return;
    }
    if (e.key === "Enter") {
      e.preventDefault();
      if (e.shiftKey) step(-1);
      else jumpTo(active);
    }
  };

  const terms = queryTerms(result.query);
  const counter = result.status === "done" && matches.length ? counterLabel(active, matches, result.total) : "";
  const showList = listOpen && result.status !== "idle" && (result.status !== "loading" || matches.length > 0);

  return (
    <div
      class={`msearch${phone ? " is-phone" : ""}`}
      ref={rootRef}
      data-msearch-overlay="true"
      role="search"
      aria-label="Search this conversation"
    >
      <div class="msearch-head">
        <div class="msearch-bar">
          <Search class="msearch-glass" size={phone ? 18 : 16} aria-hidden="true" />
          <input
            ref={inputRef}
            class="msearch-input"
            type="search"
            enterkeyhint="search"
            autocomplete="off" autocapitalize="off" spellcheck={false}
            placeholder="Search this conversation"
            aria-label="Search this conversation"
            role="combobox"
            aria-expanded={showList}
            aria-controls="msearch-results"
            aria-activedescendant={showList && matches.length ? `msearch-row-${active}` : undefined}
            value={query}
            onInput={(e) => { setQuery(e.currentTarget.value); setListOpen(true); }}
            onClick={() => setListOpen(true)}
            onFocus={() => setListOpen(true)}
            onKeyDown={onKeyDown}
          />
          <span class={`msearch-count${result.status === "loading" ? " is-busy" : ""}`} aria-live="polite" onClick={() => setListOpen(true)}>
            {result.status === "done" && !matches.length ? "No matches" : counter}
          </span>
          <span class="msearch-sep" aria-hidden="true" />
          <button type="button" class="msearch-btn" onClick={() => step(-1)} disabled={!matches.length} aria-label="Previous match" title="Previous match (⇧↵)">
            <ChevronLeft size={phone ? 18 : 16} aria-hidden="true" />
          </button>
          <button type="button" class="msearch-btn" onClick={() => step(1)} disabled={!matches.length} aria-label="Next match" title="Next match (↵)">
            <ChevronRight size={phone ? 18 : 16} aria-hidden="true" />
          </button>
          {!phone && (
            <button type="button" class="msearch-esc" onClick={close} aria-label="Close search" title="Close (esc)">Esc</button>
          )}
        </div>
        {phone && (
          <button type="button" class="msearch-cancel" onClick={close}>{landed ? "Done" : "Cancel"}</button>
        )}
      </div>

      {showList && (
        <div class="msearch-pop" id="msearch-results" role="listbox" aria-label="Matches" ref={listRef}>
          {result.status === "error" && <div class="msearch-note">Search is unavailable right now. Try again in a moment.</div>}
          {result.status === "done" && !matches.length && (
            <div class="msearch-note">No messages match “{result.query}”. Try other words.</div>
          )}
          {matches.map((m, i) => (
            <div
              key={m.id}
              id={`msearch-row-${i}`}
              data-msearch-row={i}
              role="option"
              aria-selected={i === active}
              class={`msearch-row${i === active ? " is-active" : ""}`}
              onMouseEnter={phone ? undefined : () => setActive(i)}
              onClick={() => jumpTo(i)}
            >
              <div class="msearch-meta">
                <span class="msearch-who">{resultAuthor(m, agentName)}</span>
                {m.before_compact && <span class="msearch-pill">Before compaction</span>}
                <span class="msearch-when">{searchWhen(m.timestamp)}</span>
              </div>
              <div class="msearch-snippet"><SearchSnippet text={m.snippet} terms={terms} /></div>
            </div>
          ))}
          {!phone && matches.length > 0 && (
            <div class="msearch-foot" aria-hidden="true">
              <span>↑↓ navigate</span>
              <span>↵ jump · esc close</span>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
