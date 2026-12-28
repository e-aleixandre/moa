import { useState, useEffect } from "preact/hooks";
import { useStore } from "../../hooks/useStore.js";
import { linkShown } from "../connection.js";

// useElapsed re-renders every second while `startedAt` (ms epoch) is set,
// returning the elapsed ms since then. Shared by the tool-group live row on
// both frontends (the shared ActivityLedger card); the caller shows the timer
// only past its own threshold (3s — fast tools never flicker a timer). It stands
// still while the connection is gone: whether that work still runs is not known.
export function useElapsed(startedAt) {
  const [now, setNow] = useState(() => Date.now());
  const paused = useStore((s) => !!linkShown(s));
  useEffect(() => {
    if (!startedAt || paused) return;
    setNow(Date.now());
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, [startedAt, paused]);
  if (!startedAt) return 0;
  return Math.max(0, now - startedAt);
}
