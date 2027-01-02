import { render } from "preact";
import { useState, useEffect } from "preact/hooks";
import "./index.css";
import { ConversationScreen, PaneGridScreen, MobileConversationScreen, DesktopShell } from "./layout/index.js";
import { closeArtifactsOutsideView } from "./data/artifacts.js";
import { CommandPalette, ToastContainer, PulsePairingPanel, ArtifactsDrawer } from "./components/index.js";
import { QuickShell } from "./components/QuickShell/QuickShell.jsx";
import { isQuickShellOpen, subscribeQuickShellOpen, closeQuickShell } from "./data/quick-shell.js";
import { store, setState as setStoreState } from "./data/store.js";
import { allSessionIds } from "./data/tileTree.js";
import { useStore } from "./hooks/useStore.js";
import { togglePalette, closePalette } from "./data/palette.js";
import { navigate } from "./data/router.js";
import { isPulsePairingOpen, subscribePulsePairing, closePulsePairing } from "./data/pulse-pairing-panel.js";
import { hasBlockingOverlay, registerOverlay } from "./data/overlays.js";
import { globalPaletteContext, isDesktopGridShortcut, shouldLockMobileDocument } from "./data/app-layout.js";
import {
  hasRosterDeltaRevision, loadFullSessions, loadSessions, invalidateRoster, startPolling, stopPolling,
  startUsagePolling, stopUsagePolling,
} from "./data/session-actions.js";
import { loadEvents, openInbox } from "./data/events.js"; // wake-on-event
import { loadOwners } from "./data/owners.js";
import { loadProviderStatus } from "./data/providers.js";
import { startTasksSync, resumeTasksSync } from "./data/tasks.js";
import { startRememberedSecrets } from "./data/remembered-secrets.js";
import { TasksScreen } from "./components/Tasks/TasksScreen.jsx";
import { isMessageSearchShortcut, openMessageSearch } from "./data/message-search.js";
import { focusedSessionId } from "./data/selectors.js";
import { ForYouScreen } from "./components/ForYou/ForYou.jsx";
import { QuestionSheet } from "./components/ForYou/QuestionSheet.jsx";
import { loadForYou, reloadAfterChange as reloadForYou } from "./data/for-you.js";
import { IncomingCall } from "./components/IncomingCall/IncomingCall.jsx";
import { startCallRequestsSync, resumeCallRequestsSync, openCallRequestLink } from "./data/call-requests.js";
import { requestIdFromSearch } from "./data/call-requests-model.js";
import { VoiceCallScreen } from "./components/VoiceCall/VoiceCall.jsx";
import { adoptNativeCall } from "./data/voice-call-session.js";
import { loadModelCatalog, ensureModelCatalog } from "./data/model-catalog.js";
import { afterFastLinkOrInit, afterPendingInits, doubtSockets, getVersion, probeConnections, reconnectAll, syncConnections } from "./data/api.js";
import { watchForeground } from "./data/foreground.js";
import { watchLink } from "./data/connection.js";
import { loadUnsent } from "./data/unsent.js";
import { adoptBuild } from "./data/stale-build.js";
import { addToast } from "./data/notifications.js";
import { watchSecretSignal } from "./data/secret-signal.js";
import { refreshPushState, watchNativeVisibleSession } from "./data/push-client.js";
import { installOpenSessionNavigation, installNativeNavigation } from "./data/push-navigation.js";
import { openLinkedAnswer, watchAnswerNotices } from "./data/answer-notice.js";
import { installNativeBack } from "./data/native-back.js";
import { installShareNavigation, openShare, dismissShare } from "./data/share.js";
import { installNativeShareNavigation } from "./data/native-share.js";
import { shareIdFromLocation } from "./data/share-target.js";
import { detectShell, applyShell } from "./data/shell.js";
import {
  setMobile, autoFillTiles, autoSelectMobile, openSession, afterVisibilityChange, watchLanding,
} from "./data/tile-actions.js";

// Design galleries live in catalog-app.jsx and are served by `npm run catalog`.
// They are not imported here so they never enter the production bundle.

// view — selects the screen. Absence (or an unknown value) shows the conversation.
// `?view=grid` opens the pane grid. The value lives in the store (seeded from
// the URL) so the conversation ⇄ grid hop flips it in place via the router.

