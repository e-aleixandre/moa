import { useEffect, useRef, useState } from "preact/hooks";
import { Quote as QuoteIcon, X } from "lucide-preact";
import { useStore } from "../../hooks/useStore.js";
import { addQuote, removeQuote, MAX_QUOTES } from "../../data/quotes.js";
import { addToast } from "../../data/notifications.js";
import "./Quote.css";

// The quote, painted. Three places:
//   QuoteInMessage   inside a sent message (the ledger);
//   QuoteTray        above the composer's field, before sending;
//   SelectionQuote   the "Quote" action that follows a text selection.

const authorLabel = (a) => (a === "you" ? "You" : a || "moa");

export function excerpt(text, max = 140) {
  const one = String(text || "").replace(/\s+/g, " ").trim();
  return one.length > max ? `${one.slice(0, max - 1)}…` : one;
}

// Scroll the transcript to the quoted message and flash it once.
export function jumpToQuoted(msgId) {
  if (!msgId) return;
  const el = document.querySelector(`[data-q-id="${CSS.escape(msgId)}"]`);
  if (!el) return;
  el.scrollIntoView({ block: "center", behavior: "smooth" });
  el.classList.remove("qt-flash");
  void el.offsetWidth;
  el.classList.add("qt-flash");
}

// --- in the ledger ---------------------------------------------------------

export function QuoteInMessage({ quote }) {
  return (
    <button
      type="button"
      class="qt-msg"
      onClick={() => jumpToQuoted(quote.msgId)}
      title={quote.msgId ? "Go to the quoted message" : undefined}
    >
      <span class="qt-msg-head">
        <span class="qt-msg-who">{authorLabel(quote.author)}</span>
        {quote.time && <span class="qt-meta">{quote.time}</span>}
        {quote.truncated && <span class="qt-meta">· start of a long message</span>}
      </span>
      <span class="qt-msg-text">{excerpt(quote.text, 600)}</span>
    </button>
  );
}

// --- in the composer -------------------------------------------------------

export function QuoteTray({ sessionId, disabled }) {
  const quotes = useStore((s) => s.quoteDrafts?.[sessionId]) || [];
  if (!quotes.length) return null;
  return (
    <div class="qt-tray" aria-label={`${quotes.length} ${quotes.length === 1 ? "quote" : "quotes"} in this message`}>
      {quotes.map((q) => (
        <div class="qt-chip" key={q.key}>
          <QuoteIcon class="qt-chip-icon" size={14} aria-hidden="true" />
          <button type="button" class="qt-chip-main qt-chip-jump" onClick={() => jumpToQuoted(q.msgId)}>
            <span class="qt-chip-head">
              <span class="qt-chip-who">{authorLabel(q.author)}</span>
              {q.time && <span class="qt-meta">{q.time}</span>}
              {q.kind === "selection" && <span class="qt-meta">· selection</span>}
            </span>
            <span class="qt-chip-text">{excerpt(q.text)}</span>
          </button>
          <button type="button" class="qt-chip-x" disabled={disabled} aria-label="Remove this quote" onClick={() => removeQuote(sessionId, q.key)}>
            <X size={14} />
          </button>
        </div>
      ))}
    </div>
  );
}

export function quoteOrToast(sessionId, quote) {
  if (!addQuote(sessionId, quote)) {
    addToast({ title: "Too many quotes", detail: `Up to ${MAX_QUOTES} per message`, type: "info" });
    return false;
  }
  // The caret goes to the box so the comment can be typed at once. Not on a
  // touch screen, where it would raise the keyboard for a plain tap.
  if (window.matchMedia?.("(pointer: fine)").matches) {
    document.querySelector(`textarea[data-composer="${CSS.escape(sessionId)}"]`)?.focus({ preventScroll: true });
  }
  return true;
}

// --- following a selection -------------------------------------------------

// The block a node belongs to: the stream wrapper carries who said it.
const sourceOf = (node) => (node?.nodeType === 1 ? node : node?.parentElement)?.closest?.("[data-q-author]");

const elementOf = (node) => (node?.nodeType === 1 ? node : node?.parentElement);

// Only words said in the chat can be quoted: the prose of a turn that carries
// its message id, or the body of your own message. Tool rows, session
// messages and a quote already shown also use these classes but have no id.
export const inWords = (node) => {
  const el = elementOf(node);
  return !!el?.closest?.(".zl-prose[data-q-id], .zl-user-body") && !el.closest(".qt-msg");
};

// A turn spans several messages: the id is that of the text the selection starts in.
const idAt = (node) => elementOf(node)?.closest?.("[data-q-id]")?.dataset.qId || "";

