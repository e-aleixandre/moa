import { useEffect, useState } from "preact/hooks";
import { TriangleAlert } from "lucide-preact";
import { api } from "../../data/api.js";
import { addToast } from "../../data/notifications.js";

function price(usd) {
  if (!(usd > 0)) return "";
  return usd < 0.01 ? "<$0.01" : `~$${usd.toFixed(2)}`;
}

// Mount only for an expired cache. A new conversation, branch or marker gets
// its own quote; a late response from another session cannot offer a cut.
export function CacheWarning({ sessionId, dropped }) {
  const path = `/api/sessions/${sessionId}/cold-return`;
  const [quote, setQuote] = useState(null);
  const [pending, setPending] = useState(false);
  const [done, setDone] = useState(dropped);
  useEffect(() => {
    // A missed estimate must never prevent sending or imply a free message.
    api("GET", path).then(setQuote).catch(() => {});
  }, [path]);

  async function drop() {
    if (pending) return;
    setPending(true);
    try {
      const saved = await api("POST", path, {});
      setQuote({ before_usd: saved.after_usd });
      setDone(true);
    } catch (e) {
      addToast({ title: "Context update failed", detail: e.message, type: "error" });
    } finally {
      setPending(false);
    }
  }

  const full = price(quote?.before_usd);
  const reduced = price(quote?.after_usd);
  if (done) return full ? <div class="cache-warn" role="status">Next message {full}</div> : null;
  return (
    <div class="cache-warn">
      <span class="cache-warn-text" role="status">
        <TriangleAlert size={14} strokeWidth={1.75} aria-hidden="true" />
        Cache expired{full && ` · Next message ${full}`}
      </span>
      {quote?.can_drop && (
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
