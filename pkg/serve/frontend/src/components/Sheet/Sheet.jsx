import { useCallback, useEffect, useLayoutEffect, useRef } from "preact/hooks";
import { createPortal } from "preact/compat";
import { X } from "lucide-preact";
import { useSheetLayer } from "../../hooks/useSheetLayer.js";
import { useStore } from "../../hooks/useStore.js";
import { usePresence } from "../../hooks/usePresence.js";
import { MOTION } from "../../hooks/motion.js";
import { useSheetDismiss } from "../../hooks/useSheetDismiss.js";
import { viewerGrabAllowed } from "../../data/dismiss-gesture.js";
import "./Sheet.css";

// px from the top of a full-screen surface (safe area, head, toolbar) where a
// swipe down starts the dismiss.
const VIEWER_GRAB_BAND = 120;

const FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';

// Sheet — centered modal panel with overlay. Closes with Escape and click on the
// overlay, traps focus while open and restores it to the trigger on close.
// While open, it registers itself as the top layer (data/overlay-layers.js) so
// a capture-phase key handler BELOW it (the artifacts drawer) knows to leave
// Escape to this Sheet, and keys reach only the top one when two are open. On
// a phone it is also under the one-sheet rule (hooks/useSheetLayer.js): asked
// for over another sheet, it covers that one instead of stacking on it.
// `page` marks a Sheet that is a full-screen surface on the phone (the live
// preview): a sheet over it is still the only sheet, so it is never covered.
// It does not touch browser history: a back/forward gesture has no meaning in
// the installed app, and every Sheet already closes through Escape, its X or
// the backdrop.
//
// On the phone the chassis is the bottom sheet every other mobile sheet has
// (MobileSheet): anchored at the bottom with a grabber, and a swipe down from
// anywhere on it dismisses (hooks/useSheetDismiss.js), leaving the scrolling
// body its own gestures. `viewer` marks a full-screen surface (the file
// viewer) and `page` the live preview: they keep their own full-bleed layout
// and close by dragging down from the top band only, because the rest of the
// surface belongs to the content (a pinch-zoomed image, an iframe). The image
// lightbox is an ordinary bottom sheet.
// The desktop keeps the centred modal.
//
// The overlay is PORTALLED to <body>. `.sheet-overlay` is position:fixed with
// --z-sheet (200), above the composer/dock's --z-overlay (100), but z-index is
// only comparable inside the same stacking context: rendered in place, a Sheet
// opened from deep inside the chat stream (e.g. FileCard's preview) is buried
// in a subtree that is a SIBLING of the composer and agent dock inside .mconv,
// so the browser painted those on top of it regardless of z-index. Escaping to
// <body> puts the overlay in the root stacking context, where --z-sheet
// actually wins.
//
// `layerId` names its place in the key order, for content that has to know
// whether something is over it (isTopLayer). `fallbackFocus` returns where the
// focus goes on close when what had it before is no longer there.
export function Sheet({ open, onClose, layerId, title, ariaLabel, "aria-label": ariaLabelAttr, children, class: className, page = false, viewer = false, fallbackFocus, ...rest }) {
  const panelRef = useRef(null);
  const previousFocusRef = useRef(null);
  const label = ariaLabel ?? ariaLabelAttr ?? title;
  // The generic Sheet had no motion at all: rewind, the secrets dialog and the
  // file lightbox simply appeared and vanished. It is the least frequent of
  // the overlays and the most jarring when it happens.
  const presence = usePresence(open, MOTION.exitBase);
  // The desktop keeps its centred modal exactly as it was: only the phone
  // gets the one-sheet rule.
  const isMobile = useStore((s) => s.isMobile);
  const oneSheet = isMobile && !page;
  const layer = useSheetLayer({ id: layerId, open, present: open || presence.mounted, sheet: oneSheet });
  const bottom = isMobile && !page && !viewer;
  const draggable = isMobile;
  // The panel is only in the DOM from the commit after `open` (usePresence),
  // so on `open` alone there is nothing to focus. Under the one-sheet rule the
  // focus would stay behind on the sheet this one covers, now hidden — so on
  // the phone focus waits for the panel. The desktop keeps its timing.
  const focusReady = oneSheet ? presence.mounted : true;

  // requestClose is the single close path (Escape, backdrop, close button): it
  // drops the layer claim immediately, so an overlay below stops deferring to
  // this Sheet even before the unmount effect runs.
  const requestClose = () => {
    layer.close();
    onClose?.();
  };

  const { sheetRef, veilRef, dragging, dragBind } = useSheetDismiss({ onClose: requestClose });
  const overlayRef = useCallback((el) => {
    veilRef.current = el;
    layer.rootRef(el);
  }, [veilRef, layer.rootRef]);
  const panelCallbackRef = useCallback((el) => {
    panelRef.current = el;
    sheetRef.current = el;
  }, [sheetRef]);
  // A full-screen surface only grabs a drag that starts in its top band.
  const surfaceBind = bottom
    ? dragBind
    : {
        ...dragBind,
        onTouchStart: (e) => {
          const t = e.touches[0];
          if (t && !viewerGrabAllowed({
            clientY: t.clientY,
            top: e.currentTarget.getBoundingClientRect().top,
            band: VIEWER_GRAB_BAND,
            defaultPrevented: e.defaultPrevented,
            target: e.target,
          })) return;
          dragBind.onTouchStart(e);
        },
      };

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e) => {
      // Keys belong to the top layer only: with a sheet covered below this
      // one, Escape must close what is on screen, not both.
      if (!layer.takesKey(e)) return;
      if (e.key === "Escape") {
        requestClose();
        return;
      }
      if (e.key !== "Tab") return;
      const panel = panelRef.current;
      if (!panel) return;
      const focusable = Array.from(panel.querySelectorAll(FOCUSABLE_SELECTOR)).filter(
        (el) => el.offsetParent !== null || el === document.activeElement
      );
      if (focusable.length === 0) {
        e.preventDefault();
        panel.focus();
        return;
      }
      const first = focusable[0];
      const last = focusable[focusable.length - 1];
      // A press on plain text leaves the focus on the panel itself, before first.
      if (e.shiftKey && (document.activeElement === first || document.activeElement === panel)) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && document.activeElement === last) {
        e.preventDefault();
        first.focus();
      }
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [open, onClose]);

  // Focus goes back in the commit that closes the sheet, before any sheet
  // opened by the same action takes it (a passive effect, below): that one then
  // keeps it, and has somewhere still on screen to return it to.
  useLayoutEffect(() => {
    if (!open || !focusReady) return;
    return () => {
      const before = previousFocusRef.current;
      previousFocusRef.current = null;
      const lost = !before || before === document.body || before.isConnected === false;
      const toRestore = (lost && fallbackFocus?.()) || before;
      if (toRestore && typeof toRestore.focus === "function") {
        // What is under the sheet stays where it was being read.
        toRestore.focus({ preventScroll: true });
      }
    };
  }, [open, focusReady, bottom]);

  useEffect(() => {
    if (!open || !focusReady) return;
    previousFocusRef.current = document.activeElement;
    const panel = panelRef.current;
    if (panel) {
      // A bottom sheet focuses the panel, like MobileSheet: its first control
      // would be the grabber, which would announce "Close" and wear a ring.
      const firstFocusable = bottom ? null : panel.querySelector(FOCUSABLE_SELECTOR);
      (firstFocusable || panel).focus({ preventScroll: true });
    }
  }, [open, focusReady, bottom]);

  if (!presence.mounted) return null;

  const onOverlayClick = (e) => {
    if (e.target === e.currentTarget) requestClose();
  };

  const overlay = (
    <div
      class={`sheet-overlay${bottom ? " is-bottom" : ""}${presence.leaving ? " is-leaving" : ""}`}
      onClick={onOverlayClick}
      ref={overlayRef}
    >
      <div
        class={`sheet${bottom ? " is-bottom" : ""}${draggable ? " is-draggable" : ""}${dragging ? " is-drag" : ""}${className ? ` ${className}` : ""}${presence.leaving ? " is-leaving" : ""}`}
        role="dialog"
        aria-modal="true"
        aria-label={label}
        tabIndex={-1}
        ref={panelCallbackRef}
        {...(draggable ? surfaceBind : {})}
        {...rest}
      >
        {bottom && (
          <button type="button" class="sheet-grab" aria-label="Close" onClick={requestClose}>
            <span class="sheet-grab-bar" aria-hidden="true" />
          </button>
        )}
        {title && (
          <div class="sheet-head">
            <h3>{title}</h3>
            {/* The close button every other sheet uses (settings, session
                panel, model picker): one way to shut a surface. */}
            <button type="button" class="zl-x" onClick={requestClose} aria-label="Close">
              <X size={16} />
            </button>
          </div>
        )}
        <div class="sheet-body">{children}</div>
      </div>
    </div>
  );

  // No document (SSR / non-DOM test env): render in place rather than crash;
  // the stacking problem only exists in a real browser anyway.
  if (typeof document === "undefined" || !document.body) return overlay;
  return createPortal(overlay, document.body);
}
