import { ChatBoundary } from "../ChatBoundary/ChatBoundary.jsx";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { ArrowLeft, MousePointerClick, X, RotateCw, Smartphone, Tablet, Monitor, Scan, PencilLine, MoreHorizontal, Link, GripVertical, GripHorizontal, ExternalLink, Maximize2, Minimize2, ChevronDown } from "lucide-preact";
import { Sheet } from "../Sheet/Sheet.jsx";
import { ActionMenu } from "../ActionMenu/ActionMenu.jsx";
import { AssistantDocument } from "../AssistantDocument/AssistantDocument.jsx";
import { Button, Field } from "../../primitives/index.js";
import { renderMarkdown } from "../../data/util/markdown.js";
import { feedbackMessage, previewReferenceContext } from "../../data/util/preview-reference.js";
import { Composer } from "../../layout/Composer/Composer.jsx";
import { useStore } from "../../hooks/useStore.js";
import { store, updateSession } from "../../data/store.js";
import { setPreviewRef, clearPreviewRef } from "../../data/preview-ref.js";
import { PreviewStream } from "./PreviewStream.jsx";
import { streamEvents, stageState } from "./stream.js";
import { PreviewErrorBanner, PreviewLoading, PreviewRecoveryNotice, PreviewStopped, PreviewURLSetup, displayURL } from "./PreviewSetup.jsx";
import { activatePreview, checkPreviewReachable, fetchPreviewServers, fetchPreviewStatus, suggestPublicURL } from "./preview-proxy.js";
import { INITIAL_PROBE, POLL_MS, STATUS_TONE, STATUS_WORD, previewStatus, recordProbe, shouldPoll } from "./preview-status.js";
import { anchorForKey, isVertical, loadDockAnchor, nearestAnchor, oppositeAnchor, saveDockAnchor } from "./dock-position.js";
import { applyReport, backTitle, canGoBack, newEpoch, press, resetBack, shouldAutoReturn, INITIAL_BACK } from "./preview-back.js";
import { cleanFrameURL, routeOf, routeURL } from "./preview-route.js";
import { canSplit, clampSplit, defaultSplit, loadSplit, saveSplit } from "./split-width.js";
import { SurfaceTabs, useSurfaceHidden } from "../Artifacts/SurfaceTabs.jsx";
import "./LivePreview.css";

// LivePreview — a dev server rendered inside moa, so the user can look at
// their app at a chosen viewport width and hand the agent a pointer to a
// concrete element ("this button", not "the button on the pricing page").
//
// THE IFRAME IS A NORMAL BROWSER SURFACE. Nothing of moa's is ever laid over
// the app to catch its touches: scrolling with inertia, the iOS keyboard,
// <select>, sliders and every gesture are the page's own. The bridge with the
// previewed app is postMessage only (inspector.js, injected by the proxy), and
// the one mode that listens inside the app is Inspect, with a capture-phase
// click in the app's own document.
//
// Two densities, one task:
//  · Desktop (≥1024px): a split panel NEXT TO the conversation. The real chat
//    stays beside it, so a pointed element becomes a chip in the real
//    composer; Maximize takes the whole area when the app needs the room.
//  · Phone (and a narrow window): the app takes the whole screen and every
//    control gathers in one dock where the thumb is. A pointed element is
//    commented on from a compact composer over the app.
//
// The address bar speaks the app's LIVE route (reported by the inspector), so
// Reload keeps the page you are on and "Open in a tab" opens that same page.

// Each width is an icon first (the device it stands for); only the active one
// spells its number. The number always lives in the accessible name, so "768"
// is still what a screen reader or a tooltip says. Glyph sizes follow the
// device: phone < tablet < desktop, so the three read apart at a glance.
const WIDTHS = [
  { value: "390", label: "390", icon: Smartphone, size: 14, ariaLabel: "Phone · 390px" },
  { value: "768", label: "768", icon: Tablet, size: 16, ariaLabel: "Tablet · 768px" },
  { value: "1280", label: "1280", icon: Monitor, size: 17, ariaLabel: "Desktop · 1280px" },
  { value: "fit", label: "Fit", icon: Scan, size: 15, ariaLabel: "Fit to pane" },
];

const INSPECTOR_READY_GRACE_MS = 10_000;
// How long Reload waits for the app to acknowledge before it remounts the frame.
const RELOAD_ACK_MS = 1200;
// An address the chat handed over is only honoured while it is fresh.
const INTENT_FRESH_MS = 30_000;
const WIDE_QUERY = "(min-width: 1024px)";