// watchAppForeground wires foreground/background + online lifecycle: pause
// polling while away; on return, keep what still works after a short absence
// and rebuild the rest.
export function watchAppForeground({
  onVersion = checkBuild,
  doc = globalThis.document,
  win = globalThis.window,
  now,
} = {}) {
  // Everything after a long absence (or when a short one turns out to have
  // broken the link): every socket may be dead, nothing on screen is fresh.
  const rebuild = () => {
    reconnectAll();
    startPolling();
    // When the client already holds a roster revision, /api/sessions is a
    // ~1 KB delta: start it (and /api/for-you) as soon as the socket handshake
    // proves a fast link (<=250ms), while still holding them behind init on a
    // weak high-latency mobile link (750ms RTT, 2.5 KB/s) so init never shares
    // a narrow pipe.
    const fastSidebar = hasRosterDeltaRevision();
    if (fastSidebar) {
      afterFastLinkOrInit("foreground-sidebar", () => {
        if (doc.visibilityState !== "visible") return;
        loadSessions();
        reloadForYou();
      });
    }
    afterPendingInits("foreground", () => {
      if (doc.visibilityState !== "visible") return;
      if (!fastSidebar) {
        loadSessions();
        reloadForYou();
      }
      loadEvents(); // wake-on-event: an event may have arrived while away
      loadProviderStatus();
      resumeTasksSync({ skipGreetingRoster: true });
      resumeCallRequestsSync();
      loadOwners();
      // Also restarts the usage timer, and refreshes immediately so the
      // status line is not showing a number from before the app was hidden.
      startUsagePolling();
      // Retry a catalog that never arrived; a ready one costs nothing.
      ensureModelCatalog();
      // Returning to a backgrounded PWA is when a user expects to see the
      // interface that was deployed meanwhile, and on iOS it is the only
      // moment an installed app re-reads anything at all. A deploy restarts
      // the server and closes every socket, so a short absence across one
      // fails its probe and lands here too.
      getVersion().then(onVersion).catch(() => {});
    });
  };
  let returns = 0;
  const stopWatching = watchForeground({
    doc,
    win,
    ...(now ? { now } : {}),
    onHide: () => {
      stopPolling();
      // Without this the usage timer kept polling every minute in the
      // background: battery and data spent on a screen nobody is looking at.
      stopUsagePolling();
    },
    onReturn: ({ short }) => {
      const current = ++returns;
      afterVisibilityChange();
      // A call started while the page was away (from CarPlay) shows here
      // too; one already shown is left alone.
      adoptNativeCall();
      if (!short) {
        rebuild();
        return;
      }
      // A few seconds away: the sockets delivered whatever changed, if they
      // still work. The polled lists were read under one period ago, so
      // their cadence simply resumes.
      probeConnections().then((alive) => {
        if (current !== returns || doc.visibilityState !== "visible") return;
        if (!alive) {
          rebuild();
          return;
        }
        startPolling({ resume: true });
        startUsagePolling({ resume: true });
        resumeTasksSync({ keep: true });
        resumeCallRequestsSync({ keep: true });
      });
    },
  });
  const onOnline = () => {
    if (doc.visibilityState !== "visible") return;
    returns++;
    reconnectAll();
    const fastSidebar = hasRosterDeltaRevision();
    if (fastSidebar) {
      afterFastLinkOrInit("online-sidebar", () => {
        if (doc.visibilityState !== "visible") return;
        loadSessions();
        reloadForYou();
      });
    }
    afterPendingInits("online", () => {
      if (doc.visibilityState !== "visible") return;
      startPolling();
      if (!fastSidebar) {
        loadSessions();
        reloadForYou();
      }
      resumeTasksSync({ skipGreetingRoster: true });
      resumeCallRequestsSync();
      startUsagePolling();
      ensureModelCatalog();
    });
  };
  win?.addEventListener?.("online", onOnline);
  return () => {
    stopWatching();
    win?.removeEventListener?.("online", onOnline);
  };
}

// checkBuild reacts to a /api/version response: reload when the page is running
// a bundle the server has replaced, and fall back to telling the user when even
// a cache-busting reload came back stale (on iOS only closing the app from the
// app switcher clears its memory cache).
function checkBuild(result) {
  adoptBuild(result, {
    onStale: () => addToast({
      title: "New version available",
      detail: "Close moa from the app switcher and open it again",
      type: "info",
    }),
  });
}

