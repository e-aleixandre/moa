import { useState, useEffect, useLayoutEffect, useRef, useCallback } from "preact/hooks";
import { SessionLoading } from "../../../components/SessionLoading/SessionLoading.jsx";
import { RememberedSheet } from "../../../components/RememberedSecrets/RememberedSecrets.jsx";
import { updateSession, store } from "../../../data/store.js";
import { ownersSlice } from "../../../data/owners.js";
import { useStore } from "../../../hooks/useStore.js";
import { projectStream, selectLiveTrayAgents } from "../../../data/stream-model.js";
import { streamSession } from "../../../data/history-window.js";
import { rosterSessions } from "../../../data/roster.js";
import { focusedSessionId } from "../../../data/selectors.js";
import { openSession, setActiveSession, leavePlaces } from "../../../data/tile-actions.js";
import { openDrawer, closeDrawer, setDrawerProjectCollapsed, setSectionCollapsed, setSidebarMode } from "../../../data/drawer.js";
import { closeOwner, createOwner, openOwnerConversation } from "../../../data/owners.js";
import { callOwner } from "../../../data/voice-call-session.js";
import { isPlaceView } from "../../../data/places.js";
import { openPalette } from "../../../data/palette.js";
import { openPersistedSubagent, openBashJob, closeSession, deleteSession, resumeSession, rewindToMessage, stopRun } from "../../../data/session-actions.js";
import { addToast } from "../../../data/notifications.js";
import { dismissEvent, dismissSource, inboxPendingCount, openEventSession, openInbox, retryEvents, routeEvent, routeEventToNewSession, routeEventToOwner } from "../../../data/events.js";
import { pendingPromptsTail } from "../../Stream/pending-prompts.jsx";
import { PermissionPrompt, McpBanner, GlobalSettings } from "../../../components/index.js";
import { MobileEmptyState } from "./MobileEmptyState.jsx";
import { LivePreview } from "../../../components/LivePreview/LivePreview.jsx";
import { MobileComposer } from "../MobileComposer/MobileComposer.jsx";
import { MobileChrome } from "../MobileChrome/MobileChrome.jsx";
import { MessageSearchBar } from "../../../components/MessageSearch/MessageSearchBar.jsx";
import { closeMessageSearch, openMessageSearch } from "../../../data/message-search.js";
import { SessionDrawer } from "../SessionDrawer/SessionDrawer.jsx";
import { MobileSheet } from "../MobileSheet/MobileSheet.jsx";
import { SessionPanel } from "../../../components/index.js";
import { NewOwnerDialog } from "../../../components/Owners/NewOwnerDialog.jsx";
import { panelAccessibleName, sessionPanelBack, sessionPanelView, closeSessionPanel, toggleSessionPanel, openSessionPanel, taskPanelPage } from "../../../data/session-panel.js";
import { tasksSlice } from "../../../data/tasks.js";
import { attentionCount } from "../../../data/schedule-model.js";
import { openTasksView, closeTasksView } from "../../../data/tasks-view.js";
import { openForYouView } from "../../../data/for-you.js";
import { openQuickShell } from "../../../data/quick-shell.js";
import { openSettingsView, closeSettingsView } from "../../../data/settings-view.js";
import { MobileForYouView } from "../../../components/ForYou/ForYou.jsx";
import { SessionForYouSheet, useSessionForYou } from "../../../components/ForYou/SessionForYou.jsx";
import { sessionForYouSheetFor, setSessionForYouSheet } from "../../../data/for-you-session.js";
import { PinnedTaskLine } from "../../../components/Tasks/PinnedTaskLine.jsx";
import { AsyncAskPin } from "../../../components/AskUserCard/AsyncAskPin.jsx";
import { MobileTasksView } from "../../../components/Tasks/MobileTasksView.jsx";
import { cacheAlertLabel } from "../../../data/cache-usage.js";
import { consumeProviderSettings, subscribeProviderSettings } from "../../../data/providers.js";
import { SecretBatch } from "../../../components/SecretBatch/SecretBatch.jsx";
import { RewindTimeline } from "../../RewindTimeline/RewindTimeline.jsx";
import { EarlierBranches } from "../../EarlierBranches/EarlierBranches.jsx";
import { MobileStream } from "./MobileStream.jsx";
import { MobileSubagentView } from "./MobileSubagentView.jsx";
import { MobileBashJobView } from "./MobileBashJobView.jsx";
import { MobileInboxView } from "./MobileInboxView.jsx"; // wake-on-event
import { LiveBar } from "../../LiveBar/LiveBar.jsx";
import { useEdgeSwipeDrawer } from "../../../hooks/useEdgeSwipeDrawer.js";
import { selectMobileChrome } from "./chrome.js";
import "./MobileConversationScreen.css";