// normalizeURL — a bare "host:port" typed on a phone keyboard should load.
export function normalizeURL(raw) {
  const text = (raw || "").trim();
  if (!text) return "";
  if (/^https?:\/\//i.test(text)) return text;
  return `http://${text}`;
}

function useWide() {
  const get = () => typeof window !== "undefined" && !!window.matchMedia?.(WIDE_QUERY).matches;
  const [wide, setWide] = useState(get);
  useEffect(() => {
    if (typeof window === "undefined" || !window.matchMedia) return undefined;
    const query = window.matchMedia(WIDE_QUERY);
    const update = () => setWide(query.matches);
    update();
    query.addEventListener?.("change", update);
    return () => query.removeEventListener?.("change", update);
  }, []);
  return wide;
}

export function LivePreview(props) {
  return <ChatBoundary sessionId={props.sessionId} kind="conversation" fallback={null}
    phase={`${props.sessionId}:${props.open}`} onFailure={props.open ? props.onClose : undefined}>
    <PreviewContent {...props} />
  </ChatBoundary>;
}

function PreviewContent({ sessionId, open, onClose, inline = false }) {
  const session = useStore((s) => s.sessions[sessionId]);
  const isMobile = useStore((s) => s.isMobile);
  const wide = useWide();
  // The split exists only where the real conversation can sit beside it: the
  // window must be wide AND so must the pane this panel lives in (a grid pane
  // is far narrower than the window).
  const [hostWidth, setHostWidth] = useState(0);
  const split = inline && !isMobile && wide && canSplit(hostWidth);
  const [targetURL, setTargetURL] = useState("");
  const [frameURL, setFrameURL] = useState("");
  // Set when the frame is remounted somewhere other than the configured start
  // page (a typed route, a remount that keeps the live route).
  const [frameSrc, setFrameSrc] = useState("");
  const [route, setRoute] = useState("");
  const [routeDraft, setRouteDraft] = useState(null);
  const [draftURL, setDraftURL] = useState("");
  const [editingURL, setEditingURL] = useState(false);
  const [width, setWidth] = useState("fit");
  const [inspect, setInspect] = useState(false);
  const [selected, setSelected] = useState(null);
  const [composerOpen, setComposerOpen] = useState(false);
  const [reloadNonce, setReloadNonce] = useState(0);
  const [previewPort, setPreviewPort] = useState(0);
  const [previewError, setPreviewError] = useState("");
  // setupMode asks only for the app URL, never for the proxy address.
  const [setupMode, setSetupMode] = useState(null);
  const [proxySupported, setProxySupported] = useState(true);
  const [inspectorReady, setInspectorReady] = useState(true);
  const [bridgeLost, setBridgeLost] = useState(false);
  const [box, setBox] = useState({ w: 0, h: 0 });
  const [servers, setServers] = useState([]);
  const [maximized, setMaximized] = useState(false);
  const [splitWidth, setSplitWidth] = useState(loadSplit);
  const [notes, setNotes] = useState([]);
  const [reading, setReading] = useState(null);
  // Keeps the message being read while the sheet plays its exit.
  const lastReading = useRef(null);
  if (reading) lastReading.current = reading;
  const iframeRef = useRef(null);
  const sectionRef = useRef(null);
  const inspectorReadyRef = useRef(true);
  const bridgeFallbackRef = useRef(null);
  const reloadTimerRef = useRef(null);
  const stageRef = useRef(null);
  const noteSeq = useRef(0);
  const inspectButtonRef = useRef(null);
  const restoredRef = useRef(false);
  const commitRef = useRef(null);
  // Back is the app's own history, not moa's: the shell never traverses
  // anything itself, it only mirrors what the current document says about its
  // own Navigation API and asks that document to go back. See preview-back.js.
  const [back, setBack] = useState(INITIAL_BACK);
  const backRef = useRef(back);
  const setBackState = (next) => {
    backRef.current = next;
    setBack(next);
  };
  // Between "Open" and the frame's load event: what the stage shows instead of
  // a blank rectangle.
  const [frameLoaded, setFrameLoaded] = useState(false);
  const [widthMenuOpen, setWidthMenuOpen] = useState(false);
  // Consecutive failed probes of the dev server behind the proxy.
  const [probe, setProbe] = useState(INITIAL_PROBE);
  const [pageVisible, setPageVisible] = useState(() => typeof document === "undefined" || document.visibilityState !== "hidden");
  const [dockAnchor, setDockAnchorState] = useState(loadDockAnchor);
  const setDockAnchor = (next) => {
    setDockAnchorState(next);
    saveDockAnchor(next);
  };

  const clearBridgeFallback = () => {
    if (bridgeFallbackRef.current) clearTimeout(bridgeFallbackRef.current);
    bridgeFallbackRef.current = null;
  };
  const clearReloadTimer = () => {
    if (reloadTimerRef.current) clearTimeout(reloadTimerRef.current);
    reloadTimerRef.current = null;
  };

  const events = streamEvents(session);
  const stage = stageState(session);

  // note — a card the SHELL raises next to the ones the run raises: the
  // acknowledgement of a feedback message.
  const note = (kind, text) => {
    const id = `note:${noteSeq.current++}`;
    setNotes((prev) => [...prev.slice(-2), { id, kind: "note", note: kind, text }]);
    // The card owns its own exit (reconcile); this only stops the list from
    // growing forever behind it.
    setTimeout(() => setNotes((prev) => prev.filter((n) => n.id !== id)), 8000);
  };

  // takeIntent — an address the chat asked to open, once, if it is fresh.
  const takeIntent = () => {
    const intent = store.get().sessions[sessionId]?.previewIntent;
    if (!intent) return "";
    updateSession(sessionId, { previewIntent: null });
    return Date.now() - intent.at <= INTENT_FRESH_MS ? intent.url : "";
  };

  // The saved value is always the upstream target; the iframe uses the proxy URL.
  //
  // The app URL is kept per session ON THE SERVER, so the Mac and the phone
  // open the same address. The proxy address is derived anew from this
  // browser's host and the listener port, not another device's settings.
  useEffect(() => {
    if (!open) return undefined;
    let cancelled = false;
    restoredRef.current = false;
    const restore = async () => {
      const wanted = takeIntent();
      setDraftURL(wanted);
      setEditingURL(false);
      try {
        const status = await fetchPreviewStatus(fetch, { sessionId });
        if (cancelled) return;
        const supported = status.supported !== false;
        setProxySupported(supported);
        const port = status.port || status.suggested_port;
        setPreviewPort(port);
        setPreviewError(status.error || "");
        const saved = wanted || status.session_url || "";
        setDraftURL(saved);
        restoredRef.current = true;
        if (!saved) {
          setSetupMode("url");
          return;
        }
        setTargetURL(saved);
        setSetupMode(null);
        if (!supported) {
          setFrameURL(saved);
          setSetupMode(null);
          return;
        }
        await startPreview(saved, port, () => cancelled);
      } catch {
        if (!cancelled) {
          setFrameURL("");
          setPreviewError("Moa could not reach its own preview settings. Reload the page and try again.");
        }
      }
    };
    restore();
    return () => { cancelled = true; };
  }, [open, sessionId]);

  // A chat link pressed while the panel is already open points it somewhere
  // else. (When it was closed, the restore above took the intent.)
  const intentAt = session?.previewIntent?.at;
  useEffect(() => {
    if (!open || !intentAt || !restoredRef.current) return;
    const url = takeIntent();
    if (url) commitRef.current?.(url);
  }, [intentAt]);

  // Every activation carries a token. A PUT that comes back after the user has
  // changed target, corrected the address or closed the panel is dropped
  // instead of silently mounting a preview nobody asked for any more — the
  // failure mode of a slow response and a second tab.
  const activation = useRef(0);

  const startPreview = async (target, port, cancelled = () => false) => {
    const token = ++activation.current;
    const stale = () => cancelled() || activation.current !== token;
    clearBridgeFallback();
    clearReloadTimer();
    inspectorReadyRef.current = false;
    setInspectorReady(false);
    setBridgeLost(false);
    setBackState(resetBack(backRef.current));
    setFrameURL("");
    setFrameSrc("");
    setRoute("");
    setPreviewError("");
    setProbe(INITIAL_PROBE);
    try {
      const publicURL = suggestPublicURL(window.location, port);
      if (!publicURL) throw new Error("Moa could not determine the preview port. Reload the page and try again.");
      const result = await activatePreview(fetch, {
        url: target,
        publicURL,
        port,
        parentOrigin: location.origin,
        sessionId,
      });
      if (stale()) return false;
      try {
        await checkPreviewReachable(fetch, publicURL);
      } catch {
        if (stale()) return false;
        throw new Error(`Make ${publicURL} reachable from this device, then try again.`);
      }
      if (stale()) return false;
      setFrameURL(result.preview_url || "");
      setPreviewError("");
      setSetupMode(null);
      setSelected(null);
      setReloadNonce((n) => n + 1);
      return true;
    } catch (error) {
      if (stale()) return false;
      setFrameURL("");
      setPreviewError(String(error?.message || error) || "The preview proxy could not be started.");
      return false;
    }
  };

  // Measure the stage so a fixed width can be scaled down to fit it.
  useLayoutEffect(() => {
    if (!open) return undefined;
    const stageEl = stageRef.current;
    if (!stageEl) return undefined;
    const measure = () => setBox({ w: stageEl.clientWidth, h: stageEl.clientHeight });
    measure();
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(measure);
    observer?.observe(stageEl);
    window.addEventListener("resize", measure);
    return () => {
      observer?.disconnect();
      window.removeEventListener("resize", measure);
    };
  }, [open, frameURL]);

  // The room this panel is mounted in. Its width does not change when the split
  // adds padding to it, so measuring it cannot feed back on itself.
  useLayoutEffect(() => {
    const host = sectionRef.current?.parentElement;
    if (!open || !inline || !host) return undefined;
    const measure = () => setHostWidth(host.clientWidth);
    measure();
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(measure);
    observer?.observe(host);
    return () => observer?.disconnect();
  }, [open, inline]);

  // The split: the panel sits beside the conversation by making room in the
  // container it is mounted in. The container owns the room (`--lp-split-w`
  // as its right padding); this panel only sits in it.
  useLayoutEffect(() => {
    const host = sectionRef.current?.parentElement;
    if (!open || !split || !host) return undefined;
    host.classList.add("has-lp-split");
    const apply = () => {
      const room = host.clientWidth;
      host.style.setProperty("--lp-split-w", `${maximized ? 0 : clampSplit(splitWidth ?? defaultSplit(room), room)}px`);
    };
    apply();
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(apply);
    observer?.observe(host);
    return () => {
      observer?.disconnect();
      host.classList.remove("has-lp-split");
      host.style.removeProperty("--lp-split-w");
    };
  }, [open, split, maximized, splitWidth]);

  // The inspector lives in the previewed app; the only channel is postMessage.
  const post = (msg) => {
    const origin = frameURL ? new URL(frameURL).origin : "";
    if (origin) iframeRef.current?.contentWindow?.postMessage(msg, origin);
  };
  const postInspect = (enabled) => post({ type: "moa-inspect", enabled });

  // Frame geometry: a fixed width wider than the stage is drawn scaled down so
  // the whole page is visible; the iframe itself is never covered.
  const fixed = width === "fit" ? null : Number(width);
  const frameW = fixed || Math.max(box.w, 1);
  const base = fixed && box.w ? Math.min(1, box.w / fixed) : 1;
  const frameH = Math.max(box.h, 1) / base;

  useEffect(() => {
    if (!open) return undefined;
    const onMessage = (event) => {
      const data = event.data;
      if (!data || typeof data.type !== "string") return;
      const frame = iframeRef.current;
      const expectedOrigin = frameURL ? new URL(frameURL).origin : "";
      if (!expectedOrigin || event.origin !== expectedOrigin) return;
      if (!frame || event.source !== frame.contentWindow) return;

      if (data.type === "moa-element") {
        if (split) {
          // The conversation is right there: the element becomes a chip in the
          // real composer, and the caret goes to it.
          setPreviewRef(sessionId, data);
          setMaximized(false);
          if (window.matchMedia?.("(pointer: fine)").matches) {
            requestAnimationFrame(() => document.querySelector(`textarea[data-composer="${CSS.escape(sessionId)}"]`)?.focus({ preventScroll: true }));
          }
          return;
        }
        setSelected(data);
        setComposerOpen(true);
        // A mouse click inside a cross-origin frame gives that frame focus.
        // Return it to moa's chrome once the selection is delivered.
        requestAnimationFrame(() => inspectButtonRef.current?.focus());
        return;
      }
      if (data.type === "moa-escape") {
        onClose();
        requestAnimationFrame(() => document.querySelector("[data-preview-trigger='true']")?.focus());
        return;
      }
      if (data.type === "moa-ready") {
        inspectorReadyRef.current = true;
        setInspectorReady(true);
        setBridgeLost(false);
        clearBridgeFallback();
        return;
      }
      if (data.type === "moa-route") {
        setRoute(routeOf(data.path));
        return;
      }
      if (data.type === "moa-reloading") {
        clearReloadTimer();
        return;
      }
      if (data.type === "moa-preview-navigation") {
        const current = backRef.current;
        const next = applyReport(current, data);
        setBackState(next);
        if (shouldAutoReturn(current, data)) returnToApp();
      }
    };
    window.addEventListener("message", onMessage);
    return () => window.removeEventListener("message", onMessage);
  }, [open, onClose, frameURL, split, sessionId]);

  // Reset before iframe load can finish its handshake; a passive effect could
  // otherwise invalidate the freshly acknowledged epoch without another hello.
  useLayoutEffect(() => {
    setBackState(resetBack(backRef.current));
  }, [frameURL, frameSrc, reloadNonce, open]);

  useEffect(() => {
    setFrameLoaded(false);
    if (!frameURL) return undefined;
    inspectorReadyRef.current = false;
    setInspectorReady(false);
    return () => clearBridgeFallback();
  }, [frameURL, reloadNonce]);

  // Closing the panel drops the selection but keeps the URL (stored on the
  // server). The listener is shared with other devices and stays up.
  useEffect(() => {
    if (open) return;
    clearBridgeFallback();
    clearReloadTimer();
    inspectorReadyRef.current = false;
    setBridgeLost(false);
    setSelected(null);
    setInspect(false);
    setMaximized(false);
    setNotes([]);
    setReading(null);
    clearPreviewRef(sessionId);
  }, [open]);

  useEffect(() => () => clearReloadTimer(), []);

  // The question is the field. It can mount after the sheet has already put
  // focus on the first control it found (close), so focus follows the field's
  // own mount, one frame later — after the sheet's effect, not before it.
  const setupField = useRef(null);
  const setupFieldRef = useRef((el) => {
    const mounted = el && el !== setupField.current;
    setupField.current = el;
    if (mounted) requestAnimationFrame(() => { if (el.isConnected) el.focus({ preventScroll: true }); });
  });

  const showSetup = (!targetURL || editingURL || setupMode === "url") ? "url" : null;
  // The stage has an app in it (or one on its way). Until then the only
  // controls that exist are the ones that can do something: close.
  const showError = !!previewError && !showSetup;
  const hasApp = !!frameURL && !showSetup && !showError;
  const loading = !showSetup && !showError && !!targetURL && (!frameURL || !frameLoaded);
  const showRecovery = bridgeLost && hasApp;
  const status = previewStatus({ loading, probe });
  const showStopped = hasApp && status === "down";

  useEffect(() => {
    const onVisibility = () => setPageVisible(document.visibilityState !== "hidden");
    document.addEventListener("visibilitychange", onVisibility);
    return () => document.removeEventListener("visibilitychange", onVisibility);
  }, []);

  // The dev server can die while the proxy keeps answering, so ask the backend
  // to dial it. Only while someone is looking: a hidden tab or a closed panel
  // has no use for the answer. A failed request says nothing about the dev
  // server, so it neither counts as a miss nor clears one; and a recovery just
  // updates the status, it never reloads the app under the user's hands.
  useEffect(() => {
    if (!shouldPoll({ open, hasApp, visible: pageVisible })) return undefined;
    let cancelled = false;
    const tick = async () => {
      try {
        const answer = await fetchPreviewStatus(fetch, { probe: true });
        if (!cancelled) setProbe((p) => recordProbe(p, answer));
      } catch {
        // See above: no evidence either way.
      }
    };
    const timer = setInterval(tick, POLL_MS);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [open, hasApp, pageVisible]);

  // The servers listening on this machine: what the empty state offers, one
  // tap each, instead of asking the user to type an address.
  const loadServers = async () => {
    const list = await fetchPreviewServers();
    setServers(list);
  };
  useEffect(() => {
    if (open && showSetup === "url") loadServers();
  }, [open, showSetup]);

  const surfaceHidden = useSurfaceHidden("preview", sessionId, open);

  const commitURL = async (raw = draftURL) => {
    const next = normalizeURL(raw);
    setDraftURL(next);
    setEditingURL(false);
    if (!next) return;
    setTargetURL(next);
    if (!proxySupported) {
      clearBridgeFallback();
      inspectorReadyRef.current = false;
      setInspectorReady(false);
      setBridgeLost(false);
      setBackState(resetBack(backRef.current));
      setFrameURL(next);
      setFrameSrc("");
      setRoute("");
      setSetupMode(null);
      setSelected(null);
      setReloadNonce((n) => n + 1);
      return;
    }
    // A target switch gets a new capability and a new iframe document. Never
    // leave the previous target running while the proxy is being repointed.
    setSetupMode(null);
    await startPreview(next, previewPort);
  };
  commitRef.current = commitURL;

  // remount — a fresh iframe document at `src` (the live route, a typed route,
  // or the configured start page when `src` is empty).
  const remount = (src = "") => {
    clearBridgeFallback();
    clearReloadTimer();
    inspectorReadyRef.current = false;
    setInspectorReady(false);
    setBridgeLost(false);
    setPreviewError("");
    setProbe(INITIAL_PROBE);
    setBackState(resetBack(backRef.current));
    setSelected(null);
    setFrameSrc(src);
    if (!src) setRoute("");
    setReloadNonce((n) => n + 1);
  };

  // Reload asks the page itself to reload, which keeps its route. Only when the
  // bridge does not answer is the frame remounted — at the route we last knew,
  // never back at "/".
  const reload = () => {
    if (!hasApp) return remount(frameSrc);
    const live = routeURL(frameURL, route);
    if (!inspectorReadyRef.current) return remount(live && route ? live : frameSrc);
    clearReloadTimer();
    post({ type: "moa-reload" });
    reloadTimerRef.current = setTimeout(() => {
      reloadTimerRef.current = null;
      remount(live && route ? live : frameSrc);
    }, RELOAD_ACK_MS);
  };

  // The iframe's src is the proxy URL configured by startPreview, not whatever
  // external page the frame last reached. Re-keying it is therefore a parent-
  // owned return to the configured app, never a history simulation.
  const returnToApp = () => remount("");

  // Navigate the frame to a route typed in the address bar.
  const goToRoute = (text) => {
    setRouteDraft(null);
    const next = routeURL(frameURL, text);
    if (!next) return;
    remount(next);
  };

  const openInTabURL = frameURL ? (route ? routeURL(frameURL, route) : cleanFrameURL(frameURL)) || cleanFrameURL(frameURL) : "";
  const openInTab = () => {
    if (openInTabURL) window.open(openInTabURL, "_blank", "noopener,noreferrer");
  };

  const toggleInspect = () => {
    const next = !inspect;
    setInspect(next);
    postInspect(next);
    if (!next) setSelected(null);
  };

  const onFrameLoad = () => {
    setFrameLoaded(true);
    clearReloadTimer();
    // A navigation inside the app (or a reload) drops the inspector state:
    // re-arm it so the toggle keeps meaning what it says.
    inspectorReadyRef.current = false;
    setInspectorReady(false);
    setBridgeLost(false);
    clearBridgeFallback();
    // A normal injected document answers moa-ready immediately after this
    // load. Cold-start compilation happens before iframe load, so this is a
    // post-load grace period rather than an app-start timeout. Ten seconds
    // tolerates a busy local runtime without leaving a genuinely uninspectable
    // page unexplained for too long. The iframe load event exposes no response
    // headers; probing the proxy with fetch would duplicate a potentially
    // stateful navigation, so absence of the bridge still has to be inferred.
    bridgeFallbackRef.current = setTimeout(() => {
      if (!inspectorReadyRef.current) setBridgeLost(true);
    }, INSPECTOR_READY_GRACE_MS);
    if (inspect) postInspect(true);
    // A new document: Back goes back to disabled AND the epoch moves, so a
    // report still in flight from the document being replaced cannot re-enable
    // it. Only this document's answer to this hello can.
    const next = newEpoch(backRef.current);
    setBackState(next);
    post({ type: "moa-hello", navigationEpoch: next.epoch });
  };

  const goBack = () => {
    const { state, command } = press(backRef.current);
    if (!command) return;
    setBackState(state);
    if (command.type === "moa-preview-return") {
      returnToApp();
      return;
    }
    post(command);
  };

  const changeURL = () => {
    setDraftURL(targetURL);
    setEditingURL(true);
  };
  const pickWidth = (next) => setWidth(next);
  const pickServer = (url) => {
    setDraftURL(url);
    commitURL(url);
  };

  if (!open) return null;

  const frameStyle = {
    width: `${frameW}px`,
    height: `${frameH}px`,
    transform: base !== 1 ? `scale(${base})` : undefined,
    transformOrigin: "0 0",
  };
  const holderStyle = { width: `${frameW * base}px`, height: `${frameH * base}px` };
  const address = targetURL && !showSetup ? displayURL(targetURL) : "";

  const preview = (
    <>
      {/* One task, two densities. Desktop: the conversation header's own row,
          always there. Phone: a head only until the app loads; then the app
          takes the whole screen and every control lives in the dock, where
          the thumb is. */}
      {isMobile ? (
        !hasApp ? (
          <PreviewHead address={address} onClose={onClose} />
        ) : (
          // Parent-owned, so a drag down from the very top still closes the
          // viewer: the page below belongs to the app and its touches never
          // reach moa.
          <div class="lp-topstrip" aria-hidden="true"><span /></div>
        )
      ) : (
        <>
        <SurfaceTabs current="preview" sessionId={sessionId} />
        <PreviewRail
          address={address}
          hasApp={hasApp}
          status={status}
          back={back}
          onBack={goBack}
          onReload={reload}
          route={route}
          routeDraft={routeDraft}
          onRouteDraft={setRouteDraft}
          onRouteGo={goToRoute}
          servers={servers}
          onOpenServers={loadServers}
          onPickServer={pickServer}
          onChangeURL={changeURL}
          width={width}
          onWidth={pickWidth}
          inspect={inspect}
          inspectButtonRef={inspectButtonRef}
          onInspect={toggleInspect}
          openHref={openInTabURL}
          split={split}
          maximized={maximized}
          onMaximize={() => setMaximized((m) => !m)}
          onClose={onClose}
        />
        </>
      )}

      {/* The live edge: the ledger's running mark (a steady blue baseline and a
          sweep over it) along the stage's top edge while the agent works, a
          still amber line while the run waits on the user, nothing when idle.
          State colours only: which tool is running is what the cards say. */}
      <div
        class={`live-preview-stage is-${stage.mode}${composerOpen ? " has-composer" : " has-composer-handle"}${hasApp && frameLoaded ? " is-loaded" : ""}${isMobile ? ` dock-at-${dockAnchor}` : ""}`}
        onPointerDownCapture={(event) => {
          if (selected && !event.target.closest(".live-preview-composer")) setSelected(null);
        }}
      >
        <span class="live-preview-edge" aria-hidden="true" />
        <div class="live-preview-scroller" ref={stageRef}>
          {frameURL && (
            <div class="live-preview-holder" style={holderStyle}>
              <iframe
                key={`${frameURL}#${reloadNonce}`}
                ref={iframeRef}
                class="live-preview-frame"
                src={frameSrc || frameURL}
                style={frameStyle}
                onLoad={onFrameLoad}
                sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-modals allow-downloads allow-popups-to-escape-sandbox"
                title="Live preview"
              />
            </div>
          )}
        </div>

        {loading && <PreviewLoading url={targetURL} />}

        {showSetup === "url" && (
          <PreviewURLSetup
            value={draftURL}
            onInput={setDraftURL}
            onCommit={commitURL}
            onCancel={() => { setEditingURL(false); setSetupMode(null); }}
            canCancel={!!targetURL}
            servers={servers}
            inputRef={setupFieldRef.current}
            onPick={pickServer}
          />
        )}

        {showError && (
          <PreviewErrorBanner
            message={previewError}
            onRetry={() => startPreview(targetURL, previewPort)}
            onChangeURL={() => { setDraftURL(targetURL); setEditingURL(true); }}
          />
        )}

        {showStopped && (
          <PreviewStopped
            address={displayURL(targetURL)}
            onRetry={() => startPreview(targetURL, previewPort)}
            onChangeURL={changeURL}
          />
        )}

        {showRecovery && (
          <PreviewRecoveryNotice
            message="Inspect isn’t available on this page."
            onReturn={returnToApp}
          />
        )}

        {split ? (
          // The real conversation is beside the app: Inspect only needs to say
          // what it is waiting for. The element lands in the real composer.
          hasApp && !loading && inspect && (
            <div class="live-preview-composer-handle is-hint" role="status">
              <span class="live-preview-composer-handle-pill">
                <MousePointerClick size={14} aria-hidden="true" />
                Click an element
                <button type="button" class="live-preview-hint-done" onClick={toggleInspect}>
                  Done
                </button>
              </span>
            </div>
          )
        ) : (
          <>
            {composerOpen ? (
              <PreviewComposer
                sessionId={sessionId}
                session={session}
                selected={selected}
                onClose={() => {
                  setSelected(null);
                  setComposerOpen(false);
                }}
                onSent={() => {
                  setSelected(null);
                  setComposerOpen(false);
                  note("sent", "Sent");
                }}
              />
            ) : hasApp && !loading && inspect && !isMobile ? (
              // Inspect is a mode over the app, so the mode says what it wants and
              // how to leave it.
              <div class="live-preview-composer-handle is-hint" role="status">
                <span class="live-preview-composer-handle-pill">
                  <MousePointerClick size={14} aria-hidden="true" />
                  Click an element
                  <button type="button" class="live-preview-hint-done" onClick={toggleInspect}>
                    Done
                  </button>
                </span>
              </div>
            ) : hasApp && isMobile ? (
              <PreviewDock
                hasSelection={!!selected}
                anchor={dockAnchor}
                onAnchor={setDockAnchor}
                inspect={inspect}
                loading={loading}
                back={back}
                onBack={goBack}
                onReload={reload}
                onChangeURL={changeURL}
                onOpenTab={openInTab}
                width={width}
                onWidth={pickWidth}
                menuOpen={widthMenuOpen}
                onMenu={setWidthMenuOpen}
                inspectButtonRef={inspectButtonRef}
                onInspect={toggleInspect}
                onWrite={() => setComposerOpen(true)}
                onClose={onClose}
              />
            ) : hasApp && !loading ? (
              <button
                type="button"
                class="live-preview-composer-handle"
                onClick={() => setComposerOpen(true)}
                title="Open the message composer"
              >
                <span class="live-preview-composer-handle-pill">
                  <PencilLine size={14} aria-hidden="true" />
                  {selected ? "About this" : "Write to Moa"}
                </span>
              </button>
            ) : null}
            {!showSetup && (
              <PreviewStream
                events={events}
                notes={notes}
                onOpenText={setReading}
                onGoToChat={onClose}
              />
            )}
          </>
        )}
      </div>

      {/* Rendered unconditionally so the sheet can animate out; the text it is
          showing is held for the length of the exit, or it leaves blank. */}
      {!split && (
        <Sheet open={!!reading} onClose={() => setReading(null)} title="Message" class="lp-msg-sheet">
          <AssistantDocument html={renderMarkdown(reading || lastReading.current || "")} />
          <div class="lp-msg-actions">
            <Button variant="solid" size="sm" onClick={onClose}>
              Go to chat
            </Button>
          </div>
        </Sheet>
      )}
    </>
  );
  if (!inline) {
    return <Sheet open={open} onClose={onClose} ariaLabel="Live preview" class="live-preview-sheet" page>{preview}</Sheet>;
  }
  return (
    <section
      ref={sectionRef}
      class={`live-preview-inline${split ? " is-split" : ""}${maximized ? " is-maximized" : ""}${surfaceHidden ? " is-surface-hidden" : ""}`}
      aria-label="Live preview"
    >
      {split && !maximized && (
        <SplitHandle
          onWidth={(next) => setSplitWidth(next)}
          onCommit={(next) => saveSplit(next)}
          host={() => sectionRef.current?.parentElement}
        />
      )}
      {preview}
    </section>
  );
}

// PreviewRail — the desktop row, in the conversation header's grammar. Three
// zones that mean three things: where the page is and what acts on it (back,
// reload, server, live route), how it is shown (widths, inspect), and the panel
// itself (open in a tab, maximize, close), set apart by hairlines so the
// control that ends the preview never reads as one that changes it. Before
// there is an app only the title and close exist.
function PreviewRail({
  address, hasApp, status, back, onBack, onReload, route, routeDraft, onRouteDraft, onRouteGo,
  servers, onOpenServers, onPickServer, onChangeURL,
  width, onWidth, inspect, inspectButtonRef, onInspect, openHref, split, maximized, onMaximize, onClose,
}) {
  const [widthsOpen, setWidthsOpen] = useState(false);
  return (
    <div class={`live-preview-bar${hasApp ? " has-app" : ""}`}>
      {hasApp && (
        <button
          type="button"
          class="zl-desk-act live-preview-act"
          onClick={onBack}
          disabled={!canGoBack(back)}
          aria-label="Back in preview"
          title={backTitle(back)}
        >
          <ArrowLeft size={16} aria-hidden="true" />
        </button>
      )}
      {hasApp && (
        <button type="button" class="zl-desk-act live-preview-act" onClick={onReload} aria-label="Reload" title="Reload this page">
          <RotateCw size={15} aria-hidden="true" />
        </button>
      )}
      {address && hasApp ? (
        <>
          <ServerPicker
            address={address}
            status={status}
            servers={servers}
            onOpen={onOpenServers}
            onPick={onPickServer}
            onOther={onChangeURL}
          />
          <Field
            variant="inset"
            size="sm"
            mono
            class="live-preview-route"
            type="text"
            inputMode="url"
            autocapitalize="off"
            autoCorrect="off"
            spellcheck={false}
            aria-label="Page address"
            title="Page address — type a path and press Enter"
            placeholder="/"
            value={routeDraft ?? route ?? ""}
            onInput={(e) => onRouteDraft(e.currentTarget.value)}
            onBlur={() => onRouteDraft(null)}
            onKeyDown={(e) => {
              if (e.key === "Enter") onRouteGo(e.currentTarget.value);
              if (e.key === "Escape") {
                e.stopPropagation();
                onRouteDraft(null);
                e.currentTarget.blur();
              }
            }}
          />
        </>
      ) : address ? (
        <span class="live-preview-title is-address">{address}</span>
      ) : (
        <span class="live-preview-title">Live preview</span>
      )}
      {!hasApp && <span class="live-preview-bar-spring" />}
      {hasApp && (
        <>
          <div class="live-preview-widths" role="radiogroup" aria-label="Viewport width">
            {WIDTHS.map((w) => {
              const Icon = w.icon;
              const on = w.value === width;
              return (
                <button
                  key={w.value}
                  type="button"
                  role="radio"
                  aria-checked={on}
                  class={`zl-desk-act live-preview-act live-preview-width${on ? " is-on" : ""}`}
                  onClick={() => onWidth(w.value)}
                  aria-label={w.ariaLabel}
                  title={w.ariaLabel}
                >
                  <Icon size={w.size} aria-hidden="true" />
                </button>
              );
            })}
          </div>
          {/* A narrow panel folds the four widths into one menu. */}
          <div class="live-preview-widths-menu">
            <ActionMenu
              open={widthsOpen}
              onOpenChange={setWidthsOpen}
              icon={(WIDTHS.find((w) => w.value === width) || WIDTHS[3]).icon}
              label="Viewport width"
              triggerClass="zl-desk-act live-preview-act"
              triggerSize={16}
              align="end"
              actions={WIDTHS.map((w) => ({
                id: w.value,
                icon: w.icon,
                label: w.ariaLabel,
                active: w.value === width,
                check: true,
                onClick: () => onWidth(w.value),
              }))}
            />
          </div>
          <span class="live-preview-bar-sep" aria-hidden="true" />
          <button
            type="button"
            class={`zl-desk-act live-preview-act live-preview-inspect${inspect ? " is-on" : ""}`}
            ref={inspectButtonRef}
            onClick={onInspect}
            aria-pressed={inspect}
            aria-label="Inspect"
            title="Inspect — point at an element in the app"
          >
            <MousePointerClick size={16} aria-hidden="true" />
          </button>
          <span class="live-preview-bar-sep" aria-hidden="true" />
          <a
            class="zl-desk-act live-preview-act live-preview-open-tab"
            href={openHref || undefined}
            target="_blank"
            rel="noopener noreferrer"
            aria-label="Open in a new tab"
            title="Open in a new tab"
          >
            <ExternalLink size={15} aria-hidden="true" />
          </a>
        </>
      )}
      {split && hasApp && (
        <button
          type="button"
          class="zl-desk-act live-preview-act live-preview-maximize"
          onClick={onMaximize}
          aria-pressed={maximized}
          aria-label={maximized ? "Restore the split" : "Maximize"}
          title={maximized ? "Restore the split" : "Maximize"}
        >
          {maximized ? <Minimize2 size={15} aria-hidden="true" /> : <Maximize2 size={15} aria-hidden="true" />}
        </button>
      )}
      <button type="button" class="zl-desk-act live-preview-act" onClick={onClose} aria-label="Close preview" title="Close preview">
        <X size={16} aria-hidden="true" />
      </button>
    </div>
  );
}

// ServerPicker — which app is open, and the way to another one: the servers
// listening on this machine, one tap each. The status dot lives here because
// it is the server's, not the page's.
function ServerPicker({ address, status, servers, onOpen, onPick, onOther }) {
  const [open, setOpen] = useState(false);
  const rootRef = useRef(null);
  useEffect(() => {
    if (!open) return undefined;
    const away = (event) => { if (!rootRef.current?.contains(event.target)) setOpen(false); };
    const key = (event) => { if (event.key === "Escape") { event.stopPropagation(); setOpen(false); } };
    document.addEventListener("pointerdown", away);
    document.addEventListener("keydown", key, true);
    return () => {
      document.removeEventListener("pointerdown", away);
      document.removeEventListener("keydown", key, true);
    };
  }, [open]);
  return (
    <div class="lp-servers" ref={rootRef}>
      <button
        type="button"
        class="live-preview-address"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={`Server ${address}, ${STATUS_WORD[status]}. Choose another`}
        title="Choose a server"
        onClick={() => {
          if (!open) onOpen();
          setOpen(!open);
        }}
      >
        <span class={`lp-live is-${STATUS_TONE[status]}`} aria-hidden="true" />
        <span class="live-preview-address-text">{address}</span>
        <span class="lp-pill-status">{STATUS_WORD[status]}</span>
        <ChevronDown size={13} aria-hidden="true" />
      </button>
      {open && (
        <div class="lp-servers-list" role="menu" aria-label="Servers on this machine">
          {servers.length === 0 && <p class="lp-servers-empty">No server is listening.</p>}
          {servers.map((server) => (
            <button
              key={server.url}
              type="button"
              role="menuitem"
              class="lp-servers-item"
              onClick={() => { setOpen(false); onPick(server.url); }}
            >
              <span class="lp-servers-url">{displayURL(server.url)}</span>
              {server.process && <span class="lp-servers-proc">{server.process}</span>}
            </button>
          ))}
          <button type="button" role="menuitem" class="lp-servers-item is-other" onClick={() => { setOpen(false); onOther(); }}>
            <Link size={13} aria-hidden="true" />
            Another address…
          </button>
        </div>
      )}
    </div>
  );
}

// SplitHandle — the seam between the conversation and the preview. Dragging it
// resizes the panel (the frame never sees the pointer: it is captured here),
// arrow keys do the same from the keyboard.
function SplitHandle({ onWidth, onCommit, host }) {
  const gesture = useRef(null);
  const latest = useRef(null);
  const widthOf = (clientX) => {
    const el = host();
    if (!el) return null;
    const rect = el.getBoundingClientRect();
    return clampSplit(rect.right - clientX, rect.width);
  };
  const end = (event) => {
    const g = gesture.current;
    if (!g || event.pointerId !== g.id) return;
    gesture.current = null;
    event.currentTarget.releasePointerCapture?.(event.pointerId);
    document.body.classList.remove("lp-resizing");
    if (latest.current != null) onCommit(latest.current);
  };
  const nudge = (event) => {
    const step = event.shiftKey ? 80 : 24;
    const panel = event.currentTarget.parentElement;
    const current = panel?.getBoundingClientRect().width;
    const el = host();
    if (!el || !current || (event.key !== "ArrowLeft" && event.key !== "ArrowRight")) return;
    event.preventDefault();
    const next = clampSplit(current + (event.key === "ArrowLeft" ? step : -step), el.getBoundingClientRect().width);
    latest.current = next;
    onWidth(next);
    onCommit(next);
  };
  return (
    <div
      class="lp-split-handle"
      role="separator"
      aria-orientation="vertical"
      aria-label="Resize the preview"
      tabIndex={0}
      onPointerDown={(event) => {
        if (event.button !== undefined && event.button !== 0) return;
        gesture.current = { id: event.pointerId };
        event.currentTarget.setPointerCapture?.(event.pointerId);
        document.body.classList.add("lp-resizing");
      }}
      onPointerMove={(event) => {
        if (!gesture.current || event.pointerId !== gesture.current.id) return;
        const next = widthOf(event.clientX);
        if (next == null) return;
        latest.current = next;
        onWidth(next);
      }}
      onPointerUp={end}
      onPointerCancel={end}
      onKeyDown={nudge}
    />
  );
}

// PreviewHead — the phone's row before there is an app: its name (or the
// address that failed) and close. Nothing that could not act is drawn.
function PreviewHead({ address, onClose }) {
  return (
    <div class="live-preview-bar is-compact">
      {address
        ? <span class="live-preview-title is-address">{address}</span>
        : <span class="live-preview-title">Live preview</span>}
      <span class="live-preview-bar-spring" />
      <button type="button" class="zl-desk-act live-preview-act" onClick={onClose} aria-label="Close preview" title="Close preview">
        <X size={16} aria-hidden="true" />
      </button>
    </div>
  );
}

// PreviewDock — the phone's controls once an app is loaded, in one floating
// piece where the thumb is: back, reload, a menu for the rare actions (change
// URL, the four widths), Inspect and Write, then close alone at the far end so
// it is never hit by mistake for Back. Every target is 44px.
//
// It must never cover a control of the app for good, so it moves. Only the
// grip moves it: a button always means its button and the app under the dock
// never receives the gesture. Dragged, it follows the thumb and snaps to the
// nearest of four anchors (dock-position.js); tapped, the grip sends it to the
// other side of its axis; arrow keys point it anywhere. The anchor is kept on
// the device.
//
// Inspect does not replace the dock: the mode is shown and ended where it was
// turned on, and a dock the user put out of the way stays out of the way.
function PreviewDock({
  hasSelection, anchor, onAnchor, inspect, loading, back, onBack, onReload, onChangeURL, onOpenTab,
  width, onWidth, menuOpen, onMenu, inspectButtonRef, onInspect, onWrite, onClose,
}) {
  const vertical = isVertical(anchor);
  const dockRef = useRef(null);
  const [drag, setDrag] = useState(null);
  const gesture = useRef(null);
  // The rect the dock had when it was let go: the new anchor is animated FROM
  // there, so the snap reads as a magnet pulling it in, not a jump.
  const snapFrom = useRef(null);

  useLayoutEffect(() => {
    const el = dockRef.current;
    const from = snapFrom.current;
    snapFrom.current = null;
    if (!el || !from) return;
    const to = el.getBoundingClientRect();
    const dx = from.left + from.width / 2 - (to.left + to.width / 2);
    const dy = from.top + from.height / 2 - (to.top + to.height / 2);
    if (!dx && !dy) return;
    el.style.transition = "none";
    el.style.setProperty("--dock-dx", `${dx}px`);
    el.style.setProperty("--dock-dy", `${dy}px`);
    el.getBoundingClientRect();
    el.style.transition = "";
    el.style.setProperty("--dock-dx", "0px");
    el.style.setProperty("--dock-dy", "0px");
  }, [anchor]);

  const moveTo = (next) => {
    if (!next || next === anchor) return;
    snapFrom.current = dockRef.current?.getBoundingClientRect() || null;
    onMenu(false);
    onAnchor(next);
  };

  const onGripDown = (e) => {
    if (e.button !== undefined && e.button !== 0) return;
    gesture.current = { id: e.pointerId, x: e.clientX, y: e.clientY, moved: false };
    e.currentTarget.setPointerCapture?.(e.pointerId);
  };
  const onGripMove = (e) => {
    const g = gesture.current;
    if (!g || e.pointerId !== g.id) return;
    const dx = e.clientX - g.x;
    const dy = e.clientY - g.y;
    // A few pixels of wobble is still a tap on the grip.
    if (!g.moved && Math.hypot(dx, dy) < 8) return;
    if (!g.moved) onMenu(false);
    g.moved = true;
    setDrag({ dx, dy });
  };
  const onGripUp = (e) => {
    const g = gesture.current;
    if (!g || e.pointerId !== g.id) return;
    gesture.current = null;
    e.currentTarget.releasePointerCapture?.(e.pointerId);
    if (!g.moved) {
      if (e.type === "pointerup") moveTo(oppositeAnchor(anchor));
      return;
    }
    const el = dockRef.current;
    const stageEl = el?.parentElement;
    if (!el || !stageEl) {
      setDrag(null);
      return;
    }
    const rect = el.getBoundingClientRect();
    const box = stageEl.getBoundingClientRect();
    const next = nearestAnchor(
      { x: rect.left + rect.width / 2 - box.left, y: rect.top + rect.height / 2 - box.top },
      { w: box.width, h: box.height },
    );
    // Same anchor: dropping the offset lets the transform's own transition
    // carry it home. Another anchor changes the layout, so it is animated from
    // the release point (the layout effect above).
    if (next !== anchor) snapFrom.current = rect;
    setDrag(null);
    if (next !== anchor) onAnchor(next);
  };

  const Grip = vertical ? GripHorizontal : GripVertical;
  const style = drag ? { "--dock-dx": `${drag.dx}px`, "--dock-dy": `${drag.dy}px` } : undefined;

  return (
    <div
      ref={dockRef}
      class={`live-preview-dock at-${anchor}${vertical ? " is-vertical" : ""}${drag ? " is-dragging" : ""}`}
      style={style}
      role="toolbar"
      aria-label="Preview controls"
      aria-orientation={vertical ? "vertical" : "horizontal"}
    >
      <button
        type="button"
        class="live-preview-dock-grip"
        aria-label="Move controls"
        title="Drag to move · tap to send to the other side"
        onPointerDown={onGripDown}
        onPointerMove={onGripMove}
        onPointerUp={onGripUp}
        onPointerCancel={onGripUp}
        onKeyDown={(e) => {
          const next = anchorForKey(e.key);
          if (!next) return;
          e.preventDefault();
          moveTo(next);
        }}
        onClick={(e) => {
          // Keyboard activation (Enter/Space) has no pointer gesture behind it.
          if (e.detail === 0) moveTo(oppositeAnchor(anchor));
        }}
      >
        <Grip size={16} aria-hidden="true" />
      </button>
      <button
        type="button"
        class="zl-desk-act live-preview-act"
        onClick={onBack}
        disabled={!canGoBack(back)}
        aria-label="Back in preview"
        title={backTitle(back)}
      >
        <ArrowLeft size={16} aria-hidden="true" />
      </button>
      <button type="button" class="zl-desk-act live-preview-act" onClick={onReload} aria-label="Reload" title="Reload">
        <RotateCw size={16} aria-hidden="true" />
      </button>
      <ActionMenu
        open={menuOpen}
        onOpenChange={onMenu}
        icon={MoreHorizontal}
        label="Preview options"
        triggerClass="zl-desk-act live-preview-act"
        triggerSize={18}
        placement={anchor === "top" ? "down" : anchor === "bottom" ? "up" : "down"}
        align={anchor === "right" ? "end" : "start"}
        actions={[
          { id: "url", icon: Link, label: "Change URL", onClick: onChangeURL },
          { id: "tab", icon: ExternalLink, label: "Open in a new tab", onClick: onOpenTab },
          ...WIDTHS.map((w) => ({
            id: w.value,
            icon: w.icon,
            label: w.ariaLabel,
            active: w.value === width,
            check: true,
            onClick: () => onWidth(w.value),
          })),
        ]}
      />
      <span class="live-preview-bar-sep" aria-hidden="true" />
      <button
        type="button"
        class={`zl-desk-act live-preview-act${inspect ? " is-on" : ""}`}
        ref={inspectButtonRef}
        onClick={onInspect}
        disabled={loading}
        aria-pressed={inspect}
        aria-label="Inspect"
        title={inspect ? "Tap an element · tap here when done" : "Inspect — point at an element in the app"}
      >
        <MousePointerClick size={16} aria-hidden="true" />
      </button>
      {/* One slot, one size, whatever it says: the dock never changes shape
          under the thumb that has to tap Inspect again to end the mode. */}
      {inspect && !vertical ? (
        <span class="live-preview-dock-hint" role="status">Tap element</span>
      ) : (
        <button
          type="button"
          class={`live-preview-dock-write${vertical ? " is-icon" : ""}`}
          onClick={onWrite}
          disabled={loading}
          aria-label={hasSelection ? "Write about this element" : "Write to Moa"}
          title={hasSelection ? "Write about this element" : "Write to Moa"}
        >
          <PencilLine size={vertical ? 16 : 14} aria-hidden="true" />
          {!vertical && (hasSelection ? "About this" : "Write")}
        </button>
      )}
      <span class="live-preview-bar-sep" aria-hidden="true" />
      <button type="button" class="zl-desk-act live-preview-act" onClick={onClose} aria-label="Close preview" title="Close preview">
        <X size={16} aria-hidden="true" />
      </button>
    </div>
  );
}

// PreviewComposer — the conversation's own Composer, over the app. Its head
// says what the message will point at (or that it points at nothing) and holds
// the way out, inside the panel rather than floating above it.
function PreviewComposer({ sessionId, session, selected, onClose, onSent }) {
  const context = selected && previewReferenceContext(selected.ancestors);
  const label = selected?.text || selected?.tag || "Element";

  return (
    <section class="live-preview-composer" role="dialog" aria-label="Message the agent">
      <div class="live-preview-composer-head">
        {selected ? (
          <span class="live-preview-reference" title={`${label}${context ? ` · ${context}` : ""}`}>
            <MousePointerClick size={13} aria-hidden="true" />
            <span class="live-preview-reference-label">{label}</span>
            {context && <span class="live-preview-reference-context">{context}</span>}
          </span>
        ) : (
          <span class="live-preview-composer-title" />
        )}
        <button type="button" class="zl-desk-act live-preview-act live-preview-composer-close" onClick={onClose} aria-label="Close message composer">
          <X size={16} aria-hidden="true" />
        </button>
      </div>
      <Composer
        sessionId={sessionId}
        session={session}
        compact
        shortPlaceholder
        transformMessage={(text) => feedbackMessage(text, selected)}
        onSent={onSent}
      />
    </section>
  );
}
