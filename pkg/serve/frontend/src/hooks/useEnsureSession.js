import { useEffect } from "preact/hooks";
import { useStore } from "./useStore.js";
import { ensureSession, hasDeferredSavedSessions, retainSavedSessions } from "../data/session-actions.js";

// useEnsureSession resolves one or more referenced session IDs on demand (batched
// in a single microtask) when cold start deferred the parked saved archive.
export function useEnsureSession(idOrIds) {
  const key = Array.isArray(idOrIds) ? idOrIds.filter(Boolean).join(",") : (idOrIds || "");
  const needed = useStore((s) => {
    if (!key || !hasDeferredSavedSessions(s)) return "";
    const ids = Array.isArray(idOrIds) ? idOrIds : [idOrIds];
    return ids.filter((id) => id && !s.sessions[id] && !s.missingSessions?.[id]).join(",");
  });
  useEffect(() => {
    if (!needed) return;
    for (const id of needed.split(",")) {
      if (id) ensureSession(id);
    }
  }, [needed]);
}

// useSavedSessions declares that an active surface needs the complete saved
// session archive, waiting for cold-start counts and retrying on re-entry.
export function useSavedSessions(active = true) {
  useEffect(() => (active ? retainSavedSessions() : undefined), [active]);
}
