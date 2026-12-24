import { TriangleAlert } from "lucide-preact";
import { useColdReturn } from "../../hooks/useColdReturn.js";

function price(usd) {
  if (!(usd > 0)) return "";
  return usd < 0.01 ? "<$0.01" : `~$${usd.toFixed(2)}`;
}

export function CacheWarning({ sessionId, dropped }) {
  const { beforeUSD, afterUSD, canDrop, pending, done, drop } = useColdReturn(sessionId, dropped);
  const full = price(beforeUSD);
  const reduced = price(afterUSD);
  if (done) return full ? <div class="cache-warn" role="status">Next message {full}</div> : null;
  return (
    <div class="cache-warn">
      <span class="cache-warn-text" role="status">
        <TriangleAlert size={14} strokeWidth={1.75} aria-hidden="true" />
        Cache expired{full && ` · Next message ${full}`}
      </span>
      {canDrop && (
        <div class="cache-warn-choice">
          <button type="button" class="cache-warn-action" disabled={pending} onClick={drop}>
            Drop old tool work{reduced && ` · ${reduced}`}
          </button>
          <span>Every message stays</span>
        </div>
      )}
    </div>
  );
}