// useBootstrap wires the app to the data engine: session loading, polling,
// version, mobile breakpoint, and foreground/background lifecycle. Ported from
// the old SPA's App (pkg/serve/frontend/src/app.jsx).
export function useBootstrap() {
  const [version, setVersion] = useState(null);

  // Warm notification taps use the same openSession behavior as a cold
  // ?session= deep link, waiting for the authoritative initial session list.
  useEffect(() => installOpenSessionNavigation(), []);
  // The native app opens a tapped notification's session in this page when it is
  // already loaded, instead of reloading it (which would lose a draft).
  useEffect(() => installNativeNavigation(), []);
  useEffect(() => watchAnswerNotices(), []);
  // The Android app asks the page what its Back button should do.
  useEffect(() => installNativeBack(), []);
  useEffect(() => watchSecretSignal(), []);
  useEffect(() => watchLink({ onOffline: doubtSockets }), []);
  useEffect(() => { loadUnsent(); }, []);

  // Something shared into moa from another app arrives twice by design: the
  // service worker messages a live window, and its 303 redirect navigates to
  // ?share=<id> for a cold start. Both paths land in openShare, which takes
  // each id only once.
  useEffect(() => installShareNavigation(), []);
  useEffect(() => installNativeShareNavigation(), []);

  // Mobile breakpoint → setMobile. The App below decides whether the current
  // view owns document scrolling: galleries need native document scroll while
  // the mobile conversation keeps its dedicated internal scroller.
  useEffect(() => {
    const mq = window.matchMedia("(max-width: 768px)");
    const handler = (e) => {
      setMobile(e.matches);
    };
    handler(mq);
    mq.addEventListener("change", handler);
    return () => {
      mq.removeEventListener("change", handler);
      document.documentElement.classList.remove("mobile-locked");
    };
  }, []);

  // Version poll: state changes at most once per six-hour server cache window;
  // retry 60s on failure, refresh every 6h. The same response also carries the
  // build id of the bundle the server is serving, which is checked on every
  // poll — a client running superseded code should not have to wait six hours
  // (see data/stale-build.js).
  useEffect(() => {
    let retry;
    const refresh = () => getVersion().then((v) => {
      setVersion(v);
      checkBuild(v);
    }).catch(() => {
      retry = setTimeout(refresh, 60 * 1000);
    });
    refresh();
    const timer = setInterval(refresh, 6 * 60 * 60 * 1000);
    return () => { clearInterval(timer); clearTimeout(retry); };
  }, []);

  // Initial session load + selection, polling.
  useEffect(() => {
    let mounted = true;
    let cancelIdle = null;
    const bootView = store.get().view;
    const bootParams = new URLSearchParams(location.search);
    const bootInbox = bootParams.get("inbox") === "1";
    const includeIds = [...new Set([bootParams.get("session"), ...allSessionIds(store.get().tileTree)].filter(Boolean))];
    if (bootView === "foryou") loadForYou();
    if (bootView === "tasks") startTasksSync(invalidateRoster, { full: true });
    if (bootInbox) loadEvents();
    // Both lists before deciding between the empty state and a landing: a
    // live child only points at its owner once the owners have answered.
    // loadOwners never rejects — a failed owners load lands as before.
    // The owners are read with the first roster and again on return, like the
    // model catalog: an owner is created by hand and their number is one per
    // project, so nothing is gained by polling them on a timer of their own.
    Promise.all([loadSessions({ lite: true, includeIds }), loadOwners()])
      .then(() => {
        if (!mounted) return; // unmounted mid-flight: don't touch the store/view
        const params = new URLSearchParams(location.search);
        const wanted = params.get("session");
        const wantedInbox = params.get("inbox") === "1";
        const wantedCall = requestIdFromSearch(location.search);
        const wantedShare = shareIdFromLocation(location.search);
        let stripped = false;
        if (wanted && openSession(wanted)) {
          // Strip only ?session= (a one-shot deep-link that must not re-pin on
          // refresh) while preserving ?view= so a `?view=grid&session=X` link
          // keeps the URL in sync with the store's seeded view.
          params.delete("session");
          stripped = true;
          openLinkedAnswer(params, wanted);
        } else if (store.get().isMobile) {
          autoSelectMobile();
        } else {
          autoFillTiles();
        }
        if (wantedCall) {
          // A one-shot link from the call notification, like ?session=.
          openCallRequestLink(wantedCall);
          params.delete("call_request");
          stripped = true;
        }
        if (wantedInbox) {
          openInbox();
          params.delete("inbox");
          stripped = true;
        }
        // The share picker opens after the roster is loaded, because the
        // question it asks IS the session list. Stripped like ?session=: a
        // refresh must not re-open a picker for a share already placed.
        if (wantedShare) {
          openShare(wantedShare);
          params.delete("share");
          stripped = true;
        }
        if (stripped) {
          const qs = params.toString();
          history.replaceState({}, "", qs ? `${location.pathname}?${qs}` : location.pathname);
        }
      })
      .catch(() => {})
      .finally(() => {
        if (!mounted) return;
        setStoreState({ sessionsLoaded: true });
        // A call the iOS app kept through a reload shows again, named.
        adoptNativeCall();
        afterPendingInits("bootstrap", () => {
          if (!mounted) return;
          if (bootView !== "foryou") loadForYou();
          if (!document.hidden) startUsagePolling();
          // The model catalog is what turns a backend effort into the position
          // the thinking meters draw, so it is loaded on open instead of
          // waiting for someone to open a model selector. No polling: it only
          // changes when the server does.
          loadModelCatalog();
          startRememberedSecrets();
          if (!bootInbox) loadEvents();
          loadProviderStatus();
          if (bootView !== "tasks") startTasksSync(invalidateRoster);
          const onIdle = globalThis.requestIdleCallback
            ? (fn) => { const id = globalThis.requestIdleCallback(fn, { timeout: 1000 }); return () => globalThis.cancelIdleCallback?.(id); }
            : (fn) => { const id = setTimeout(fn, 200); return () => clearTimeout(id); };
          cancelIdle = onIdle(() => { if (mounted && store.get().sessionsIncomplete) loadFullSessions(); });
        });
      });
    startPolling();
    // Owners asking to talk: a call rings for seconds, so its card never waits.
    startCallRequestsSync();
    // Reconcile the browser's actual push state on load (/next relies on the
    // root /sw.js, no SW registration here). Guarded internally for unsupported.
    refreshPushState();
    const stopNativeVisible = watchNativeVisibleSession();
    return () => {
      cancelIdle?.();
      stopNativeVisible();
      mounted = false;
      stopPolling();
      stopUsagePolling();
      syncConnections([]); // tear down every live WS + pending reconnect
    };
  }, []);

  // Foreground/background + online lifecycle: pause polling while away; on
  // return, keep what still works after a short absence and rebuild the rest.
  useEffect(() => watchAppForeground({ onVersion: checkBuild }), []);

  // Re-fill tiles / re-select mobile when the layout, the session count or the
  // set of live conversations changes (watchLanding).
  useEffect(() => watchLanding(), []);

  // ⌘K / Ctrl+K — global command-palette toggle. Active in every view.
  // The chord always works, even inside the composer textarea (spec §6): we
  // never gate on the focus target, so ⌘K opens/closes from anywhere. esc is
  // handled inside the palette itself (this only owns the open chord).
  useEffect(() => {
    const onKey = (e) => {
      if ((e.metaKey || e.ctrlKey) && (e.key === "k" || e.key === "K")) {
        // Defer to a higher-layer overlay (model/settings popover, etc.): don't
        // open the palette underneath it (spec §6). The palette closing itself
        // still works because it owns esc; ⌘K when the palette is the top layer
        // toggles it (it never registers as a blocking overlay).
        if (hasBlockingOverlay() && !store.get().paletteOpen) return;
        e.preventDefault();
        togglePalette("search");
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  // ⌘F / Ctrl+F — search the open conversation instead of the page, which
  // only holds the part of it the stream has loaded. Desktop conversation only,
  // and never under another layer (palette, sheet, popover).
  useEffect(() => {
    const onKey = (e) => {
      const state = store.get();
      const id = focusedSessionId(state);
      if (!id || !isMessageSearchShortcut(e, state, hasBlockingOverlay())) return;
      e.preventDefault();
      openMessageSearch(id);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  // ⌘G / Ctrl+G — the grid button advertises this desktop shortcut. Keep it
  // below transient overlays, and leave the mobile drawer's keyboard entirely
  // alone even when a hardware keyboard is attached.
  useEffect(() => {
    const onKey = (e) => {
      const state = store.get();
      if (!isDesktopGridShortcut(e, state, hasBlockingOverlay())) return;
      e.preventDefault();
      if (state.view !== "grid") navigate("grid");
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  return version;
}

// GlobalPairingPanel — the Pulse pairing Sheet, mounted ONCE next to
// GlobalPalette so the ⌘K "Pair Pulse…" action can open it over any real
// screen. Open state lives in the pulse-pairing-panel controller (a small
// global pub/sub, not the session store — pairing is device-wide).
function GlobalPairingPanel() {
  const [open, setOpen] = useState(isPulsePairingOpen());
  useEffect(() => subscribePulsePairing(setOpen), []);
  return <PulsePairingPanel open={open} onClose={closePulsePairing} />;
}

// GlobalQuickShell — the Quick terminal sheet, mounted once like the pairing
// panel. Its state is ephemeral: closing forgets it (data/quick-shell.js).
function GlobalQuickShell() {
  const [open, setOpen] = useState(isQuickShellOpen());
  useEffect(() => subscribeQuickShellOpen(setOpen), []);
  return <QuickShell open={open} onClose={closeQuickShell} />;
}

// GlobalPalette — the ⌘K command palette, mounted ONCE here so it's global
// to conversation / grid / mobile (outside the view switch). It subscribes to
// the store for open state + context derivation: context is the current view
// (grid vs mobile vs conversation) and focusedPane is the grid's focused tile's
// 1-based index (null off the grid). The palette reads the session list from
// the store itself, so this only supplies open/close + chassis context.
function GlobalPalette() {
  const open = useStore((s) => s.paletteOpen);
  const context = useStore(globalPaletteContext);
  const focusedPane = useStore((s) => {
    if (globalPaletteContext(s) !== "grid") return null;
    const ids = allTileIdsSafe(s.tileTree);
    const idx = ids.indexOf(s.focusedTile);
    return idx >= 0 ? idx + 1 : null;
  });
  const initialStep = useStore((s) => s.paletteStep);

  return (
    <CommandPalette
      open={open}
      onClose={closePalette}
      context={context}
      focusedPane={focusedPane}
      initialStep={initialStep}
    />
  );
}

// GlobalSharePicker — the destination picker for something shared INTO moa
// (data/share.js). It is the palette's search step with one verb, mounted
// SEPARATELY from GlobalPalette so a share arriving while ⌘K is open does not
// fight it for the same open flag: the share is a question with an answer
// pending, and it sits on top.
function GlobalSharePicker() {
  const share = useStore((s) => s.share);
  const context = useStore(globalPaletteContext);
  const ready = share.status === "ready";
  // While the picker is up it IS the top layer: ⌘K must not open the command
  // palette underneath a question that is still waiting for an answer.
  useEffect(() => (ready ? registerOverlay("share-picker") : undefined), [ready]);
  if (!ready) return null;
  return (
    <CommandPalette
      open
      onClose={dismissShare}
      context={context}
      initialStep="search"
      share={share}
    />
  );
}

// allTileIdsSafe — DFS tile order without importing tileTree's helper twice
// (findTile is already imported for other derivations); a tiny local walk keeps
// the focusedPane derivation self-contained.
function allTileIdsSafe(tree) {
  if (!tree) return [];
  if (tree.type === "tile") return [tree.id];
  return tree.children.flatMap(allTileIdsSafe);
}

// App — routes to the selected screen. Conversation is the default; `?view=grid`
// is the pane grid. Design galleries are a separate catalog-app, not this one.
function App() {
  const version = useBootstrap();
  const isMobile = useStore((s) => s.isMobile);
  const view = useStore((s) => s.view);

  // Every mobile surface supplies its own app scroller, irrespective of a
  // stale grid URL, so document scrolling must stay locked for all of them.
  useEffect(() => {
    document.documentElement.classList.toggle("mobile-locked", shouldLockMobileDocument({ isMobile }));
  }, [isMobile]);

  // Desktop only: the phone's Tasks and For you are sheets over a session, so
  // the drawer's owner is still the screen behind them.
  useEffect(() => {
    if (!isMobile) closeArtifactsOutsideView(view);
  }, [isMobile, view]);

  if (isMobile) {
    return (
      <>
        <MobileConversationScreen version={version} />
        <GlobalPalette />
        <GlobalSharePicker />
        <GlobalPairingPanel />
        <GlobalQuickShell />
        <ArtifactsDrawer />
        <QuestionSheet />
        {/* The phone's call screen, over everything while a call is shown. */}
        <VoiceCallScreen />
        <IncomingCall />
        <ToastContainer />
      </>
    );
  }
  return (
    <>
      <DesktopShell version={version}>
        {view === "grid" ? <PaneGridScreen /> : view === "tasks" ? <TasksScreen /> : view === "foryou" ? <ForYouScreen /> : <ConversationScreen />}
      </DesktopShell>
      <GlobalPalette />
      <GlobalSharePicker />
      <GlobalPairingPanel />
        <GlobalQuickShell />
      {/* Artifacts — ONE shared drawer for conversation and grid, mounted
          globally so switching screens never duplicates or loses a reader. */}
      <ArtifactsDrawer />
      <QuestionSheet />
      <IncomingCall />
      <ToastContainer />
    </>
  );
}

// Which shell this is decided before the first paint: the level it grants is
// read by CSS, and a class arriving later would show the base layout for a
// frame and then move everything. It cannot change while running.
applyShell(detectShell());

const root = typeof document !== "undefined" ? document.getElementById?.("root") : null;
if (root) render(<App />, root);