// Where the "Quote selection" pill sits on a touch screen: a fixed band over
// the composer. How far the transcript must scroll so a selection that reaches
// into that band ends above it (0 when it already does).
const PILL_BAND = 12 + 44 + 8;
export function scrollToClearPill(selectionBottom, frameHeight, selectionHeight = 0, eventType = "selectionchange") {
  // Reposition the pill on scroll, never the reader. A whole long answer
  // cannot fit above the pill, so don't jump to its end on selection either.
  if (eventType === "scroll" || selectionHeight > frameHeight - PILL_BAND) return 0;
  return Math.max(0, Math.ceil(selectionBottom - (frameHeight - PILL_BAND)));
}

// Touch screens get the pill docked over the composer, out of the way of the
// system's own selection menu; a mouse gets it floating at the selection.
export const dockPill = () => !!globalThis.matchMedia?.("(pointer: coarse)").matches;

// How long the pill outlives the selection it was offered for: a tap on it
// first collapses the selection on some touch engines.
const GRACE_MS = 400;

export function SelectionQuote({ frameRef, sessionId, phone = false, onQuoted }) {
  const [sel, setSel] = useState(null);
  const last = useRef(null);
  const hideTimer = useRef(0);
  // Between pressing the pill and its click: the selection may vanish now, the
  // pill must not.
  const pressed = useRef(false);

  useEffect(() => {
    const hideLater = () => {
      if (hideTimer.current) return;
      hideTimer.current = setTimeout(() => {
        hideTimer.current = 0;
        if (!pressed.current) setSel(null);
      }, GRACE_MS);
    };
    const read = (event) => {
      const s = document.getSelection();
      const frame = frameRef.current;
      if (!s || s.isCollapsed || !s.rangeCount || !frame) return hideLater();
      const a = sourceOf(s.anchorNode);
      const b = sourceOf(s.focusNode);
      // Words only: not a tool row, a diff, or a quote already shown.
      if (![s.anchorNode, s.focusNode].every(inWords)) return hideLater();
      // One message at a time: a selection across two messages has no single
      // author to name, so it offers nothing.
      if (!a || a !== b || !frame.contains(a)) return hideLater();
      const text = s.toString().trim();
      if (!text) return hideLater();
      clearTimeout(hideTimer.current);
      hideTimer.current = 0;
      const r = s.getRangeAt(0).getBoundingClientRect();
      const f = frame.getBoundingClientRect();
      const k = f.width / frame.offsetWidth || 1;
      const next = {
        text,
        author: a.dataset.qAuthor,
        time: a.dataset.qTime || "",
        msgId: idAt(s.getRangeAt(0).startContainer) || a.dataset.qId || "",
        top: (r.top - f.top) / k,
        left: (r.left - f.left + r.width / 2) / k,
      };
      last.current = next;
      setSel(next);
      // The pill must not cover what it quotes: bring the selection up.
      const over = phone ? scrollToClearPill((r.bottom - f.top) / k, f.height / k, r.height / k, event.type) : 0;
      if (over > 0) frame.querySelector(".zl-transcript")?.scrollBy({ top: over });
    };
    document.addEventListener("selectionchange", read);
    const scroller = frameRef.current?.querySelector(".zl-transcript");
    scroller?.addEventListener("scroll", read, { passive: true });
    return () => {
      clearTimeout(hideTimer.current);
      hideTimer.current = 0;
      document.removeEventListener("selectionchange", read);
      scroller?.removeEventListener("scroll", read);
    };
  }, [frameRef.current, phone]);

  if (!sel) return null;
  const take = () => {
    const q = last.current;
    if (!q || pressed.current) return;
    pressed.current = true;
    quoteOrToast(sessionId, { kind: "selection", author: q.author, time: q.time, msgId: q.msgId, text: q.text });
  };
  const finish = () => {
    pressed.current = false;
    document.getSelection()?.removeAllRanges();
    setSel(null);
    onQuoted?.();
  };
  // Desktop: right above the selection, where the pointer already is.
  // Phone: docked over the composer — the system's own Copy/Look Up menu sits
  // next to the selection and this stays out of its way.
  const style = phone ? undefined : { top: `${Math.max(4, sel.top - 40)}px`, left: `${sel.left}px` };
  return (
    <button
      type="button"
      class={`qt-pill${phone ? " is-phone" : ""}`}
      style={style}
      // The quote is taken on press, from the last selection seen: whether the
      // engine collapses the selection before or after the click is no longer
      // a matter. The click only closes the pill (and serves the keyboard).
      onPointerDown={(e) => { e.preventDefault(); take(); }}
      onMouseDown={(e) => e.preventDefault()}
      onPointerLeave={() => { pressed.current = false; }}
      onPointerCancel={() => { pressed.current = false; }}
      onClick={() => { take(); finish(); }}
    >
      <QuoteIcon size={14} aria-hidden="true" />
      {phone ? "Quote selection" : "Quote"}
    </button>
  );
}

export { QuoteIcon };
