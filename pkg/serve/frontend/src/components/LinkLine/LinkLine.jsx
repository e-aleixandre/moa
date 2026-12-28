import { CloudOff } from "lucide-preact";
import { retryConnection } from "../../data/api.js";
import { clockHHMM } from "../../data/util/clock.js";
import "./LinkLine.css";

const WORDS = {
  reconnecting: "Reconnecting…",
  offline: "No connection",
  unreachable: "Can’t reach moa",
};

// LinkLine — the connection, in the live bar's sentence: while it is gone,
// nothing else that line could say is known to be true. Once waiting may not be
// enough it also says how old what is on screen is.
export function LinkLine({ link }) {
  const lost = link.phase !== "reconnecting";
  return (
    <div class={`zl-live-now zl-link${lost ? " is-lost" : ""}`} role="status" aria-live="polite">
      <CloudOff size={14} strokeWidth={1.75} aria-hidden="true" />
      <span class="zl-link-t">{WORDS[link.phase]}</span>
      {lost && <span class="zl-link-since">Last updated {clockHHMM(link.since)}</span>}
      {lost && <button type="button" class="zl-link-retry" onClick={retryConnection}>Reconnect</button>}
    </div>
  );
}
