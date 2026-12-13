import { useEffect, useLayoutEffect, useRef, useState, useCallback } from "preact/hooks";
import { Reply, Copy, TextSelect, SmilePlus, Check, RotateCcw } from "lucide-preact";
import { createBubbleGesture, pullOffset, groupReactions, QUICK_REACTIONS, SWIPE_COMMIT } from "../../data/bubble-gesture.js";
import { sendReaction } from "../../data/reactions.js";
import { copyToClipboard } from "../../data/util/format.js";
import { addToast } from "../../data/notifications.js";
import { tap } from "../../data/haptics.js";
import "./BubbleActions.css";

// BubbleActions — what a finger (or the mouse) can do with one bubble:
//   swipe right        reply (quote it, as the foot's quote mark does)
//   long press         a light menu: quick reactions, Reply, Copy, Select text, Rewind
//   hover button       the same menu on a desktop
//   Select text        native selection of that one bubble, then the existing
//                      "Quote selection"; Done or a tap outside ends it.
// Delegated from the transcript frame so no bubble carries its own handlers.

const EDITABLE = 'input, textarea, [contenteditable="true"]';
const INTERACTIVE = `a, button, ${EDITABLE}, select, summary, label, [role=button], .qt-msg, .wp-image`;
const BUBBLE_BODY = ".zl-prose[data-q-id], .zl-user";
const MENU_W = 244;
const MENU_H = 194;

// A code block or table that scrolls sideways keeps the finger.
function scrollsSideways(el, stop) {
  for (let n = el; n && n !== stop; n = n.parentElement) {
    if (n.scrollWidth > n.clientWidth + 1 && /auto|scroll/.test(getComputedStyle(n).overflowX)) return true;
  }
  return false;
}

export function ReactionPills({ reactions, ids, who = "You" }) {
  const groups = groupReactions(reactions, ids);
  if (!groups.length) return null;
  return (
    <div class="ba-pills" role="group" aria-label="Reactions">
      {groups.map((g) => {
        const names = [g.user && who, g.assistant && "moa"].filter(Boolean).join(" and ");
        return (
          <span key={g.emoji} class={`ba-pill${g.user ? " is-mine" : ""}`} title={names} aria-label={`${g.emoji} from ${names}`}>
            <span class="ba-pill-emoji" aria-hidden="true">{g.emoji}</span>
            {g.count > 1 ? <span class="ba-pill-n">{g.count}</span> : g.assistant && <span class="ba-pill-n">moa</span>}
          </span>
        );
      })}
    </div>
  );
}

export function BubbleMoreButton({ onOpen }) {
  return (
    <button
      type="button"
      class="ba-more"
      aria-label="Message actions"
      aria-haspopup="menu"
      title="Message actions"
      onClick={(e) => onOpen(e.currentTarget.closest("[data-bubble]"), e.currentTarget.getBoundingClientRect())}
    >
      <SmilePlus size={14} strokeWidth={1.75} aria-hidden="true" />
    </button>
  );
}

export function MenuActions({ mine, onReact, onReply, onCopy, onSelect, onRewind, rewindDisabled }) {
  return (
    <>
        <div class="ba-react-row" role="group" aria-label="React">
          {QUICK_REACTIONS.map((emoji) => (
            <button key={emoji} type="button" role="menuitem" class={`ba-react${mine.has(emoji) ? " is-mine" : ""}`} aria-label={`React ${emoji}`} onClick={() => onReact(emoji)}>
              {emoji}
            </button>
          ))}
        </div>
        <div class="ba-acts">
          <button type="button" role="menuitem" class="ba-act" onClick={onReply}><Reply size={16} aria-hidden="true" />Reply</button>
          <button type="button" role="menuitem" class="ba-act" onClick={onCopy}><Copy size={16} aria-hidden="true" />Copy</button>
          <button type="button" role="menuitem" class="ba-act" onClick={onSelect}><TextSelect size={16} aria-hidden="true" />Select text</button>
          {onRewind && (
            <button type="button" role="menuitem" class="ba-act" disabled={rewindDisabled} onClick={onRewind}>
              <RotateCcw size={16} aria-hidden="true" />Rewind
            </button>
          )}
        </div>
    </>
  );
}

