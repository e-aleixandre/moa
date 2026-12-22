import { useEffect } from "preact/hooks";
import { useStore } from "../../hooks/useStore.js";
import { hooksSlice, loadEventHooks, openEventHooks } from "../../data/event-hooks.js";

// useEventHooks — what the two Events hosts share: the hooks, read when the
// place opens and again with every change in the events, and where their page
// is open.
export function useEventHooks() {
  const hooks = useStore(hooksSlice);
  const hooksAt = useStore((s) => s.hooksAt);
  const events = useStore((s) => s.events);
  useEffect(() => { loadEventHooks(); }, [events]);
  return { hooks, hooksAt, openHooks: openEventHooks };
}
