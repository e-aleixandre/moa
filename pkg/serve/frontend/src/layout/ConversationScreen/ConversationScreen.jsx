import { useState, useEffect, useRef, useCallback, useLayoutEffect } from "preact/hooks";
import { createPortal } from "preact/compat";
import { ChatHead } from "../ChatHead/ChatHead.jsx";
import { Stream } from "../Stream/Stream.jsx";
import { pendingPromptsTail } from "../Stream/pending-prompts.jsx";
import { LiveBar } from "../LiveBar/LiveBar.jsx";
import { SubagentView } from "../SubagentView/SubagentView.jsx";
import { BashJobView } from "../BashJobView/BashJobView.jsx";
import { Composer } from "../Composer/Composer.jsx";
import { StatusStrip } from "../StatusStrip/StatusStrip.jsx";
import { RewindTimeline } from "../RewindTimeline/RewindTimeline.jsx";
import { EarlierBranches } from "../EarlierBranches/EarlierBranches.jsx";
import { SessionLoading } from "../../components/SessionLoading/SessionLoading.jsx";
import { SecretBatch } from "../../components/SecretBatch/SecretBatch.jsx";
import { ModelSelector, PermissionPrompt, McpBanner, Sheet, ArtifactsEntry } from "../../components/index.js";
import { PickerPopover } from "../../components/ModelSelector/ModelSelector.jsx";
import { usePermissionMenu } from "../../components/PermissionControl/PermissionControl.jsx";
import { LivePreview } from "../../components/LivePreview/LivePreview.jsx";
import { Button, Kbd } from "../../primitives/index.js";
import { updateSession } from "../../data/store.js";
import { ownersSlice } from "../../data/owners.js";
import { SessionForYouSheet, useSessionForYou } from "../../components/ForYou/SessionForYou.jsx";
import { sessionForYouSheetFor, setSessionForYouSheet } from "../../data/for-you-session.js";
import { useStore } from "../../hooks/useStore.js";
import { usePresence } from "../../hooks/usePresence.js";
import { projectStream, selectLiveTrayAgents } from "../../data/stream-model.js";
import { streamSession } from "../../data/history-window.js";
import { rosterSessions } from "../../data/roster.js";
import { focusedSession, focusedSessionId, matchSelectedModel } from "../../data/selectors.js";
import { catalogThinkingPosition, ensureModelCatalog, modelCatalog } from "../../data/model-catalog.js";
import { navigate } from "../../data/router.js";
import { openSession } from "../../data/tile-actions.js";
import { openPalette } from "../../data/palette.js";
import { registerOverlay } from "../../data/overlays.js";
import { shortModel, shortPath, modelCodename, sessionTitle } from "../../data/util/format.js";
import { fmtCost } from "../../data/util/usage-pills.js";
import { paletteShortcut } from "../../data/util/shortcut.js";
import { Plus } from "lucide-preact";
import { addToast } from "../../data/notifications.js";
import { configureSession, openPersistedSubagent, openBashJob, rewindToMessage, setSessionFast, daybreakSelectorProps, stopRun } from "../../data/session-actions.js";
import { toggleSessionPanel, sessionPanelView, openSessionPanel, taskPanelPage } from "../../data/session-panel.js";
import { PinnedTaskLine } from "../../components/Tasks/PinnedTaskLine.jsx";
import { MessageSearchBar } from "../../components/MessageSearch/MessageSearchBar.jsx";
import { closeMessageSearch, openMessageSearch } from "../../data/message-search.js";
import { AsyncAskPin } from "../../components/AskUserCard/AsyncAskPin.jsx";
import { useOwnerStatusItem } from "../../components/Owners/OwnerChipEntry.jsx";
import { useSessionTasksStatus } from "../../components/Tasks/useSessionTasksStatus.js";
import { cacheAlertLabel } from "../../data/cache-usage.js";
import { setPopoverOpenFromClick } from "../../data/popover-click.js";
import { positionModelPopover } from "../PaneGrid/model-popover-position.js";
import "./ConversationScreen.css";

// ConversationScreen — the desktop conversation column. Spine lives in
// DesktopShell; this container subscribes to the store, derives the focused
// session, and passes props down to ChatHead / Stream / StatusStrip.
//
// Three states: LOADING (sessions not fetched yet), EMPTY (no focused session),
// and a normal shown session.

function fmtSpend(costUSD) {
  if (!costUSD || costUSD <= 0) return undefined;
  return fmtCost(costUSD);
}

