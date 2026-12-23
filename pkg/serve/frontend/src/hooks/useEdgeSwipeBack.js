import { useRef, useState, useCallback, useEffect } from "preact/hooks";
import { MOTION, prefersReducedMotion } from "./motion.js";
import { classifyDrag } from "../data/dismiss-gesture.js";

// useEdgeSwipeBack — the iOS "back" gesture for a full-screen push: a touch that
// starts within EDGE_ZONE of the left edge and travels right drags the screen
// off to reveal what it was pushed over, and releasing past a threshold (or
// flicking) commits the back navigation.
//
// It is the same shape as useSheetDismiss, one axis over: the gesture surface
// is the screen root, the drag is written IMPERATIVELY to the DOM so a touchmove
// never re-renders the transcript, and a release settles either back to rest or
// out to the edge. The chevron in the header stays the accessible path — this is
// a progressive enhancement on top of it, which is why an ambiguous or
// vertical-dominant gesture is abandoned rather than guessed at.
//
// Only touches starting at the edge qualify: anywhere else the horizontal axis
// belongs to the content (code blocks, tables, the sibling rail).

export const EDGE_ZONE = 24; // px from the left edge where a back gesture may start
const BEGIN_THRESHOLD = 12; // px of rightward travel before the drag begins
const VERTICAL_SLOP = 12; // px of vertical travel that abandons the gesture
const BACK_FRACTION = 0.35; // fraction of the width past which release goes back
const FLICK_VELOCITY = 0.4; // px/ms rightward flick that goes back regardless

// A screen going back is a large surface leaving (motion language, rule 2).
const SETTLE_MS = MOTION.exitBase;
const SETTLE_EASE = MOTION.ease;

// A screen pushed over a sibling of the same stack (Settings' index under one
// of its pages) can hand the hook that sibling as `parentRef`: it rests shifted
// left and dimmed behind the screen, follows the drag back to its place, and is
// what the gesture reveals, as in UINavigationController.
export const PARENT_SHIFT = 0.3; // fraction of the width the parent rests to the left
const PARENT_DIM = 0.72; // brightness of the parent at rest under the screen

function paintParent(el, progress, transition) {
  if (!el) return;
  const width = el.offsetWidth || window.innerWidth;
  el.style.transition = transition;
  el.style.transform = `translateX(${-PARENT_SHIFT * width * (1 - progress)}px)`;
  el.style.filter = `brightness(${PARENT_DIM + (1 - PARENT_DIM) * progress})`;
}

