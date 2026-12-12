import { InboxView } from "./InboxView.jsx";
import { dismissEvent, dismissSource, openEventSession, retryEvents, routeEvent, routeEventToNewSession, routeEventToOwner } from "../../data/events.js";
import "./EventsScreen.css";

// EventsScreen — the desktop's Events place: the main area, like For you and
// Tasks. It used to be the sidebar's second list. A decision is a page of this
// same column (‹ in its head), and opening a routed event's session gives the
// area back to the conversation (openSession leaves the place).
export function EventsScreen({ cards, health }) {
  return (
    <main class="conversation-main ev-main" aria-label="Events">
      <InboxView
        className="ev-col"
        cards={cards}
        health={health}
        onRetry={retryEvents}
        onSend={routeEvent}
        onSendOwner={routeEventToOwner}
        onNewSession={routeEventToNewSession}
        onIgnore={dismissEvent}
        onIgnoreSource={dismissSource}
        onOpenSession={openEventSession}
      />
    </main>
  );
}
