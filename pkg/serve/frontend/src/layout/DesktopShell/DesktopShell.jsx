import { openQuickShell } from "../../data/quick-shell.js";
import { useEffect, useState } from "preact/hooks";
import { SettingsScreen } from "./SettingsScreen.jsx";
import { EventsScreen } from "../../components/InboxView/EventsScreen.jsx";
import { RememberedSheet } from "../../components/RememberedSecrets/RememberedSecrets.jsx";
import { Sidebar } from "../Sidebar/Sidebar.jsx";
import { DesktopDossier } from "./DesktopDossier.jsx";
import { NewOwnerDialog } from "../../components/Owners/NewOwnerDialog.jsx";
import { useStore } from "../../hooks/useStore.js";
import { openSession } from "../../data/tile-actions.js";
import { openPalette } from "../../data/palette.js";
import { setDrawerProjectCollapsed, setSectionCollapsed, setSidebarMode } from "../../data/drawer.js";
import { closeOwner, createOwner, openOwnerConversation } from "../../data/owners.js";
import { callOwner } from "../../data/voice-call-session.js";
import { closeSession, deleteSession, resumeSession } from "../../data/session-actions.js";
import { toggleInbox } from "../../data/events.js"; // wake-on-event
import { selectDesktopChrome } from "../Sidebar/sessions.js";
import { tasksSlice } from "../../data/tasks.js";
import { attentionCount } from "../../data/schedule-model.js";
import { toggleTasksView } from "../../data/tasks-view.js";
import { consumeProviderSettings, subscribeProviderSettings } from "../../data/providers.js";
import { openSettingsView, toggleSettingsView } from "../../data/settings-view.js";
import "./DesktopShell.css";

// DesktopShell — the desktop chrome, in THREE ZONES: the other sessions on the
// left, the result in the middle, this session's dossier on the right.
// Conversation and grid only swap the middle zone, so Close / reopen / delete
// cannot drift between views. Subscribes to the roster snapshot, not the whole
// store: a streaming token must not rebuild the sidebar (which is also why the
// dossier subscribes on its own, inside DesktopDossier).
//
// The third zone is a real column only where one fits; narrower than that it
// stays the drawer it has always been. Both live at the same place in the DOM —
// the switch is in DesktopShell.css, because a media query can restyle a node
// but cannot move it.

export function DesktopShell({ version, children }) {
  const chrome = useStore(selectDesktopChrome);
  const tasksOpen = useStore((s) => s.view === "tasks");
  const tasksCount = useStore((s) => attentionCount(tasksSlice(s)));
  const settingsOpen = useStore((s) => s.view === "settings");
  // A session's provider error asks for Settings → Providers on one provider
  // (data/providers.js). The request carries IDs only.
  useEffect(() => subscribeProviderSettings((request) => {
    consumeProviderSettings(request.seq);
    openSettingsView(request);
  }), []);
  // New owner is a centred modal here, not a page of the sidebar: the column
  // is where you look for your work, and a form that takes it over hides the
  // list it was launched from.
  const [newOwnerOpen, setNewOwnerOpen] = useState(false);

  return (
    <div class="desktop-shell">
      <RememberedSheet />
      <Sidebar
        version={version}
        active={chrome.active}
        inboxOpen={chrome.inboxOpen}
        inboxCount={chrome.inboxPending}
        /* wake-on-event: the door appears once anything has ever arrived, and
           also when the inbox could NOT be read — with no list there is no way
           to know that nothing arrived, and hiding the door hides the failure. */
        inboxVisible={chrome.inbox.length > 0 || chrome.inboxHealth?.status === "error"}
        onInbox={toggleInbox}
        tasksOpen={tasksOpen}
        tasksCount={tasksCount}
        onTasks={toggleTasksView}
        onQuick={openQuickShell}
        saved={chrome.saved}
        activeId={chrome.activeId}
        mode={chrome.sidebarMode}
        onMode={setSidebarMode}
        owners={chrome.owners}
        activeOwnerId={chrome.activeOwnerId}
        onOpenOwner={(own) => openOwnerConversation(own)}
        /* The desktop has no call screen: the call shows in the owner's
           conversation, so the ☎ opens it too. */
        onCallOwner={(own) => { if (callOwner(own)) openOwnerConversation(own); }}
        onCloseOwner={(own) => { closeOwner(own); }}
        onNewOwner={() => setNewOwnerOpen(true)}
        collapsedProjects={chrome.drawerCollapsed}
        onToggleProject={setDrawerProjectCollapsed}
        collapsedSections={chrome.collapsedSections}
        onToggleSection={setSectionCollapsed}
        onSelectSession={(id) => openSession(id)}
        onNewSession={() => openPalette("create")}
        onSearch={() => openPalette("search")}
        onSettings={toggleSettingsView}
        onCloseSession={(id) => { closeSession(id).catch(() => {}); }}
        onReopenSession={(id) => { resumeSession(id).catch(() => {}); }}
        onDeleteSession={(id) => { deleteSession(id).catch(() => {}); }}
      />
      {/* Events and Settings are places like For you and Tasks: they take the
          main area, and choosing a conversation gives it back. */}
      {chrome.inboxOpen ? (
        <EventsScreen
          cards={chrome.inbox}
          health={chrome.inboxHealth}
        />
      ) : settingsOpen ? (
        <SettingsScreen version={version} soundEnabled={chrome.soundEnabled} />
      ) : children}
      <DesktopDossier />
      <NewOwnerDialog
        open={newOwnerOpen}
        onClose={() => setNewOwnerOpen(false)}
        onCreate={(spec) => createOwner(spec)}
      />
    </div>
  );
}
