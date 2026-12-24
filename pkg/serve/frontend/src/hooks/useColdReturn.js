import { useEffect, useState } from "preact/hooks";
import { api } from "../data/api.js";
import { addToast } from "../data/notifications.js";

// Mount only for an expired cache. A new conversation, branch or marker gets
// its own quote; a late response from another session cannot offer a cut.
export function useColdReturn(sessionId, dropped) {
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

  return { beforeUSD: quote?.before_usd, afterUSD: quote?.after_usd, canDrop: !!quote?.can_drop, pending, done, drop };
}
