import { useState } from "preact/hooks";
import { ChevronDown, ChevronRight, ChevronUp, Plus, Search, Terminal } from "lucide-preact";
import { PendingReports, reportCount } from "../../../components/Owners/PendingReports.jsx";
import { OwnerAvatarFor } from "../../../components/Owners/OwnerAvatar.jsx";
import { PlaceMenu } from "../../../components/PlaceMenu/PlaceMenu.jsx";
import { SessionRow } from "../../../components/SessionRow/SessionRow.jsx";
import { openDrawer } from "../../../data/drawer.js";
import { forYouCount, openForYouView, unreadNewsCount } from "../../../data/for-you.js";
import { openPalette } from "../../../data/palette.js";
import { attentionCount } from "../../../data/schedule-model.js";
import { tasksSlice } from "../../../data/tasks.js";
import { openTasksView } from "../../../data/tasks-view.js";
import { projectName } from "../../../data/util/format.js";
import { useStore } from "../../../hooks/useStore.js";
import { SidebarDoors } from "../../Sidebar/Sidebar.jsx";
import "./MobileEmptyState.css";

// One row by default, not a second horizontal gesture beside the drawer edge.
const OWNERS_PER_ROW = 4;
// The face communicates this visually, but is hidden from screen readers.
const OWNER_STATUS = { asks: "needs you", error: "stopped with an error", unread: "unread", working: "working", idle: "idle", saved: "closed" };

function Owners({ owners, onOwner }) {
  const [expanded, setExpanded] = useState(false);
  const Chevron = expanded ? ChevronUp : ChevronDown;
  return (
    <section>
      <div class="mhome-heading">
        <h2>Owners</h2>
        {owners.length > OWNERS_PER_ROW && (
          <button
            type="button"
            aria-expanded={expanded}
            aria-label={expanded ? "Show less" : `All ${owners.length} owners`}
            onClick={() => setExpanded(!expanded)}
          >
            {expanded ? "Show less" : `All ${owners.length}`} <Chevron size={15} aria-hidden="true" />
          </button>
        )}
      </div>
      <div class="mhome-owners">
        {(expanded ? owners : owners.slice(0, OWNERS_PER_ROW)).map((owner) => (
          <button
            type="button"
            key={owner.id}
            aria-label={`${owner.name}, project owner, ${OWNER_STATUS[owner.session_state === "error" ? "error" : owner.state]}${owner.pendingReports?.count > 0 ? `, ${reportCount(owner.pendingReports.count)} pending` : ""}`}
            onClick={() => onOwner(owner)}
          >
            <OwnerAvatarFor owner={owner} state={owner.state} size={46} />
            <span class="mhome-owner-name">{owner.name}</span>
            {owner.pendingReports?.count > 0 && <PendingReports batch={owner.pendingReports} />}
          </button>
        ))}
      </div>
    </section>
  );
}

export function MobileEmptyState({ chrome, onOwner, onSelect, onNew, onQuick }) {
  const { recentSaved, recentOwners, activeCount, savedCount } = chrome;
  const sessions = activeCount + savedCount;
  const browse = sessions === 1 ? "View all" : `All ${sessions}`;
  const firstRun = !sessions && !recentOwners.length;
  const waiting = useStore(forYouCount);
  const news = useStore(unreadNewsCount);
  const tasks = useStore((s) => attentionCount(tasksSlice(s)));
  return (
    <main class={`mhome${firstRun ? " is-first" : ""}`}>
      <header class="mhome-head">
        <PlaceMenu />
        <h1>moa</h1>
        <button type="button" aria-label="Search" onClick={() => openPalette("search")}>
          <Search size={20} aria-hidden="true" />
        </button>
        <button type="button" aria-label="Quick terminal" onClick={onQuick}>
          <Terminal size={20} aria-hidden="true" />
        </button>
      </header>
      <div class="mhome-body">
        <SidebarDoors
          phone
          forYou={{ n: waiting, news, onOpen: openForYouView }}
          tasksCount={tasks}
          onTasks={() => openTasksView()}
        />
        {recentOwners.length > 0 && <Owners owners={recentOwners} onOwner={onOwner} />}
        {sessions > 0 && (
          <section>
            <div class="mhome-heading">
              <h2>{recentSaved.length ? "Recent sessions" : "Sessions"}</h2>
              <button type="button" aria-label={`${browse} sessions`} onClick={() => openDrawer("list")}>
                {browse} <ChevronRight size={15} aria-hidden="true" />
              </button>
            </div>
            {recentSaved.length > 0 && (
              <div class="mhome-recents">
                {recentSaved.map((row) => {
                  const project = projectName(row.path) || row.path;
                  return (
                    <SessionRow
                      key={row.id}
                      title={row.title}
                      state="saved"
                      when={row.when}
                      project={project}
                      path={project}
                      onClick={() => onSelect(row.id)}
                    />
                  );
                })}
              </div>
            )}
          </section>
        )}
        {firstRun && (
          <div class="mhome-welcome">
            <img src="/icon-192.png" width="72" height="72" alt="" />
            <h2>Welcome to moa</h2>
            <p>Start your first session in a project folder.</p>
          </div>
        )}
        <button type="button" class="mhome-new" onClick={onNew}>
          <Plus size={19} aria-hidden="true" /> New session
        </button>
      </div>
    </main>
  );
}
