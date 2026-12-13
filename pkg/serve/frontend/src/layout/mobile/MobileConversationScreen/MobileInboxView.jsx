import { InboxView } from "../../../components/InboxView/InboxView.jsx";
import "./MobileInboxView.css";

// wake-on-event — MobileInboxView: the Events place, full screen over the
// conversation with ☰ at its root. It is a place you GO to, not a section that
// grows inside the session list: nothing on the conversation screen moves when an event
// arrives, and coming back leaves the transcript exactly where it was.
//
// The list itself is the shared InboxView (variant="sheet"), so the phone and
// the desktop cannot drift about what a row says. The head lives inside that
// component; this wrapper is only the screen.
export function MobileInboxView(props) {
  return (
    <div class="minbox is-place" role="main" aria-label="Events" tabIndex={-1}>
      <InboxView {...props} variant="sheet" menu />
    </div>
  );
}