// MobileConversationScreen — the CONNECTED root container of the mobile
// conversation screen. It subscribes to the store, derives the focused (active)
// session, projects its stream, and passes real props down to the SHARED
// content components (via MobileStream) + the REAL Composer + the persistent
// mobile chrome (MobileStatusLine, hosted inside MobileComposer).
//
// There is no header bar and no session tab bar. The screen is a column: the
// transcript takes the space, then the ephemeral activity now-line
// (LiveBar) while the agent works, then the composer with the status line
// under it. Two things float over that column: the header's three capsules at
// the top (MobileChrome — sessions, this session's name, new session) and
// whatever overlay is open.
//
// The screen owns only the OVERLAYS it opens (the SessionDrawer, the session
// panel and the RewindTimeline) and the store→props wiring. Model/thinking and
// permissions live behind the status line's doors (MobileStatusLine); what the
// session IS and what it HAS DONE lives in the session panel, opened by the
// name at the top or by the context ring (on its Usage page) — the same doors,
// the same controller and the same component as the desktop dossier, hosted as
// a bottom sheet because that is this density's drawer. Global settings
// (notifications) live behind the SessionDrawer footer. All reuse the real
// shared components.
//
// Architecture (OPTION B): the mobile screen reuses the desktop's data
// projection (projectStream) and shared components; the only divergence is the
// mobile layout chrome (MobileStream renders the SAME tool-group card, just
// denser). No data logic is duplicated. The mock specimen used by the design
// gallery lives in mobile-gallery.jsx (see MobileConversationSpecimen).

export function mobileFocusedSession(state, forceMobile = false) {
  const id = forceMobile ? state.activeSession || null : focusedSessionId(state);
  return { id, session: id ? state.sessions[id] || null : null };
}

// A conversation chosen from the drawer replaces whatever place is open under
// it, in the same movement as the drawer sliding away.
function leaveAndCloseDrawer() {
  leavePlaces();
  closeDrawer();
}

export function selectMobileDrawerSession(session, { resume, activate, close }) {
  if (!session) return Promise.resolve();
  if (session.state !== "saved") {
    activate(session.id);
    close();
    return Promise.resolve();
  }
  return resume(session.id)
    .then(close)
    .catch(() => {});
}

