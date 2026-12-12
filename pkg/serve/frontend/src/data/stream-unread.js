// stream-unread.js — the unread divider of one visit to a conversation, and
// the reading that moves the read cursor (read-cursor.js).
//
// A visit starts when a conversation is opened (or comes back to a screen that
// was hidden while it followed the tail). If the cursor has news after it, the
// visit pins a divider above the first new message, lands the reader on it,
// and keeps it there until they leave or reply, so they can read down, quote
// and come back without losing the place they started from. Reading — a block
// fully on screen, or the bottom reached — moves the cursor; nothing below the
// viewport is ever marked read.

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { shownSessionIds } from "./presence.js";
import { store } from "./store.js";
import { isAtBottom } from "./stream-scroll-policy.js";
import { advanceReadCursor, countNewFrom, recordIndex, unreadAfter } from "./read-cursor.js";
import { consumeReadAnchor } from "./stream-read-anchor.js";

// The divider lands a little below where content starts, so the line above
// it reads as context rather than as something cut off.
export const DIVIDER_LANDING_MARGIN = 16;

// landingOffset is how far below the scroller's top edge content is first
// fully visible: on a phone the floating header sits over the transcript, and
// the scroller's top padding is what keeps text clear of it.
export function landingOffset(el, margin = DIVIDER_LANDING_MARGIN) {
  const padding = typeof getComputedStyle === "function" ? parseFloat(getComputedStyle(el).paddingTop) || 0 : 0;
  return padding + margin;
}

const msgIdOf = (record) => record?._msg_id || record?.msg_id || "";

function firstRecordIndex(messages, msgId) {
  for (let i = 0; i < (messages?.length || 0); i++) {
    if (msgIdOf(messages[i]) === msgId) return i;
  }
  return -1;
}

// The block that draws record `index` (blocks carry msgFirst/msgLast).
export function blockForRecord(blocks, index) {
  if (index < 0) return null;
  for (const block of blocks) {
    if (Number.isInteger(block?.msgLast) && block.msgLast >= index) return block;
  }
  return null;
}

// What a visit pins, decided once from the session as it opened.
export function decideVisitAnchor(session) {
  const unread = unreadAfter(session);
  if (!unread) return null;
  const firstMsgId = msgIdOf(session.messages[unread.firstIndex]);
  if (!firstMsgId) return null;
  return { firstMsgId, afterMsgId: session.readThroughMsgId || "", partial: unread.partial };
}

// dividerFor places a visit's anchor in the current blocks: before which block
// it draws and how many new messages it announces. null once the reader has
// replied below it — the divider has done its job.
export function dividerFor(anchor, session, blocks) {
  if (!anchor) return null;
  const index = firstRecordIndex(session?.messages, anchor.firstMsgId);
  const block = blockForRecord(blocks, index);
  if (!block) return null;
  const at = blocks.indexOf(block);
  for (let i = at + 1; i < blocks.length; i++) {
    const b = blocks[i];
    if (b.kind === "waypoint" && !b.fromOwner && !b.fromParent) return null;
  }
  // Inside a turn that was partly read, the line goes between its messages,
  // above the first prose the reader has not seen, not above the whole turn.
  const inside = index > block.msgFirst
    && (block.blocks || []).some((b) => b.type === "prose" && b.msgId === anchor.firstMsgId);
  return {
    beforeBlockId: inside ? null : block.id,
    insideBlockId: inside ? block.id : null,
    beforeProseMsgId: inside ? anchor.firstMsgId : null,
    count: countNewFrom(session.messages, index),
    partial: anchor.partial,
    afterMsgId: anchor.afterMsgId,
  };
}

// readThroughIndex is how far the reader has seen, as a record index: every
// block wholly above the bottom edge, plus the prose of the first block that
// is not, and everything once the bottom is reached.
export function readThroughIndex(el, content, session, blockById) {
  const messages = session?.messages || [];
  if (!el || !content || messages.length === 0) return -1;
  if (isAtBottom(el.scrollTop, el.scrollHeight, el.clientHeight)) return messages.length - 1;
  const bottom = el.getBoundingClientRect().bottom + 1;
  let index = -1;
  for (const node of content.querySelectorAll("[data-stream-anchor]")) {
    const block = blockById.get(node.dataset.streamAnchor);
    if (node.getBoundingClientRect().bottom <= bottom) {
      if (Number.isInteger(block?.msgLast)) index = Math.max(index, block.msgLast);
      continue;
    }
    for (const prose of node.querySelectorAll("[data-q-id]")) {
      if (prose.getBoundingClientRect().bottom > bottom) break;
      index = Math.max(index, recordIndex(messages, prose.dataset.qId));
    }
    break;
  }
  return index;
}

// settleLanding keeps the divider where it landed while the page settles: the
// cards under it can grow after their first paint, and on a first load the
// scroller itself is still being sized (a landing it cannot scroll to yet is
// clamped). Any scroll by the reader ends it.
function settleLanding(el, content, node, place) {
  if (!content || typeof globalThis.ResizeObserver === "undefined") return () => {};
  let expected = el.scrollTop;
  const observer = new globalThis.ResizeObserver(() => {
    if (el.scrollTop !== expected) {
      observer.disconnect();
      return;
    }
    place(node);
    expected = el.scrollTop;
  });
  observer.observe(content);
  observer.observe(el);
  const timer = globalThis.setTimeout(() => observer.disconnect(), 1500);
  return () => {
    globalThis.clearTimeout(timer);
    observer.disconnect();
  };
}