export function ConversationScreen() {
  const session = useStore(focusedSession);
  const activeId = useStore(focusedSessionId);
  const loaded = useStore((s) => s.sessionsLoaded);
  const usage = useStore((s) => s.usage);
  const panel = useStore((s) => sessionPanelView(s, activeId));
  const search = useStore((s) => s.messageSearch);
  const searchOpen = !!session && search?.sessionId === session.id;
  // The agent's name in this conversation's results: an owner's own, else moa.
  const agentName = useStore((s) => ownersSlice(s).list.find((o) => o.session_id === activeId)?.name || "moa");

  // --- Live Dock (SUBAGENTS-PERSISTENT-SPEC) ---
  // The dock is the permanent home for live ASYNC work (async subagents + bash)
  // above the composer ("async in the dock, sync inline"). Sync subagents stay
  // inline in the delegation block instead.
  const liveAgents = useStore((s) => selectLiveTrayAgents(activeId ? s.sessions[activeId] : null, rosterSessions(s.sessions), ownersSlice(s).list));

  // --- Model selector popover (StatusStrip's ModelPill) ---
  const [modelOpen, setModelOpen] = useState(false);
  const catalog = useStore(modelCatalog);
  const modelAnchorRef = useRef(null);
  const modelPopoverRef = useRef(null);
  const [modelPopoverPosition, setModelPopoverPosition] = useState(null);
  const modelPopoverPresence = usePresence(modelOpen);
  // Forget where it was only once it is gone, so the next open measures fresh
  // rather than flashing at the last anchor's coordinates.
  useEffect(() => {
    if (!modelPopoverPresence.mounted) setModelPopoverPosition(null);
  }, [modelPopoverPresence.mounted]);
  useEffect(() => {
    if (modelOpen) ensureModelCatalog();
  }, [modelOpen]);
  useEffect(() => {
    if (!modelOpen) return;
    const unregister = registerOverlay("conv-model-popover");
    const onDocDown = (e) => {
      const target = e.target;
      if (modelAnchorRef.current?.contains(target) || modelPopoverRef.current?.contains(target)) return;
      setModelOpen(false);
    };
    const onKeyDown = (e) => { if (e.key === "Escape") setModelOpen(false); };
    document.addEventListener("mousedown", onDocDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      unregister();
      document.removeEventListener("mousedown", onDocDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [modelOpen]);

  const placeModelPopover = useCallback(() => {
    const anchor = modelAnchorRef.current?.getBoundingClientRect();
    const popover = modelPopoverRef.current?.getBoundingClientRect();
    if (!anchor || !popover) return;
    setModelPopoverPosition(positionModelPopover(anchor, popover, {
      width: window.innerWidth,
      height: window.innerHeight,
    }));
  }, []);

  useLayoutEffect(() => {
    if (!modelOpen) {
      // The position is deliberately NOT cleared here. Clearing it on close
      // set visibility:hidden on the very frame the exit began, so the
      // popover played its leave animation invisibly -- usePresence kept the
      // node alive for 140ms and nobody ever saw it. It is dropped when the
      // surface actually unmounts, below.
      return undefined;
    }
    placeModelPopover();
    window.addEventListener("resize", placeModelPopover);
    window.addEventListener("scroll", placeModelPopover, true);
    const observer = typeof ResizeObserver === "undefined"
      ? null
      : new ResizeObserver(placeModelPopover);
    if (observer) {
      if (modelAnchorRef.current) observer.observe(modelAnchorRef.current);
      if (modelPopoverRef.current) observer.observe(modelPopoverRef.current);
    }
    return () => {
      window.removeEventListener("resize", placeModelPopover);
      window.removeEventListener("scroll", placeModelPopover, true);
      observer?.disconnect();
    };
  }, [modelOpen, placeModelPopover]);

  // Close popovers when the focused session changes.
  useEffect(() => {
    setModelOpen(false);
  }, [activeId]);
  // A search belongs to the conversation it was opened in.
  useEffect(() => {
    if (search && search.sessionId !== activeId) closeMessageSearch();
  }, [activeId]);

  // --- Rewind timeline sheet ---
  const [rewindOpen, setRewindOpen] = useState(false);
  const [secretAliases, setSecretAliases] = useState(null);
  // For you of THIS conversation, in its head; the id so that moving to
  // another conversation closes the sheet.
  const sessionForYou = useSessionForYou(session?.id);
  const forYouSheetId = useStore(sessionForYouSheetFor);
  const setForYouSheetId = setSessionForYouSheet;
  useEffect(() => { setRewindOpen(false); }, [activeId]);
  useEffect(() => { setSecretAliases(null); }, [activeId]);

  // The permission menu belongs to the chip on the status line, so the screen
  // owns its open state the way it owns the model popover's. Hooks run before
  // the body branches: a screen with no session still has to call them.
  const busy = !!session && (session.state === "running" || session.state === "permission");
  const ownerItem = useOwnerStatusItem(session);
  const taskItem = useSessionTasksStatus(session?.id);
  const permMenu = usePermissionMenu({
    mode: session?.permissionMode || "yolo",
    onChange: (mode) => configureSession(session.id, { permissionMode: mode }),
  });
  useEffect(() => { permMenu.close(); }, [activeId]);

  let body;
  if (!loaded) {
    body = <SessionLoading />;
  } else if (!session) {
    body = (
      <div class="conversation-empty">
        <span class="conversation-empty-glyph" aria-hidden="true">m</span>
        <p class="conversation-empty-title">No session open</p>
        <p class="conversation-empty-hint">
          Pick a session from the sidebar, or press{" "}
          <Kbd>{paletteShortcut}</Kbd> to jump.
        </p>
        <div class="conversation-empty-actions">
          <Button variant="solid" size="md" onClick={() => openPalette("create")}>
            <Plus size={14} aria-hidden="true" /> New session
          </Button>
        </div>
      </div>
    );
  } else {
    // While the reader is in the past, the stream draws the window, not the live tail.
    const streamView = streamSession(session);
    const blocks = projectStream(streamView);
    const specs = catalog.sessionEntries || catalog.entries || [];
    const selectedModel = matchSelectedModel(specs, session.model, session.provider);
    const thinking = session.thinking === "none" ? "off" : (session.thinking || "off");
    const settingsBusy = busy;
    // When a subagent is being viewed, the SubagentView takes over the main
    // column (in place of the parent stream/composer/status). Its jobId must
    // still exist in the session (the view itself rebounds to null via onBack if
    // it was pruned).
    const viewingSub = session.viewingSubagent;
    // Same slot for a background bash job's read-only view (the dock's other
    // openable row). The two are mutually exclusive by construction (opening
    // one clears the other), and the subagent wins any residual tie.
    const viewingBash = !viewingSub && session.viewingBashJob;

    // Back from bash/subagent: clear the detail view and, when the detail was
    // opened from the pane grid (detailReturnView === "grid"), restore the grid
    // so the user does not lose the multi-pane layout (TOC-4).
    const leaveDetail = (patch) => {
      const returnView = session.detailReturnView;
      updateSession(session.id, { ...patch, detailReturnView: null });
      if (returnView === "grid") navigate("grid");
    };

    const modelPopover = modelPopoverPresence.mounted && typeof document !== "undefined" && document.body && createPortal(
      <PickerPopover
        kind="model"
        class="is-fixed"
        models={specs}
        popoverRef={modelPopoverRef}
        style={{
          left: modelPopoverPosition?.left,
          top: modelPopoverPosition?.top,
          visibility: modelPopoverPosition ? undefined : "hidden",
        }}
        onClose={() => setModelOpen(false)}
        leaving={modelPopoverPresence.leaving}
      >
        {(v) => (
          <ModelSelector
            models={specs}
            selected={selectedModel}
            thinking={thinking}
            sessionModel={session.model || ""}
            sessionProvider={session.provider}
            view={v.view}
            setView={v.setView}
            onClose={v.onClose}
            onSelect={(spec) => {
              configureSession(session.id, { model: spec })
                .then(() => setModelOpen(false))
                .catch((error) => addToast({
                  title: "Could not change model",
                  detail: error.message,
                  type: "error",
                }));
            }}
            onThinkingChange={(value) => configureSession(session.id, { thinking: value })}
            fast={!!session.fast}
            fastSupported={!!session.fastSupported}
            fastNote={session.fastNote || ""}
            {...daybreakSelectorProps(session)}
            onFastChange={(value) => {
              setSessionFast(session.id, value).catch((error) => addToast({
                title: "Could not change fast mode",
                detail: String(error.message || error),
                type: "error",
              }));
            }}
          />
        )}
      </PickerPopover>,
      document.body,
    );

    body = (
      <>
        <ChatHead
          title={sessionTitle(session)}
          path={shortPath(session.cwd) || session.cwd || ""}
          panelOpen={panel.open}
          alert={cacheAlertLabel(session)}
          // When the session is alerting, the crumb goes straight to the page
          // that explains the alarm. With nothing wrong it opens the dossier's
          // root as before — the alert is what promotes the destination.
          onTitleClick={() => toggleSessionPanel(
            session.id,
            cacheAlertLabel(session) ? "usage" : "root",
          )}
          onGridToggle={() => navigate("grid")}
          previewOpen={!!session.previewOpen}
          onPreviewToggle={() => updateSession(session.id, { previewOpen: !session.previewOpen })}
          headExtra={<ArtifactsEntry sessionId={session.id} />}
          forYou={{ ...sessionForYou, open: forYouSheetId === session.id, onOpen: () => setForYouSheetId(session.id) }}
          searchOpen={searchOpen}
          onSearch={() => (searchOpen ? closeMessageSearch() : openMessageSearch(session.id))}
        />
        {searchOpen && !viewingSub && !viewingBash && (
          <MessageSearchBar key={session.id} sessionId={session.id} agentName={agentName} focusSeq={search.seq} />
        )}
        {viewingSub ? (
          <SubagentView
            key={viewingSub}
            session={session}
            jobId={viewingSub}
            onBack={() => leaveDetail({ viewingSubagent: null })}
          />
        ) : viewingBash ? (
          <BashJobView
            key={viewingBash}
            session={session}
            jobId={viewingBash}
            onBack={() => leaveDetail({ viewingBashJob: null })}
          />
        ) : (
          <>
            <Stream
              session={streamView}
              blocks={blocks}
              rewind={{
                to: (msgId, options) => rewindToMessage(session.id, msgId, options),
                openTimeline: () => setRewindOpen(true),
                disabled: settingsBusy,
              }}
              lead={<EarlierBranches sessionId={session.id} empty={!(session.messages?.length > 0)} initReceived={!!session.initReceived} onOpen={() => setRewindOpen(true)} />}
              onOpenSubagent={(id) => openPersistedSubagent(session.id, id)}
              tail={pendingPromptsTail(session)}
            />
            {(session.untrustedMcp || session.pendingPerm) && (
              <div class="conversation-blocking">
                {session.untrustedMcp && <McpBanner key={session.id} sessionId={session.id} />}
                {session.pendingPerm && <PermissionPrompt key={session.id} session={session} />}
              </div>
            )}
            {/* The dock: live bar, composer and status line are ONE instrument,
                so they share a box and the box carries the transition out of the
                transcript. The phone's equivalent is .mcomposer.zl-dock. */}
            <div class="zl-dock">
              {/* One bar of live work, right above the input: what is happening
                  NOW belongs next to where you'd interrupt it, while the strip
                  below keeps the standing telemetry (context, cost, permissions,
                  MCP, tokens). The foreground owns the sentence; the background
                  takes it only when the foreground is silent, and its tally is
                  the door to the panel. The panel's open state persists per
                  session (session.dockOpen). flex:none, so it pushes the stream
                  up instead of overlaying the composer. Above it, what the
                  session asked of you, pinned so it does not sink. */}
              <AsyncAskPin session={session} />
              <PinnedTaskLine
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
              />
              <Composer key={session.id} sessionId={session.id} session={session} onSecret={setSecretAliases} />
              <div class="status-strip-anchor">
                <StatusStrip
                  ctxPercent={session.contextPercent}
                  tokensUp={session.runTokensUp}
                  tokensDown={session.runTokensDown}
                  spend={fmtSpend(session.costUSD)}
                  session={session}
                  usage={usage}
                  onOpenUsage={() => toggleSessionPanel(session.id, "usage")}
                  onOpenMcp={() => toggleSessionPanel(session.id, "mcp")}
                  mcpOpen={panel.open && panel.page === "mcp"}
                  onPerm={permMenu.toggle}
                  permOpen={permMenu.open}
                  permAnchorRef={permMenu.anchorRef}
                  permPopover={permMenu.menu}
                  showTokens={true}
                  modelName={modelCodename(session.model) || shortModel(session.model) || session.model || ""}
                  thinking={thinking}
                  thinkingPosition={catalogThinkingPosition(catalog, {
                    model: session.model,
                    provider: session.provider,
                    thinking,
                  })}
                  onModel={(event) => setPopoverOpenFromClick(setModelOpen, event)}
                  modelOpen={modelOpen}
                  modelPopover={modelPopover}
                  modelAnchorRef={modelAnchorRef}
                  owner={ownerItem}
                  tasks={taskItem.tasks}
                  onOpenTasks={taskItem.onOpenTasks}
                />
              </div>
            </div>
          </>
        )}
      </>
    );
  }

  return (
    <>
      <main class="conversation-main">
        {body}
        {session && (
          <LivePreview
            sessionId={session.id}
            open={!!session.previewOpen}
            inline
            onClose={() => updateSession(session.id, { previewOpen: false })}
          />
        )}
      </main>
      {session && (
        <RewindTimeline
          open={rewindOpen}
          onClose={() => setRewindOpen(false)}
          sessionId={session.id}
        />
      )}
      {session && (
        <SessionForYouSheet
          open={forYouSheetId === session.id}
          onClose={() => setForYouSheetId(null)}
          onReopen={() => setForYouSheetId(session.id)}
          sessionId={session.id}
        />
      )}
      {session && (
        <Sheet open={secretAliases !== null} onClose={() => setSecretAliases(null)} title="Send secrets">
          <SecretBatch
            open={secretAliases !== null}
            sessionId={session.id}
            aliases={secretAliases || []}
            onClose={() => setSecretAliases(null)}
          />
        </Sheet>
      )}
    </>
  );
}