export function MobileConversationScreen({ version = null, forceMobile = false }) {
  const drawerOpen = useStore((s) => s.drawerOpen);
  const place = useStore((s) => s.inboxOpen ? "events" : isPlaceView(s.view) ? s.view : null);
  const activeSession = useStore((s) => mobileFocusedSession(s, forceMobile).session);
  const panelOpen = useStore((s) => sessionPanelView(s, mobileFocusedSession(s, forceMobile).id).open);
  const placeSub = useStore((s) => s.placeSub);
  // At the root of a place the edge opens the drawer, as in a conversation; a
  // page inside a place owns it for going back.
  const hasPushedView = !!(activeSession?.viewingSubagent || activeSession?.viewingBashJob || (place && placeSub));
  const drawerGesture = useEdgeSwipeDrawer({
    open: drawerOpen,
    // A pushed view owns this edge for back navigation; modal surfaces own
    // their interaction too. The drawer gesture belongs only to conversation.
    enabled: !hasPushedView && !panelOpen && !activeSession?.previewOpen,
    onOpen: () => openDrawer("list"),
    onClose: closeDrawer,
  });
  // Keep the transcript or expanded owners mounted, but give the new place
  // the keyboard. Settings already focuses its own page title.
  const bodyRef = useRef(null);
  const returnFocus = useRef(null);
  useLayoutEffect(() => {
    const active = document.activeElement;
    if (place) {
      if (bodyRef.current.contains(active)) returnFocus.current = active;
      drawerGesture.surfaceRef.current.querySelector(".minbox.is-place")?.focus({ preventScroll: true });
    } else {
      if (active === document.body) returnFocus.current?.focus({ preventScroll: true });
      returnFocus.current = null;
    }
  }, [place]);
  return (
    <div class={drawerGesture.dragging ? "mconv is-dragging-drawer" : "mconv"} ref={drawerGesture.surfaceRef} {...drawerGesture.swipeBind}>
      <div ref={bodyRef} style={{ display: "contents" }} inert={place ? true : undefined}>
        <MobileConversationBody forceMobile={forceMobile} />
      </div>
      <MobileSessionChrome place={place} version={version} forceMobile={forceMobile} drawerPanelRef={drawerGesture.panelRef} />
    </div>
  );
}