// A visit outlives the component that shows it for a moment: a screen that
// remounts its transcript (a layout switch, a phone rotating, the same
// conversation moving between panes) is still the same visit, and must not
// re-decide its divider from a cursor the reading has already moved.
const VISIT_GRACE_MS = 1500;
const visits = new Map(); // session id → { key, decided, anchor, landed, holders, timer }

function openVisit(key) {
  let v = visits.get(key);
  if (!v) {
    v = { key, decided: false, anchor: null, landed: false, holders: 0, timer: null };
    visits.set(key, v);
  }
  return v;
}

function holdVisit(v) {
  v.holders++;
  if (v.timer) {
    clearTimeout(v.timer);
    v.timer = null;
  }
  return () => {
    v.holders--;
    if (v.holders > 0 || visits.get(v.key) !== v) return;
    // Only a layout remount gets the grace period. After switching away,
    // even an immediate return must land from the updated cursor.
    if (!shownSessionIds(store.get()).includes(v.key)) {
      visits.delete(v.key);
      return;
    }
    v.timer = setTimeout(() => {
      if (v.holders === 0 && visits.get(v.key) === v) visits.delete(v.key);
    }, VISIT_GRACE_MS);
  };
}

export function __resetVisitsForTests() {
  for (const v of visits.values()) if (v.timer) clearTimeout(v.timer);
  visits.clear();
}

// readingPaused — a history window is open (history-window.js): the reader is
// in the past, so scrolling and new blocks move no read cursor.
export function readingPaused(session) {
  return !!session?.historyWindow;
}

export function useUnreadVisit({ session, blocks, containerRef, contentRef, placeReadAnchor, stickToBottom }) {
  const sessionId = session?.id;
  const tracked = typeof session?.readThroughMsgId === "string";
  const ready = tracked && !!session.historyHydrated && !session.historyPending;
  const [, rerender] = useState(0);

  // Decided during render, once per visit, from the session as it opened: the
  // anchor must not chase the cursor the reading itself is moving.
  const visit = useRef(null);
  if (visit.current?.key !== sessionId || visits.get(sessionId) !== visit.current) visit.current = openVisit(sessionId);
  if (!visit.current.decided && ready) {
    visit.current.decided = true;
    visit.current.anchor = decideVisitAnchor(session);
    visit.current.landed = !visit.current.anchor;
  }
  const current = visit.current;
  useLayoutEffect(() => holdVisit(current), [current]);
  const divider = dividerFor(visit.current.anchor, session, blocks);

  const blocksRef = useRef(blocks);
  blocksRef.current = blocks;
  const sessionRef = useRef(session);
  sessionRef.current = session;

  // Land on the divider once it is in the DOM. It takes over the older
  // one-shot read anchor, which would otherwise move the reader again.
  useLayoutEffect(() => {
    const v = visit.current;
    const el = containerRef.current;
    if (v.landed || !divider || !el) return undefined;
    const node = el.querySelector("[data-unread-divider]");
    if (!node) return undefined;
    v.landed = true;
    consumeReadAnchor(sessionId);
    const place = (target) => placeReadAnchor(target, landingOffset(el));
    place(node);
    return settleLanding(el, contentRef.current, node, place);
  }, [divider?.beforeBlockId, divider?.insideBlockId, current, placeReadAnchor]);

  const track = useCallback(() => {
    const current = sessionRef.current;
    if (readingPaused(current)) return;
    if (!visit.current.landed || typeof current?.readThroughMsgId !== "string") return;
    if (typeof document !== "undefined" && document.hidden) return;
    const blockById = new Map(blocksRef.current.map((b) => [b.id, b]));
    const index = readThroughIndex(containerRef.current, contentRef.current, current, blockById);
    if (index >= 0) advanceReadCursor(current.id, index);
  }, []);

  // Scroll is coalesced to a frame; new content counts only once painted.
  const frame = useRef(0);
  const onScroll = useCallback(() => {
    if (frame.current || typeof requestAnimationFrame !== "function") return;
    frame.current = requestAnimationFrame(() => {
      frame.current = 0;
      track();
    });
  }, [track]);
  useEffect(() => () => frame.current && cancelAnimationFrame(frame.current), []);

  useEffect(() => {
    if (ready && !readingPaused(session)) onScroll();
  }, [ready, blocks, session?.messages, onScroll]);

  // A screen that was hidden while it followed the tail has scrolled past
  // whatever arrived meanwhile without anyone reading it: coming back is a new
  // visit, landing on what was missed.
  useEffect(() => {
    if (!tracked || typeof document === "undefined") return undefined;
    const onVisible = () => {
      if (document.hidden) return;
      if (stickToBottom.current && unreadAfter(sessionRef.current)) {
        visits.delete(sessionRef.current.id);
        rerender((n) => n + 1);
      }
      else onScroll();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, [tracked, onScroll, stickToBottom]);

  const unread = tracked ? unreadAfter(session) : null;
  return { divider, onScroll, unreadCount: unread ? unread.count : 0 };
}
