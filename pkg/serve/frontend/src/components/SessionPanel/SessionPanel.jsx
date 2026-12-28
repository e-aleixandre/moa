import { useEffect, useRef, useState } from "preact/hooks";
import { Pencil } from "lucide-preact";
import { useStore } from "../../hooks/useStore.js";
import { registerOverlay } from "../../data/overlays.js";
import {
  artifactsVerdict, closeSessionPanel, mcpVerdict, ownerBookVerdict, ownerOverviewVerdict,
  ownerTelemetryStrip, panelPageParent, panelPageTitle, parsePanelPage, runFacts,
  focusPanelSubpage, ownerIdentity, panelAccessibleName, setSessionPanelPage, splitPath, usageVerdict,
} from "../../data/session-panel.js";
import { ownerRows } from "../../data/owners-model.js";
import { endListVisit, listMark, markListSeen, selectSessionTasks, tasksSlice, watchSessionTasks } from "../../data/tasks.js";
import { sessionTasksVerdict } from "../../data/tasks-model.js";
import { SessionTasksPage } from "../Tasks/SessionTasksPage.jsx";
import { artifactsSlice, listArtifactsInPanel, openArtifactsList } from "../../data/artifacts.js";
import { UsagePage } from "./UsagePage.jsx";
import { McpPage } from "./McpPage.jsx";
import { closeSession, deleteSession, resumeSession, setOwnerDetached } from "../../data/session-actions.js";
import { sessionTitle } from "../../data/util/format.js";
import { renameSession } from "../../data/session-actions.js";
import { addToast } from "../../data/notifications.js";
import { OwnerPanelAvatar, OwnerPanelPage } from "../Owners/Owners.jsx";
import { OwnerThreadHead, OwnerThreadPage } from "../Owners/OwnerThread.jsx";
import { loadOwnerBook, ownersSlice } from "../../data/owners.js";
import "./SessionPanel.css";

// SessionPanel — the session's DOSSIER, in a right-hand drawer.
//
// Markup and CSS are the catalogue's (catalog/zones-lab.jsx `SessionPanel`,
// zones-lab.css the `.zl-side-right` / `.zl-panel*` block), MOVED here rather
// than imitated: the classes travelled with the rules, so the panel IS the
// accepted design instead of a translation of it. The catalogue imports this
// component now, which is what makes one definition rather than two.
//
// What is NOT the catalogue's is everything the prototype never had, grafted
// on top: real sessions, the overlay stack, rename, lifecycle, the artifacts
// claim that does not open the reader (`listArtifactsInPanel` / view:'panel'),
// and the house rule that a missing datum hides its row rather than drawing a
// zero.
//
// The rule (PANEL-CRITERIO-FABLE): the status line holds the controls for the
// NEXT turn — model, thinking, permissions, fast — and this panel holds what
// the session IS and what it HAS DONE. Model and permissions are deliberately
// absent. Its second level is a PUSH, not a modal.

const PANEL_ICONS = {
  overview: <path d="M3 3.5h10v9H3z M5.5 6.5h5M5.5 9h3" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" />,
  book: <path d="M3 3.5h4.5c1 0 1.5.5 1.5 1.5v7c0-1-.5-1.5-1.5-1.5H3zM13 3.5H8.5C7.5 3.5 7 4 7 5v7c0-1 .5-1.5 1.5-1.5H13z" fill="none" stroke="currentColor" stroke-width="1.3" stroke-linejoin="round" />,
  usage: <><circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" stroke-width="1.5" /><path d="M8 8V4.5M8 8l2.5 2" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" /></>,
  mcp: <path d="M5 2v3M11 2v3M3.5 5h9v3a4.5 4.5 0 0 1-9 0zM8 12.5V15" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" />,
  artifacts: <path d="M8 1.5L1.5 4.7 8 8l6.5-3.3zM1.5 8L8 11.3 14.5 8M1.5 11.3L8 14.5l6.5-3.2" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" />,
  tasks: <path d="M2.5 4.2l1.3 1.3 2.2-2.4M2.5 10.2l1.3 1.3 2.2-2.4M8.5 4.5H14M8.5 10.5H14" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" />,
};

// The pages that belong to the session's tasks: the list, a task, Move, and
// a new task. They draw their own body (lists and the editor scroll on their
// own, with the editor's foot pinned), so they are not wrapped like the rest.
const TASK_PAGE_KINDS = new Set(["tasks", "task", "taskMove", "taskDeps", "taskNew", "taskNewDeps", "taskNewMove", "taskWhen", "taskTarget", "taskReroute", "taskNewWhen", "taskNewTarget", "schedNew", "schedNewWhen", "schedNewTarget"]);

function BackIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M10 3.5L5.5 8l4.5 4.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}
function GoIcon() {
  return (
    <svg class="zl-go" viewBox="0 0 12 12" aria-hidden="true">
      <path d="M4 2.5L7.5 6 4 9.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

function PanelRow({ id, title, verdict = "", warn, tone, dot = "", onOpen }) {
  const verdictTone = warn ? (tone === "warn" ? " is-warn-soft" : " is-warn") : (tone === "good" ? " is-good" : "");
  return (
    <button type="button" class="zl-prow" onClick={() => onOpen(id)} aria-label={verdict ? `${title}: ${verdict}` : title}>
      <svg class="zl-prow-ico" viewBox="0 0 16 16" aria-hidden="true">{PANEL_ICONS[id]}</svg>
      <span class="zl-prow-t">{title}</span>
      {verdict && (
        <span class={`zl-prow-v zl-data${verdictTone}`}>
          {dot && <span class={`zl-prow-dot is-${dot}`} aria-hidden="true" />}
          {verdict}
        </span>
      )}
      <GoIcon />
    </button>
  );
}

function fmtSize(n) {
  const v = Number(n) || 0;
  if (v < 1024) return `${v} B`;
  const k = v / 1024;
  if (k < 10) return `${k.toFixed(1)} kB`;
  if (k < 1024) return `${Math.round(k)} kB`;
  return `${(v / (1024 * 1024)).toFixed(1)} MB`;
}

function LifecycleActions({ session, inline, touch = false }) {
  const saved = session.state === "saved";
  const [confirming, setConfirming] = useState(false);
  const run = (fn) => {
    if (inline) return;
    fn();
  };
  // Any conversation of an owner's project can leave it, including one the
  // owner launched; the owner's own conversation has no such door.
  const detached = !session.ownerId && !!session.detachedOwnerId;
  const ownerName = detached ? session.detachedOwnerName : session.ownerName;
  const canDetach = (session.ownerId || session.detachedOwnerId)
    && session.kind !== "owner";
  return (
    <div class="zl-panel-acts">
      {canDetach && (
        <button
          type="button"
          class="zl-act"
          onClick={() => run(() => {
            setOwnerDetached(session.id, !detached).catch((error) => {
              addToast({
                title: detached ? `Could not reattach to ${ownerName}` : `Could not detach from ${ownerName}`,
                detail: String(error.message || error),
                type: "error",
              });
            });
          })}
        >
          <span class="zl-act-t">{detached ? `Reattach to ${ownerName}` : `Detach from ${ownerName}`}</span>
        </button>
      )}
      {saved ? (
        <button
          type="button"
          class="zl-act"
          onClick={() => run(() => { resumeSession(session.id).catch(() => {}); })}
        >
          <span class="zl-act-t">Reopen session</span>
          <span class="zl-act-d">Picks up where it left off.</span>
        </button>
      ) : (
        <button
          type="button"
          class="zl-act"
          onClick={() => run(() => { closeSession(session.id).then(closeSessionPanel).catch(() => {}); })}
        >
          <span class="zl-act-t">Save for later</span>
          <span class="zl-act-d">Stops the agent. You can reopen it later.</span>
        </button>
      )}
      <button
        type="button"
        class="zl-act is-danger"
        data-confirming={confirming ? "true" : undefined}
        onClick={() => {
          if (inline) return;
          if (!confirming) {
            setConfirming(true);
            return;
          }
          deleteSession(session.id).then(closeSessionPanel).catch(() => {});
        }}
      >
        <span class="zl-act-t">{inline ? "Close session" : "Delete session…"}</span>
        <span class="zl-act-d">
          {inline
            ? "Removes it from the list. The transcript stays on disk."
            : `Removes it for good. ${touch ? "Tap" : "Click"} again to confirm.`}
        </span>
      </button>
    </div>
  );
}

export function SessionPanel({
  session,
  usage,
  open,
  page = "root",
  direct = false,
  variant = "",
  onClose,
  onPage,
  mcpServers,
  artifacts,
  facts: factList,
  inline = false,
  style,
}) {
  const panelRef = useRef(null);
  const backRef = useRef(null);
  const sub = page !== "root";
  const ownersData = useStore(ownersSlice);
  const allSessions = useStore((s) => s.sessions);
  const isOwner = session?.kind === "owner";
  const ownerRow = isOwner
    ? ownerRows(ownersData.list, allSessions).find((o) => o.session_id === session.id) || null
    : null;

  // One visit to this session's Tasks, from the first Tasks page to leaving
  // them: the pages inside (a task's detail) remount, the visit does not.
  const inTasks = open && sub && !!session?.id && TASK_PAGE_KINDS.has(parsePanelPage(page).kind);
  useEffect(() => {
    if (!inTasks || !session?.id) return undefined;
    markListSeen(session.id);
    return () => endListVisit(session.id);
  }, [inTasks, session?.id]);

  useEffect(() => {
    if (!open || sub || !isOwner || !ownerRow?.id || inline) return;
    if (ownersData.bookOwnerId === ownerRow.id && ownersData.bookStatus !== "idle") return;
    loadOwnerBook(ownerRow.id);
  }, [open, sub, isOwner, ownerRow?.id, inline]);
  // A page opened straight from its door (Usage from the ring) has no root
  // behind it: no ‹, and Escape closes.
  const parent = direct ? null : panelPageParent(page);
  const close = onClose || closeSessionPanel;
  const goPage = onPage || setSessionPanelPage;
  const sheet = variant === "sheet";

  useEffect(() => {
    focusPanelSubpage({ open, page, backButton: backRef.current });
  }, [open, page]);

  useEffect(() => {
    if (!open) return undefined;
    const unregister = inline ? () => {} : registerOverlay("session-panel");
    // In a sheet the Escape is the sheet's (MobileSheet `onBack`): a second
    // listener here made one key leave the page AND close the sheet.
    if (sheet) return unregister;
    const onKey = (event) => {
      if (event.key !== "Escape") return;
      event.stopPropagation();
      if (sub && parent) goPage(parent);
      else close();
    };
    document.addEventListener("keydown", onKey);
    return () => {
      unregister();
      document.removeEventListener("keydown", onKey);
    };
  }, [open, sub, parent, inline, sheet]);

  if (!session) return null;

  const ownerId = isOwner ? ownerIdentity(ownerRow, session) : null;
  const overviewRow = isOwner ? ownerOverviewVerdict(ownerRow) : null;
  const bookLoaded = isOwner && ownerRow && ownersData.bookOwnerId === ownerRow.id && ownersData.bookStatus === "ready";
  const bookText = isOwner ? ownerBookVerdict(ownersData.bookFiles, bookLoaded) : "";
  const ownerStats = isOwner ? ownerTelemetryStrip(session) : [];

  const panelName = panelAccessibleName(session, page);
  const threadPage = parsePanelPage(page);
  const threadWith = threadPage.kind === "ownerThread" ? threadPage.id : null;
  const threadId = threadPage.kind === "ownerThread" ? threadPage.threadId : 0;
  const facts = factList || runFacts(session);
  const mcp = mcpVerdict(session);
  const mcpDot = mcp && !mcp.warn ? "green" : "";
  const usageRow = usageVerdict(session, usage);

  return (
    <aside
      ref={panelRef}
      class={`zl-side zl-side-right${open ? " is-open" : ""}${sheet ? " is-sheet" : ""}`}
      role="dialog"
      aria-label={panelName}
      aria-hidden={!open}
      /* Closed it is slid off-screen, not gone: its Close, its name field,
         Usage and Delete stay in the DOM, and aria-hidden removes them from
         the accessibility TREE but not from the tab order -- so tabbing across
         the conversation landed the focus on controls nobody can see.
         inert is the narrow tool for it: focus and hit-testing only, nothing
         about painting. visibility:hidden also worked and was wrong, because
         it killed the panel's edge shadow and shifted every desktop scene. */
      inert={!open}
      style={style}
    >
      <div class={`zl-side-head${sub ? " is-sub" : ""}${!sub && isOwner ? " is-owner" : ""}`}>
        {sub && threadWith ? (
          <>
            {/* The thread opened from the chat goes back to the chat. */}
            <button
              type="button"
              class="zl-back"
              ref={backRef}
              onClick={() => (parent ? goPage(parent) : close())}
              aria-label={parent ? `Back to ${panelPageTitle(parent)}` : "Back to the chat"}
            >
              <BackIcon />
            </button>
            <OwnerThreadHead session={session} otherId={threadWith} threadId={threadId} />
          </>
        ) : sub ? (
          <>
            {parent && (
              <button
                type="button"
                class="zl-back"
                ref={backRef}
                onClick={() => goPage(parent)}
                aria-label={parent === "root"
                  ? (isOwner ? "Back to this owner" : "Back to this session")
                  : `Back to ${panelPageTitle(parent)}`}
              >
                <BackIcon />
              </button>
            )}
            <h2 class="zl-side-title is-page" key={page}>{panelPageTitle(page)}</h2>
            {page === "overview" && isOwner && (
              <button
                type="button"
                class="zl-head-act"
                onClick={() => goPage("ownerEdit")}
                aria-label="Edit owner"
              >
                <Pencil size={13} aria-hidden="true" />
                <span>Edit</span>
              </button>
            )}
          </>
        ) : isOwner ? (
          <>
            <OwnerPanelAvatar session={session} size={36} />
            <div class="zl-owner-head-id">
              <div class="zl-owner-head-row">
                <span class="zl-owner-head-name">{ownerId.name}</span>
                <span class="zl-owner-role">Owner</span>
              </div>
              <div class="zl-owner-head-path zl-data">
                {ownerId.dir && <span class="zl-path-dir">{ownerId.dir}</span>}
                {ownerId.base}
              </div>
            </div>
            <button
              type="button"
              class="zl-head-ico"
              onClick={() => goPage("ownerEdit")}
              aria-label="Edit owner"
              title="Edit owner"
            >
              <Pencil size={15} aria-hidden="true" />
            </button>
          </>
        ) : (
          <span class="zl-side-title is-eyebrow">This session</span>
        )}
        <button type="button" class="zl-x" onClick={close} aria-label="Close">
          <svg viewBox="0 0 16 16" aria-hidden="true">
            <path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" />
          </svg>
        </button>
      </div>

      {sub && threadWith ? (
        <OwnerThreadPage key={page} session={session} otherId={threadWith} threadId={threadId} />
      ) : sub && TASK_PAGE_KINDS.has(parsePanelPage(page).kind) ? (
        <SessionTasksPage key={page} session={session} page={page} sheet={sheet} goPage={goPage} />
      ) : sub ? (
        <div class={`zl-panel-body is-sub${page === "ownerEdit" ? " is-edit" : ""}`} key={page}>
          {page === "usage" && (
            <UsagePage
              session={session}
              usage={usage}
              ctxPercent={session.contextPercent}
              costUSD={session.costUSD}
            />
          )}
          {page === "mcp" && (
            <McpPage sessionId={session.id} mcpTick={session.mcpTick} servers={mcpServers} inline={inline} />
          )}
          {(page === "overview" || page === "book" || page === "ownerEdit" || parsePanelPage(page).kind === "bookPage") && (
            <OwnerPanelPage session={session} page={page} phone={variant === "sheet"} headerHasEdit />
          )}
        </div>
      ) : isOwner ? (
        <>
          {ownerStats.length > 0 && (
            <div class="zl-stats" style={{ gridTemplateColumns: `repeat(${ownerStats.length}, 1fr)` }} aria-label="Owner telemetry">
              {ownerStats.map((stat) => (
                <div class="zl-stat" key={stat.id}>
                  <span class="zl-stat-k">{stat.label}</span>
                  <span class={`zl-stat-v zl-data${stat.warn ? " is-warn" : ""}`}>{stat.value}</span>
                </div>
              ))}
            </div>
          )}
          <div class="zl-panel-body is-owner-root">
            <div class="zl-section-label">Workspace</div>
            <div class="zl-prows-group">
              <PanelRow
                id="overview"
                title="Overview"
                verdict={overviewRow?.text || ""}
                warn={overviewRow?.warn}
                tone={overviewRow?.tone}
                dot={overviewRow?.dot || ""}
                onOpen={goPage}
              />
              <TasksRow sessionId={session.id} onOpen={goPage} />
              <PanelRow id="book" title="Book" verdict={bookText} onOpen={goPage} />
            </div>
            <div class="zl-section-label">Session</div>
            <div class="zl-prows-group">
              <PanelRow
                id="usage"
                title="Usage"
                verdict={usageRow.text}
                warn={usageRow.warn}
                tone={usageRow.tone}
                onOpen={goPage}
              />
              {mcp && (
                <PanelRow
                  id="mcp"
                  title="MCP"
                  verdict={mcp.text}
                  warn={mcp.warn}
                  tone={mcp.warn ? mcp.tone : "good"}
                  dot={mcpDot}
                  onOpen={goPage}
                />
              )}
              <ArtifactsRow sessionId={session.id} items={artifacts} />
            </div>
          </div>
        </>
      ) : (
        <>
          <div class="zl-panel-body">
            <SessionIdentity session={session} inline={inline} />
            {facts.length > 0 && (
              <dl class="zl-facts is-run">
                {facts.map((fact) => (
                  <div key={fact.id}>
                    <dt>{fact.label}</dt>
                    <dd class="zl-data">{fact.value}</dd>
                  </div>
                ))}
              </dl>
            )}
            <div class="zl-prows-group is-session">
              <TasksRow sessionId={session.id} onOpen={goPage} />
              <PanelRow
                id="usage"
                title="Usage"
                verdict={usageRow.text}
                warn={usageRow.warn}
                tone={usageRow.tone}
                onOpen={goPage}
              />
              {mcp && (
                <PanelRow
                  id="mcp"
                  title="MCP"
                  verdict={mcp.text}
                  warn={mcp.warn}
                  tone={mcp.warn ? mcp.tone : "good"}
                  dot={mcpDot}
                  onOpen={goPage}
                />
              )}
              <ArtifactsRow sessionId={session.id} items={artifacts} />
            </div>
          </div>
          <LifecycleActions session={session} inline={inline} touch={sheet} />
        </>
      )}
    </aside>
  );
}

// The Tasks row: what this session asked of you and how far its checklist
// has got, read from the task database (not the transcript). It replaced the
// "Tasks done/total" fact, so the count is said once, here.
function TasksRow({ sessionId, onOpen }) {
  const data = useStore((s) => selectSessionTasks(s, sessionId));
  const marks = useStore((s) => tasksSlice(s).marks);
  useEffect(() => (sessionId ? watchSessionTasks(sessionId) : undefined), [sessionId]);
  const verdict = data ? sessionTasksVerdict(data, Date.now(), undefined, listMark(marks, sessionId)) : "";
  return <PanelRow id="tasks" title="Tasks" verdict={verdict} onOpen={onOpen} />;
}

// The dossier's Artifacts row is a door to the drawer, not to a second list.
// There was a page here that listed the same files in a different shape, and
// picking one of them opened the drawer on its list anyway -- your choice was
// thrown away. One list, the designed one, reached from everywhere.
//
// The row still loads the collection to say how many files there are, with
// the claim view:'panel', which opens nothing. Without it the row said "none
// yet" for a session with 88 files, because nobody asked until you entered.
function ArtifactsRow({ sessionId, items }) {
  const slice = useStore(artifactsSlice);
  const mine = slice.ownerSessionId === sessionId;
  const count = items ? items.length : (mine ? slice.items.length : 0);
  const status = items ? "ready" : (mine ? slice.status : "idle");
  useEffect(() => {
    if (items || !sessionId) return;
    if (mine && slice.status !== "idle") return;
    listArtifactsInPanel(sessionId);
  }, [sessionId]);
  const verdict = artifactsVerdict(count, status);
  return (
    <PanelRow
      id="artifacts"
      title="Artifacts"
      verdict={verdict.text}
      warn={verdict.warn}
      onOpen={() => { if (sessionId) openArtifactsList(sessionId); }}
    />
  );
}

function SessionIdentity({ session, inline }) {
  const inputRef = useRef(null);
  const title = sessionTitle(session);
  const path = splitPath(session.cwd);

  const commit = (event) => {
    if (inline) return;
    const next = event.currentTarget.value.trim();
    if (!next || next === title) {
      event.currentTarget.value = title;
      return;
    }
    renameSession(session.id, next).catch((error) => {
      event.currentTarget.value = title;
      addToast({
        title: "Could not rename the session",
        detail: String(error.message || error),
        type: "error",
      });
    });
  };

  // Date.now(), not `new Date()`, so a frozen lab clock (fidelity-freeze
  // patches Date.now only) still counts as "today".
  const startedAt = session.created ? new Date(session.created) : null;
  const started = startedAt && Number.isFinite(startedAt.getTime())
    ? (() => {
      const time = startedAt.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
      const today = new Date(Date.now()).toDateString() === startedAt.toDateString();
      return today ? time : `${startedAt.toLocaleDateString([], { day: "numeric", month: "short" })} ${time}`;
    })()
    : "";

  return (
    <>
      <label class="zl-field">
        <span class="zl-label">Name</span>
        <input
          class="zl-input"
          ref={inputRef}
          defaultValue={title}
          key={`${session.id}:${title}`}
          onBlur={commit}
          onKeyDown={(event) => {
            if (event.key === "Enter") event.currentTarget.blur();
            if (event.key === "Escape") {
              event.currentTarget.value = title;
              event.currentTarget.blur();
            }
          }}
          aria-label="Session name"
        />
      </label>
      <div class="zl-field">
        <span class="zl-label">Folder</span>
        <div class="zl-input is-static zl-data">
          {path.dir && <span class="zl-path-dir">{path.dir}</span>}
          {path.base}
        </div>
        {started && (
          <div class="zl-field-meta zl-data">
            {session.worktree ? `${session.worktree} · ` : ""}started {started}
          </div>
        )}
      </div>
    </>
  );
}
