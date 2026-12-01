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

function excerpt(text, max = 140) {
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
      <span class="qt-msg-text">{quote.text}</span>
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
const inWords = (node) => {
  const el = elementOf(node);
  return !!el?.closest?.(".zl-prose, .zl-user-body") && !el.closest(".qt-msg");
};
// A turn spans several messages: the id is that of the text the selection starts in.
const idAt = (node) => elementOf(node)?.closest?.("[data-q-id]")?.dataset.qId || "";

export function SelectionQuote({ frameRef, sessionId, phone = false, onQuoted }) {
  const [sel, setSel] = useState(null);
  const last = useRef(null);

  useEffect(() => {
    const read = () => {
      const s = document.getSelection();
      const frame = frameRef.current;
      if (!s || s.isCollapsed || !s.rangeCount || !frame) return setSel(null);
      const a = sourceOf(s.anchorNode);
      const b = sourceOf(s.focusNode);
      // Words only: not a tool row, a diff, or a quote already shown.
      if (![s.anchorNode, s.focusNode].every(inWords)) return setSel(null);
      // One message at a time: a selection across two messages has no single
      // author to name, so it offers nothing.
      if (!a || a !== b || !frame.contains(a)) return setSel(null);
      const text = s.toString().trim();
      if (!text) return setSel(null);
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
    };
    document.addEventListener("selectionchange", read);
    const scroller = frameRef.current?.querySelector(".zl-transcript");
    scroller?.addEventListener("scroll", read, { passive: true });
    return () => {
      document.removeEventListener("selectionchange", read);
      scroller?.removeEventListener("scroll", read);
    };
  }, [frameRef.current]);

  if (!sel) return null;
  const quote = () => {
    const q = last.current;
    if (!q) return;
    if (quoteOrToast(sessionId, { kind: "selection", author: q.author, time: q.time, msgId: q.msgId, text: q.text })) {
      document.getSelection()?.removeAllRanges();
      setSel(null);
      onQuoted?.();
    }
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
      onMouseDown={(e) => e.preventDefault()}
      onClick={quote}
    >
      <QuoteIcon size={14} aria-hidden="true" />
      {phone ? "Quote selection" : "Quote"}
    </button>
  );
}

export { QuoteIcon };
