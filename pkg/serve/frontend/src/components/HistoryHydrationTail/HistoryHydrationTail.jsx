import { CloudOff } from "lucide-preact";
import { Button, Spinner } from "../../primitives/index.js";
import { StreamingSkeleton } from "../StreamingSkeleton/StreamingSkeleton.jsx";
import "./HistoryHydrationTail.css";

export function historyHydrationTailVisible(session) {
  return !!(session?.historyStale || (
    session?.historyPending && session.historyTailNeeded && session.historyTailReady
  ));
}

// HistoryHydrationTail reserves a visible tail while the socket's init snapshot
// replaces a cached transcript. A session with no cache gets a full stream
// skeleton, so the empty surface reads as a conversation loading in place.
export function HistoryHydrationTail({ hasCachedTranscript, stale = false, onRetry }) {
  if (stale) {
    return (
      <div class="history-hydration history-hydration--stale" role="status">
        <CloudOff size={16} strokeWidth={1.6} aria-hidden="true" />
        <span>{hasCachedTranscript ? "Messages may be out of date" : "Couldn’t load messages"}</span>
        {onRetry && <Button variant="ghost" size="sm" className="history-hydration-retry" onClick={onRetry}>Retry</Button>}
      </div>
    );
  }

  if (!hasCachedTranscript) {
    return (
      <div class="history-hydration history-hydration--empty" role="status">
        <div class="history-hydration-skeleton" aria-hidden="true">
          <StreamingSkeleton className="history-hydration-skeleton-user" widths={["86%", "54%"]} />
          <StreamingSkeleton widths={["94%", "88%", "61%"]} />
          <StreamingSkeleton className="history-hydration-skeleton-tool" widths={["100%", "100%"]} />
          <StreamingSkeleton widths={["90%", "72%", "43%"]} />
        </div>
        <span class="history-hydration-sr">Loading conversation</span>
      </div>
    );
  }

  return (
    <div class="history-hydration history-hydration--sync" role="status">
      <Spinner size={12} color="overlay1" />
      Syncing…
    </div>
  );
}