function BubbleMenu({ menu, mine, onReact, onReply, onCopy, onSelect, onRewind, rewindDisabled, onClose }) {
  const ref = useRef(null);
  useLayoutEffect(() => {
    ref.current?.querySelector("button")?.focus({ preventScroll: true });
    const key = (e) => { if (e.key === "Escape") { e.stopPropagation(); onClose(); } };
    document.addEventListener("keydown", key, true);
    return () => document.removeEventListener("keydown", key, true);
  }, []);
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  const left = Math.max(8, Math.min(vw - MENU_W - 8, menu.x - MENU_W / 2));
  // The user row spans the transcript, but only its cell is a bubble.
  const cell = menu.anchor.dataset.bubble === "user" && menu.anchor.querySelector(".zl-user-cell");
  const row = menu.anchor.getBoundingClientRect();
  const rect = cell ? cell.getBoundingClientRect() : row;
  // Leave the footer that opened the desktop menu clear of its first button.
  const height = MENU_H + (onRewind ? 44 : 0);
  const y = row.bottom + height + 24 <= vh ? row.bottom + 16
    : row.top > height + 24 ? row.top - height - 16 : menu.y + 10;
  const top = Math.max(8, Math.min(vh - height - 8, y));
  return (
    <>
      <div class="ba-scrim" onPointerDown={(e) => { e.preventDefault(); onClose(); }} onContextMenu={(e) => e.preventDefault()}>
        <div class={`ba-spotlight${cell ? "" : " is-prose"}`} style={{
          left: rect.left, width: rect.width, height: rect.height, "--top": `${rect.top}px`,
          borderRadius: cell ? getComputedStyle(cell).borderRadius : undefined,
        }} />
      </div>
      <div class="ba-menu" ref={ref} style={{ "--ba-left": `${left}px`, "--ba-top": `${top}px` }} role="menu" aria-label="Message actions">
        <MenuActions {...{ mine, onReact, onReply, onCopy, onSelect, onRewind, rewindDisabled }} />
      </div>
    </>
  );
}

