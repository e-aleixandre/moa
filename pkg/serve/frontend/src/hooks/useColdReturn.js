import { useEffect, useState } from "preact/hooks";
import { loadColdReturn, saveKeepToolWork } from "../data/cold-return.js";
import { addToast } from "../data/notifications.js";

const TICK_MS = 15000;

// useColdReturn — whether the next message will clear old tool output, and the
// choice to keep it. The server is asked only once the cache has expired, and
// its answer holds for that expiry, model and last message alone.
export function useColdReturn(session) {
  const { id, state, model, fast, messages, cacheExpiresAt = 0, keepToolWork: keep = false } = session || {};
  const [now, setNow] = useState(() => Date.now());
  const [quote, setQuote] = useState(null);
  const [pending, setPending] = useState(false);

  const idle = (state === "idle" || state === "error") && cacheExpiresAt > 0;
  useEffect(() => {
    if (!idle) return undefined;
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), TICK_MS);
    return () => clearInterval(timer);
  }, [id, cacheExpiresAt, idle]);

  const key = idle && now >= cacheExpiresAt
    ? [id, cacheExpiresAt, model, fast, messages?.at(-1)?._msg_id].join(":")
    : "";
  useEffect(() => {
    setQuote(null);
    if (!key) return undefined;
    let live = true;
    let timer;
    // Sending clears whether or not this answer arrived, so a phone that wakes
    // without network has to ask again.
    const load = () => loadColdReturn(id).then(
      (canDrop) => { if (live) setQuote({ key, canDrop }); },
      () => { if (live) timer = setTimeout(load, TICK_MS); },
    );
    load();
    return () => { live = false; clearTimeout(timer); };
  }, [key]);

  async function toggle() {
    if (pending) return;
    setPending(true);
    try {
      const canDrop = await saveKeepToolWork(id, !keep);
      setQuote((q) => (q?.key === key ? { key, canDrop } : q));
    } catch (e) {
      addToast({ title: "Could not save your choice", detail: e.message, type: "error" });
    } finally {
      setPending(false);
    }
  }

  return { visible: !!key && quote?.key === key && quote.canDrop, keep, pending, toggle };
}