function MobileConversationBody({ forceMobile = false }) {
  const session = useStore((s) => mobileFocusedSession(s, forceMobile).session);
  const activeId = useStore((s) => mobileFocusedSession(s, forceMobile).id);
  const loaded = useStore((s) => s.sessionsLoaded);
  const usage = useStore((s) => s.usage);
  const chrome = useStore((s) => selectMobileChrome(s, forceMobile));
  // The session panel is a peer of the drawer here, not a child of the status
  // line: it is opened from the name AND from the ring, and an overlay owned by
  // one of its doors would unmount with it.
  const panel = useStore((s) => sessionPanelView(s, activeId));

  const [rewindOpen, setRewindOpen] = useState(false);
  const [secretAliases, setSecretAliases] = useState(null);
  const [swipeParentMounted, setSwipeParentMounted] = useState(false);
  const onSwipeDraggingChange = useCallback((dragging) => {
    setSwipeParentMounted((mounted) => mounted === dragging ? mounted : dragging);
  }, []);

  // --- Live Dock (SUBAGENTS-PERSISTENT-SPEC) ---
  // The dock is the permanent home for live ASYNC work (async subagents + bash)
  // above the composer ("async in the dock, sync inline").
  const liveAgents = useStore((s) => selectLiveTrayAgents(activeId ? s.sessions[activeId] : null, rosterSessions(s.sessions), ownersSlice(s).list));
  // Keyboard open → the dock folds to its compact bar (writing wins, §1.5). We
  // detect the soft keyboard by a large shrink of visualViewport vs the layout
  // viewport, the standard heuristic (no dedicated API).
  const [kbdOpen, setKbdOpen] = useState(false);
  useEffect(() => {
    const vv = typeof window !== "undefined" && window.visualViewport;
    if (!vv) return;
    let frame = null;
    let settleTimer = null;
    const sync = () => setKbdOpen(window.innerHeight - vv.height > 150);
    // Safari can report its final visual-viewport height a frame or two after
    // it sends the event, especially when an installed PWA returns foreground.
    // Sample both immediately and after that settle period so the Live Dock is
    // not left compact after the keyboard is gone.
    const scheduleSync = () => {
      sync();
      if (frame !== null) cancelAnimationFrame(frame);
      if (settleTimer !== null) clearTimeout(settleTimer);
      frame = requestAnimationFrame(sync);
      settleTimer = setTimeout(sync, 180);
    };
    const onVisibility = () => {
      if (document.visibilityState === "visible") scheduleSync();
    };
    vv.addEventListener("resize", scheduleSync);
    vv.addEventListener("scroll", scheduleSync);
    window.addEventListener("resize", scheduleSync);
    window.addEventListener("orientationchange", scheduleSync);
    document.addEventListener("visibilitychange", onVisibility);
    scheduleSync();
    return () => {
      vv.removeEventListener("resize", scheduleSync);
      vv.removeEventListener("scroll", scheduleSync);
      window.removeEventListener("resize", scheduleSync);
      window.removeEventListener("orientationchange", scheduleSync);
      document.removeEventListener("visibilitychange", onVisibility);
      if (frame !== null) cancelAnimationFrame(frame);
      if (settleTimer !== null) clearTimeout(settleTimer);
    };
  }, []);

  const onSelectFromDrawer = (id) => selectMobileDrawerSession(store.get().sessions[id], {
    resume: resumeSession,
    activate: setActiveSession,
    close: leaveAndCloseDrawer,
  });
  // Creating a session is the palette's job on every width now. On a phone the
  // palette IS a bottom sheet, so this is the same gesture it always was --
  // it just no longer arrives at a second copy of the same screen.
  const onNew = () => { closeDrawer(); openPalette("create"); };

  useEffect(() => { setRewindOpen(false); }, [activeId]);
  useEffect(() => { setSecretAliases(null); }, [activeId]);

  let body;
  if (!loaded) {
    body = <SessionLoading />;
  } else if (!session) {
    body = (
      <MobileEmptyState
        chrome={chrome}
        onOwner={openOwnerConversation}
        onSelect={onSelectFromDrawer}
        onNew={onNew}
        onQuick={openQuickShell}
      />
    );
  } else {
    // While the reader is in the past, the stream draws the window, not the live tail.
    const streamView = streamSession(session);
    const blocks = projectStream(streamView);
    const blocking = session.untrustedMcp || session.pendingPerm;
    const conversation = (
      <>
        <MobileStream
          key={session.id}
          session={streamView}
          blocks={blocks}
          // Rewind lives on the waypoints themselves now, not behind a door in
          // the status line: the mark is ON the message you want to go back to,
          // so "rewind to where" is answered by the tap. The full timeline
          // (assistant turns too, and existing branches) is still one link away
          // inside the confirmation — this is its only door on mobile.
          rewind={{
            to: (msgId, options) => rewindToMessage(session.id, msgId, options),
            openTimeline: () => setRewindOpen(true),
            disabled: session.state === "running" || session.state === "permission",
          }}
          lead={<EarlierBranches sessionId={session.id} empty={!(session.messages?.length > 0)} initReceived={!!session.initReceived} onOpen={() => setRewindOpen(true)} />}
          onOpenSubagent={(id) => openPersistedSubagent(session.id, id)}
          tail={pendingPromptsTail(session)}
        />
        {blocking && (
          <div class="mconv-blocking">
            {session.untrustedMcp && <McpBanner key={session.id} sessionId={session.id} />}
            {session.pendingPerm && <PermissionPrompt key={session.id} session={session} />}
          </div>
        )}
        {/* One bar of live work between the transcript and the composer: the
            foreground run owns the sentence, the background takes it only
            when the foreground is silent, and the tally is the door to the
            panel. While the keyboard is up the panel stays shut (writing
            wins) without losing the stored preference. Inside the dock, so
            the fade stretches over the bar the way the catalogue drew it. */}
        <MobileComposer key={session.id} session={session} usage={usage} onSecret={setSecretAliases}>
          {/* What this session asked of you, pinned where you would answer
              it, in the gap above the live bar. */}
          <AsyncAskPin phone session={session} />
          <PinnedTaskLine
            phone
            sessionId={session.id}
            onOpenTask={(id) => openSessionPanel(session.id, taskPanelPage(id))}
          />
          <LiveBar
            key={session.id}
            session={session}
            agents={liveAgents}
            open={!!session.dockOpen}
            onToggle={(next) => updateSession(session.id, { dockOpen: next })}
            onOpen={(id, kind) => (kind === "session"
              ? openSession(id)
              : kind === "bash"
                ? openBashJob(session.id, id)
                : openPersistedSubagent(session.id, id))}
            onStop={() => stopRun(session.id).catch(() => {})}
            forceCompact={kbdOpen}
          />
        </MobileComposer>
      </>
    );
    if (session.viewingSubagent) {
      // The subagent view takes over the whole conversation surface (below
      // the header/strip), pushed full-screen. onBack clears viewingSubagent.
      body = (<>
        {swipeParentMounted && <div class="mconv-swipe-parent" aria-hidden="true" inert>{conversation}</div>}
        <MobileSubagentView
          key={session.viewingSubagent}
          session={session}
          jobId={session.viewingSubagent}
          onBack={() => updateSession(session.id, { viewingSubagent: null })}
          onDraggingChange={onSwipeDraggingChange}
        />
      </>);
    } else if (session.viewingBashJob) {
      // Same full-screen push for a background bash job's read-only view — the
      // dock's other openable row. Mutually exclusive with the subagent view by
      // construction (opening one clears the other).
      body = (<>
        {swipeParentMounted && <div class="mconv-swipe-parent" aria-hidden="true" inert>{conversation}</div>}
        <MobileBashJobView
          key={session.viewingBashJob}
          session={session}
          jobId={session.viewingBashJob}
          onBack={() => updateSession(session.id, { viewingBashJob: null })}
          onDraggingChange={onSwipeDraggingChange}
        />
      </>);
    } else {
      body = conversation;
    }
  }

  return (
    <>
      {body}
      {session && (
        <MobileSheet
          open={panel.open}
          onClose={closeSessionPanel}
          onBack={sessionPanelBack(panel.page, panel.direct)}
          title={panelAccessibleName(session, panel.page)}
          bare
        >
          <SessionPanel
            session={session}
            usage={usage}
            open={panel.open}
            page={panel.page}
            direct={panel.direct}
            variant="sheet"
          />
        </MobileSheet>
      )}
      {session && (
        <MobileSheet
          open={secretAliases !== null}
          onClose={() => setSecretAliases(null)}
          title="Send secrets"
          scope="private"
        >
          <SecretBatch
            open={secretAliases !== null}
            sessionId={session.id}
            aliases={secretAliases || []}
            onClose={() => setSecretAliases(null)}
          />
        </MobileSheet>
      )}
      {session && (
        <RewindTimeline
          open={rewindOpen}
          onClose={() => setRewindOpen(false)}
          sessionId={session.id}
        />
      )}
      {session && (
        <LivePreview
          sessionId={session.id}
          open={!!session.previewOpen}
          onClose={() => updateSession(session.id, { previewOpen: false })}
        />
      )}
    </>
  );
}