// useBubbleActions — mounts the gestures on the frame and returns the overlay
// to render inside it, `openAt` for the desktop button and `endSelect` for the
// selection quote to call once it has quoted.
//   targetFor(anchorId) → { msgId, kind, getText(), author, time } | null
//   quote(target)       → adds the quote (Reply)
export function useBubbleActions({ frameRef, sessionId, reactions, targetFor, quote, onRewind, rewindDisabled, enabled = true }) {
  const [menu, setMenu] = useState(null);
  const [selecting, setSelecting] = useState(null);
  const live = useRef({});
  live.current = { targetFor, quote, sessionId, reactions };

  const heldClick = useRef(null);
  const closeMenu = useCallback(() => {
    heldClick.current = null;
    setMenu((m) => {
      if (m) m.anchor?.classList.remove("ba-held");
      return null;
    });
  }, []);

  const endSelect = useCallback(() => {
    setSelecting((s) => {
      if (s) {
        s.classList.remove("is-select-target");
        window.getSelection()?.removeAllRanges();
      }
      return null;
    });
  }, []);

  const openAt = useCallback((anchor, x, y) => {
    const target = live.current.targetFor(anchor.dataset.streamAnchor);
    if (!target) return;
    anchor.classList.add("ba-held");
    setMenu({ anchor, target, x, y });
  }, []);

  const openFromButton = useCallback((anchor, rect) => openAt(anchor, rect.left + rect.width / 2, rect.bottom), [openAt]);

  // Touch gestures.
  useEffect(() => {
    const frame = frameRef.current;
    if (!enabled || !frame) return undefined;
    let anchor = null;
    let icon = null;
    let armed = false;
    let last = { x: 0, y: 0 };

    const release = (commit) => {
      const a = anchor;
      const ic = icon;
      if (!a) return;
      if (commit) {
        const t = live.current.targetFor(a.dataset.streamAnchor);
        if (t) live.current.quote(t);
      }
      a.style.transition = "transform 420ms cubic-bezier(0.34, 1.56, 0.64, 1)";
      a.style.transform = "";
      if (ic) { ic.classList.remove("is-armed"); ic.style.opacity = "0"; }
      const done = () => {
        a.style.transition = "";
        a.style.willChange = "";
        ic?.remove();
      };
      setTimeout(done, 440);
      icon = null;
      armed = false;
    };

    const gesture = createBubbleGesture({
      onLongPress: () => {
        if (!anchor) return;
        tap("impact");
        heldClick.current = anchor;
        window.getSelection()?.removeAllRanges();
        openAt(anchor, last.x, last.y);
      },
      onSwipe: (dx, isArmed) => {
        if (!anchor) return;
        const off = pullOffset(dx);
        anchor.style.transition = "none";
        anchor.style.willChange = "transform";
        anchor.style.transform = `translateX(${off}px)`;
        if (!icon) {
          icon = document.createElement("span");
          icon.className = "ba-swipe-icon";
          icon.innerHTML = '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="9 17 4 12 9 7"/><path d="M20 18v-2a4 4 0 0 0-4-4H4"/></svg>';
          anchor.appendChild(icon);
        }
        // The icon stays put in the frame while the bubble slides over it.
        icon.style.transform = `translate(${-off + Math.min(off, SWIPE_COMMIT) * 0.5 - 6}px, -50%)`;
        icon.style.opacity = String(Math.min(1, off / 36));
        if (isArmed !== armed) {
          armed = isArmed;
          icon.classList.toggle("is-armed", isArmed);
          if (isArmed) tap("select");
        }
      },
      onRelease: release,
    });

    const onStart = (e) => {
      gesture.cancel();
      heldClick.current = null;
      anchor = null;
      if (e.touches.length !== 1) return gesture.cancel();
      const el = e.target instanceof Element ? e.target : null;
      const a = el?.closest("[data-bubble]");
      // Leave both the native press and subsequent handle drags to WebKit.
      if (!a || !frame.contains(a) || a.classList.contains("is-select-target")) return;
      // An attachment or folded message can be the entire cell. Keep a tap
      // for its button, but let a hold reach the message actions too.
      if (!el.closest(BUBBLE_BODY) || scrollsSideways(el, a)) return gesture.cancel();
      if (el.closest(INTERACTIVE) && !el.closest(".skirt-row, .zl-user-disc, .qt-msg")) return gesture.cancel();
      anchor = a;
      const t = e.touches[0];
      last = { x: t.clientX, y: t.clientY };
      gesture.start(t.clientX, t.clientY);
    };
    const onMove = (e) => {
      if (!anchor) return;
      const t = e.touches[0];
      if (!t) return;
      last = { x: t.clientX, y: t.clientY };
      gesture.move(t.clientX, t.clientY);
    };
    const onEnd = () => { gesture.end(); };
    const onCancel = () => { gesture.cancel(); };
    // A hold can synthesize a click on release. It belongs to that bubble
    // only, and never survives dismissal or the start of another touch.
    const onClickCapture = (e) => {
      if (e.target.closest?.(".is-select-target")) return;
      if (!heldClick.current || e.target.closest?.("[data-bubble]") !== heldClick.current) return;
      heldClick.current = null;
      e.preventDefault();
      e.stopPropagation();
    };
    // selectstart can originate on a text node or the enclosing scroller.
    const blockNativeSelection = (e) => {
      if (!window.matchMedia?.("(pointer: coarse)").matches) return;
      const el = e.target instanceof Element ? e.target : e.target.parentElement;
      if (!el?.closest(`.is-select-target, ${EDITABLE}`)) e.preventDefault();
    };

    frame.addEventListener("touchstart", onStart, { passive: true });
    frame.addEventListener("touchmove", onMove, { passive: true });
    frame.addEventListener("touchend", onEnd, { passive: true });
    frame.addEventListener("touchcancel", onCancel, { passive: true });
    frame.addEventListener("click", onClickCapture, true);
    frame.addEventListener("selectstart", blockNativeSelection, true);
    frame.addEventListener("contextmenu", blockNativeSelection, true);
    return () => {
      gesture.cancel();
      frame.removeEventListener("touchstart", onStart);
      frame.removeEventListener("touchmove", onMove);
      frame.removeEventListener("touchend", onEnd);
      frame.removeEventListener("touchcancel", onCancel);
      frame.removeEventListener("click", onClickCapture, true);
      frame.removeEventListener("selectstart", blockNativeSelection, true);
      frame.removeEventListener("contextmenu", blockNativeSelection, true);
    };
  }, [frameRef.current, enabled, sessionId]);

  // A menu does not outlive the scroll under it.
  useEffect(() => {
    if (!menu) return undefined;
    const scroller = frameRef.current?.querySelector(".zl-transcript");
    scroller?.addEventListener("scroll", closeMenu, { passive: true });
    return () => scroller?.removeEventListener("scroll", closeMenu);
  }, [menu]);

  // Selection mode: leave on a tap anywhere outside the bubble and the controls.
  useEffect(() => {
    if (!selecting) return undefined;
    const out = (e) => {
      const el = e.target instanceof Element ? e.target : null;
      if (el?.closest(".is-select-target, .qt-pill, .ba-done")) return;
      endSelect();
    };
    const key = (e) => { if (e.key === "Escape") endSelect(); };
    document.addEventListener("pointerdown", out, true);
    document.addEventListener("keydown", key);
    return () => {
      document.removeEventListener("pointerdown", out, true);
      document.removeEventListener("keydown", key);
    };
  }, [selecting]);
  useEffect(() => () => endSelect(), []);
  useEffect(() => { closeMenu(); endSelect(); }, [enabled, sessionId]);

  const startSelect = (anchor) => {
    anchor.classList.add("is-select-target");
    setSelecting(anchor);
    window.getSelection()?.removeAllRanges();
    tap("select");
  };

  const mine = new Set((reactions || [])
    .filter((r) => r?.from === "user" && menu?.target.ids.includes(r.target_msg_id))
    .map((r) => r.emoji));

  const overlay = (
    <>
      {menu && (
        <BubbleMenu
          menu={menu}
          mine={mine}
          onClose={closeMenu}
          onReact={(emoji) => { closeMenu(); sendReaction(sessionId, menu.target.msgId, emoji); }}
          rewindDisabled={rewindDisabled}
          onRewind={menu.target.kind === "waypoint" && onRewind ? () => {
            closeMenu();
            onRewind(menu.target.msgId);
          } : undefined}
          onReply={() => { const t = menu.target; closeMenu(); quote(t); }}
          onCopy={() => {
            const t = menu.target;
            closeMenu();
            copyToClipboard(t.getText()).then((ok) => { if (ok) addToast({ title: "Copied", type: "info" }); });
          }}
          onSelect={() => { const a = menu.anchor; closeMenu(); startSelect(a); }}
        />
      )}
      {selecting && (
        <button type="button" class="ba-done" onPointerDown={(e) => e.preventDefault()} onClick={endSelect}>
          <Check size={14} aria-hidden="true" />Done
        </button>
      )}
    </>
  );
  return { overlay, openFromButton, endSelect, selecting: !!selecting };
}
