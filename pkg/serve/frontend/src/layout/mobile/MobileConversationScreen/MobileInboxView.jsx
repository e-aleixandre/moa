import { InboxView } from "../../../components/InboxView/InboxView.jsx";
import { useRef } from "preact/hooks";
import { EventHooks } from "../../../components/EventHooks/EventHooks.jsx";
import { useEventHooks } from "../../../components/EventHooks/useEventHooks.js";
import "./MobileInboxView.css";

// wake-on-event — MobileInboxView: the Events place, full screen over the
// conversation with ☰ at its root. It is a place you GO to, not a section that
// grows inside the session list: nothing on the conversation screen moves when an event
// arrives, and coming back leaves the transcript exactly where it was.
//
// The list itself is the shared InboxView (variant="sheet"), so the phone and
// the desktop cannot drift about what a row says. The head lives inside that
// component; this wrapper is only the screen.
//
// Hooks is a page of it: it slides over the list, which stays mounted behind.
export function MobileInboxView(props) {
  const { hooks, hooksAt, openHooks } = useEventHooks();
  const rootRef = useRef(null);
  return (
    <div class="minbox is-place" role="main" aria-label="Events" tabIndex={-1}>
      <div class={`zl-set-layer${hooksAt ? " is-under" : ""}`} ref={rootRef} inert={hooksAt ? true : undefined}>
        <InboxView {...props} variant="sheet" menu hooks={hooks} onHooks={openHooks} />
      </div>
      {hooksAt && <EventHooks phone at={hooksAt} rootRef={rootRef} />}
    </div>
  );
}