function MobileSessionChrome({ place, version, forceMobile = false, drawerPanelRef }) {
  const chrome = useStore((s) => selectMobileChrome(s, forceMobile));
  const panel = useStore((s) => sessionPanelView(s, chrome.activeId));
  // The alarm of the session being read, for its own capsule. Read from the
  // store rather than from `chrome` so it tracks the live cache summary.
  const cacheAlert = useStore((s) => cacheAlertLabel(s.sessions?.[chrome.activeId]));
  // A PLACE (For you, Events, Tasks, Settings) is opened under the drawer in
  // the same movement as the drawer closes: one motion, no handoff. What goes
  // ON TOP of the conversation (the palette, New owner) is another overlay,
  // and two of those on screen at once is what the HANDOFF in SessionDrawer
  // avoids: the drawer closes first, and its pending flag is consumed in
  // onClosed once the leave animation has settled.
  const newPendingRef = useRef(false);
  const searchPendingRef = useRef(false);
  // New owner is the same handoff: the drawer closes, then its bottom sheet
  // rises. Two sheets on screen at once is exactly what this avoids.
  const [newOwnerOpen, setNewOwnerOpen] = useState(false);
  const newOwnerPendingRef = useRef(false);
  const setDrawerOpen = (next) => (next ? openDrawer("list") : closeDrawer());
  const onSelectFromDrawer = (id) => selectMobileDrawerSession(store.get().sessions[id], {
    resume: resumeSession,
    activate: setActiveSession,
    close: leaveAndCloseDrawer,
  });
  const onNewFromDrawer = () => {
    newPendingRef.current = true;
    closeDrawer();
  };
  // Search is the same handoff as New session: the drawer closes and the
  // palette takes over as a bottom sheet. Without this the sidebar's search
  // door rendered inert on the phone -- a control that looks like a control
  // and does nothing, which is worse than the filter field it replaced.
  const onSearchFromDrawer = () => {
    searchPendingRef.current = true;
    closeDrawer();
  };
  const onSettingsFromDrawer = () => {
    openSettingsView();
    closeDrawer();
  };
  // Settings → Providers on one provider, asked for by a session's error
  // action. With the drawer up it closes in the same movement.
  useEffect(() => subscribeProviderSettings((request) => {
    consumeProviderSettings(request.seq);
    openSettingsView(request);
    if (store.get().drawerOpen) closeDrawer();
  }), []);
  const onInboxFromDrawer = () => {
    openInbox();
    closeDrawer();
  };
  const onForYouFromDrawer = () => {
    openForYouView();
    closeDrawer();
  };
  const onTasksFromDrawer = () => {
    openTasksView();
    closeDrawer();
  };
  const onQuickFromDrawer = () => {
    openQuickShell();
    closeDrawer();
  };
  const onNewOwnerFromDrawer = () => {
    newOwnerPendingRef.current = true;
    closeDrawer();
  };
  const onDrawerClosed = () => {
    if (newPendingRef.current) {
      newPendingRef.current = false;
      openPalette("create");
      return;
    }
    if (searchPendingRef.current) {
      searchPendingRef.current = false;
      openPalette("search");
      return;
    }
    if (newOwnerPendingRef.current) {
      newOwnerPendingRef.current = false;
      setNewOwnerOpen(true);
    }
  };

  const inboxCount = inboxPendingCount(chrome.inbox);
  const tasksCount = useStore((s) => attentionCount(tasksSlice(s)));
  const providerFocus = useStore((s) => s.settingsFocus);
  // For you OF THIS conversation, top right; the id (not a flag) so that
  // changing conversation closes its sheet.
  const sessionForYou = useSessionForYou(chrome.activeId);
  const forYouSheetId = useStore(sessionForYouSheetFor);
  const setForYouSheetId = setSessionForYouSheet;
  // The session the header is about, for the Owner chip. Read here rather than
  // taken from `chrome`: the chrome snapshot is deliberately the ROSTER, and
  // adding a whole session to it would rebuild the header on every token.
  const chromeSession = useStore((s) => (chrome.activeId ? s.sessions[chrome.activeId] : null));
  const search = useStore((s) => s.messageSearch);
  const searchOpen = !!chrome.activeId && search?.sessionId === chrome.activeId;
  // A search belongs to the conversation it was opened in.
  useEffect(() => {
    if (search && search.sessionId !== chrome.activeId) closeMessageSearch();
  }, [chrome.activeId]);

  return (
    <>
      <RememberedSheet />
      {chrome.showChip && !place && searchOpen && (
        <MessageSearchBar key={chrome.activeId} phone sessionId={chrome.activeId} agentName={chrome.titleOwner?.name || "moa"} focusSeq={search.seq} />
      )}
      {chrome.showChip && !place && !searchOpen && (
        <MobileChrome
          title={chrome.title}
          attention={chrome.attention}
          open={chrome.drawerOpen}
          onToggle={setDrawerOpen}
          panelOpen={panel.open}
          alert={cacheAlert}
          onPanel={() => toggleSessionPanel(chrome.activeId, cacheAlert ? "usage" : "root")}
          inboxCount={inboxCount}
          owner={chrome.titleOwner}
          forYouCount={sessionForYou.waiting}
          forYouNews={sessionForYou.unread}
          forYouOpen={forYouSheetId === chrome.activeId}
          onForYou={() => setForYouSheetId(chrome.activeId)}
          onSearch={chrome.activeId ? () => openMessageSearch(chrome.activeId) : undefined}
        />
      )}
      {place === "events" && (
        <MobileInboxView
          cards={chrome.inbox}
          health={chrome.inboxHealth}
          onRetry={retryEvents}
          onSend={routeEvent}
          onSendOwner={routeEventToOwner}
          onNewSession={routeEventToNewSession}
          onIgnore={dismissEvent}
          onIgnoreSource={dismissSource}
          onOpenSession={openEventSession}
        />
      )}
      {place === "tasks" && <MobileTasksView onBack={closeTasksView} />}
      {place === "foryou" && <MobileForYouView />}
      <SessionForYouSheet
        phone
        open={!!chrome.activeId && forYouSheetId === chrome.activeId}
        onClose={() => setForYouSheetId(null)}
          onReopen={() => setForYouSheetId(chrome.activeId)}
        sessionId={chrome.activeId}
        scope={chrome.titleOwner ? "This owner" : "This session"}
      />
      <SessionDrawer
        open={chrome.drawerOpen}
        onClose={() => setDrawerOpen(false)}
        onClosed={onDrawerClosed}
        active={chrome.active}
        newResults={chrome.newResults}
        saved={chrome.saved}
        activeId={chrome.activeId}
        onSelect={onSelectFromDrawer}
        onNewSession={onNewFromDrawer}
        onSearch={onSearchFromDrawer}
        onSettings={onSettingsFromDrawer}
        onInbox={onInboxFromDrawer}
        inboxCount={inboxCount}
        // The door also appears when the inbox could not be read: with no list
        // there is nothing that proves nothing arrived, so hiding the button
        // would hide the failure with it.
        inboxVisible={chrome.inbox.length > 0 || chrome.inboxHealth?.status === "error"}
        onTasks={onTasksFromDrawer}
        onQuick={onQuickFromDrawer}
        onForYou={onForYouFromDrawer}
        tasksCount={tasksCount}
        version={version}
        onCloseSession={(id) => { closeSession(id).catch(() => {}); }}
        onReopenSession={(id) => { resumeSession(id).catch(() => {}); }}
        onDeleteSession={(id) => { deleteSession(id).catch(() => {}); }}
        mode={chrome.sidebarMode}
        onMode={setSidebarMode}
        owners={chrome.owners}
        activeOwnerId={chrome.activeOwnerId}
        /* Choosing an owner closes the drawer onto its conversation, exactly
           as choosing a session does. */
        onOpenOwner={(own) => { if (openOwnerConversation(own)) closeDrawer(); }}
        /* A tap calls without opening the conversation. The call screen
           comes up and the drawer (with its scrim) closes, so leaving the
           screen lands on a conversation whose composer is reachable. */
        onCallOwner={(own) => { if (callOwner(own)) closeDrawer(); }}
        onCloseOwner={(own) => { closeOwner(own); }}
        onNewOwner={onNewOwnerFromDrawer}
        drawerCollapsed={chrome.drawerCollapsed}
        onToggleProject={setDrawerProjectCollapsed}
        collapsedSections={chrome.collapsedSections}
        onToggleSection={setSectionCollapsed}
        panelRef={drawerPanelRef}
      />
      <NewOwnerDialog
        phone
        open={newOwnerOpen}
        onClose={() => setNewOwnerOpen(false)}
        onCreate={(spec) => createOwner(spec)}
      />
      {/* Settings is a place like the others, under the drawer. */}
      {place === "settings" && (
        <GlobalSettings
          phone
          onClose={closeSettingsView}
          initialPage={providerFocus ? "providers-models" : "root"}
          providerFocus={providerFocus}
          onReturnToSession={(id) => openSession(id)}
          soundEnabled={chrome.soundEnabled}
          version={version}
        />
      )}
    </>
  );
}