// `anywhere` lets the gesture start on the whole screen instead of its edge, for
// a surface where nothing else moves sideways (the sidebar's levels). There the
// direction is read as the drawer around it reads it: the axis that dominates.
export function useEdgeSwipeBack({ onBack, ignore = "", parentRef = null, anywhere = false }) {
  const screenRef = useRef(null);
  const [dragging, setDragging] = useState(false);

  const startRef = useRef(null); // { x, y } of a touch that began at the edge
  const activeRef = useRef(false); // has the drag actually begun
  const samplesRef = useRef([]); // recent { t, x } for release velocity
  const offsetRef = useRef(0); // last px of rightward travel
  const settleTimerRef = useRef(null);
  const settlingRef = useRef(false);

  const clearGesture = useCallback((el = screenRef.current) => {
    startRef.current = null;
    activeRef.current = false;
    samplesRef.current = [];
    offsetRef.current = 0;
    if (el) {
      el.style.transition = "";
      el.style.transform = "";
    }
    const parent = parentRef?.current;
    if (parent) {
      parent.style.transition = "";
      parent.style.transform = "";
      parent.style.filter = "";
    }
  }, [parentRef]);

  const paint = useCallback((dx) => {
    const el = screenRef.current;
    if (!el) return;
    // A stack page's entrance animation still running would override the
    // inline transform; once the finger has the page it is done for good. A
    // stack page is never reused as a pushed screen, so the override is safe
    // there and only there (a reused screen, like Artifacts, keeps its own
    // exit animation).
    if (parentRef) el.style.animation = "none";
    el.style.transition = "none";
    el.style.transform = `translateX(${dx}px)`;
    const width = el.offsetWidth || window.innerWidth;
    paintParent(parentRef?.current, Math.min(1, dx / width), "none");
  }, [parentRef]);

  // Animate to rest (0) or off the right edge, then hand control back: going
  // back unmounts this screen, springing back leaves it in place.
  const settle = useCallback(
    (toBack) => {
      const el = screenRef.current;
      settlingRef.current = true;
      const reduce = prefersReducedMotion();
      const width = el ? el.offsetWidth : window.innerWidth;
      if (el) {
        if (parentRef) el.style.animation = "none";
        el.style.transition = reduce ? "none" : `transform ${SETTLE_MS}ms ${SETTLE_EASE}`;
        el.style.transform = toBack ? `translateX(${width}px)` : "translateX(0)";
      }
      const parent = parentRef?.current || null;
      paintParent(
        parent,
        toBack ? 1 : 0,
        reduce ? "none" : `transform ${SETTLE_MS}ms ${SETTLE_EASE}, filter ${SETTLE_MS}ms ${SETTLE_EASE}`
      );
      const finish = () => {
        settleTimerRef.current = null;
        setDragging(false);
        settlingRef.current = false;
        if (toBack && parent) {
          // The parent becomes the screen. It keeps its revealed pose until
          // the navigation has rendered it as the top page, so it never
          // flashes back to its resting offset in between.
          startRef.current = null;
          activeRef.current = false;
          samplesRef.current = [];
          offsetRef.current = 0;
          onBack?.();
          const release = () => {
            parent.style.transition = "";
            parent.style.transform = "";
            parent.style.filter = "";
          };
          if (typeof requestAnimationFrame === "function") requestAnimationFrame(release);
          else release();
          return;
        }
        clearGesture(el);
        if (toBack) onBack?.();
      };
      if (reduce) finish();
      else settleTimerRef.current = setTimeout(finish, SETTLE_MS);
    },
    [clearGesture, onBack, parentRef]
  );

  // The header's back button: the same animation as a completed swipe, so
  // ‹ and the edge leave the screen the same way.
  const back = useCallback(() => {
    if (settlingRef.current) return;
    startRef.current = null;
    activeRef.current = false;
    setDragging(true);
    settle(true);
  }, [settle]);

  const onTouchStart = useCallback((e) => {
    // A second touch can arrive while the outgoing screen is still settling.
    // It belongs to the screen underneath once navigation completes, never to
    // this departing surface.
    if (settlingRef.current) return;
    if (e.touches.length !== 1) return;
    // Content that owns its own touches (a zoomed image, a player) keeps them
    // even when they start at the edge.
    if (ignore && e.target?.closest?.(ignore)) return;
    const t = e.touches[0];
    // Measure the edge against the screen itself, not the viewport: the screen
    // is what the gesture drags.
    const el = screenRef.current;
    const left = el ? el.getBoundingClientRect().left : 0;
    if (!anywhere && t.clientX - left > EDGE_ZONE) return;
    startRef.current = { x: t.clientX, y: t.clientY };
    activeRef.current = false;
    samplesRef.current = [{ t: performance.now(), x: t.clientX }];
  }, [ignore, anywhere]);

  const onTouchMove = useCallback(
    (e) => {
      if (!startRef.current) return;
      const t = e.touches[0];
      const dx = t.clientX - startRef.current.x;
      const dy = t.clientY - startRef.current.y;

      if (!activeRef.current && anywhere) {
        const verdict = classifyDrag(dx, dy, { axis: "x", sign: 1 });
        if (verdict === "abandon") startRef.current = null;
        if (verdict !== "drag") return;
        activeRef.current = true;
        setDragging(true);
      } else if (!activeRef.current) {
        if (Math.abs(dy) > VERTICAL_SLOP || dx < 0) {
          // Vertical (let the transcript scroll) or leftward — not ours.
          startRef.current = null;
          return;
        }
        if (dx > BEGIN_THRESHOLD && dx > Math.abs(dy)) {
          activeRef.current = true;
          setDragging(true);
        } else {
          return;
        }
      }

      if (e.cancelable) e.preventDefault();
      const travel = Math.max(0, dx);
      offsetRef.current = travel;
      const now = performance.now();
      const s = samplesRef.current;
      s.push({ t: now, x: t.clientX });
      if (s.length > 6) s.shift();
      paint(travel);
    },
    [paint, anywhere]
  );

  const endGesture = useCallback(() => {
    if (settlingRef.current) return;
    if (!activeRef.current) {
      startRef.current = null;
      return;
    }
    activeRef.current = false;
    startRef.current = null;

    const s = samplesRef.current;
    let velocity = 0;
    if (s.length >= 2) {
      const a = s[s.length - 2];
      const b = s[s.length - 1];
      const dt = b.t - a.t;
      if (dt > 0) velocity = (b.x - a.x) / dt;
    }
    const el = screenRef.current;
    const width = el ? el.offsetWidth : window.innerWidth;
    const goBack = offsetRef.current > width * BACK_FRACTION || velocity > FLICK_VELOCITY;
    settle(goBack);
  }, [settle]);

  // A cancelled touch is the system taking the gesture away (an incoming call,
  // a browser gesture, a focus change) — not the user completing it. It must
  // spring back, never navigate, so it deliberately skips the threshold and
  // velocity verdict that endGesture applies.
  const cancelGesture = useCallback(() => {
    if (settlingRef.current) return;
    if (!activeRef.current) {
      startRef.current = null;
      return;
    }
    activeRef.current = false;
    startRef.current = null;
    settle(false);
  }, [settle]);

  useEffect(() => () => {
    clearTimeout(settleTimerRef.current);
    clearGesture();
  }, [clearGesture]);

  return {
    screenRef,
    dragging,
    back,
    // Something else took this touch (a long press opened a sheet).
    cancel: cancelGesture,
    swipeBind: {
      onTouchStart,
      onTouchMove,
      onTouchEnd: endGesture,
      onTouchCancel: cancelGesture,
    },
  };
}
