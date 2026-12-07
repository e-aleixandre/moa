// What the address pill says. The proxy answers for itself, so "the page is
// open" says nothing about the dev server behind it: the backend probes the
// target and the shell only interprets the answers.

export const POLL_MS = 5000;
// One failed probe is often a hot reload restarting the server. Two in a row,
// ~10s apart, is a server that is not coming back on its own.
export const MISSES_TO_DOWN = 2;

export const INITIAL_PROBE = { misses: 0 };

// recordProbe folds one /api/preview/target?probe=1 answer into the streak.
// An answer without a boolean `target_reachable` (older backend, no target) is
// no evidence either way and leaves the streak alone.
export function recordProbe(probe, status) {
  const reachable = status?.target_reachable;
  if (reachable === true) return probe.misses === 0 ? probe : INITIAL_PROBE;
  if (reachable === false) return { misses: probe.misses + 1 };
  return probe;
}

// previewStatus -> "live" | "connecting" | "down". Loading wins over a stale
// streak: a restart in progress is "Connecting…", not "Not answering".
export function previewStatus({ loading, probe }) {
  if (loading) return "connecting";
  return probe.misses >= MISSES_TO_DOWN ? "down" : "live";
}

export const STATUS_WORD = { live: "Live", connecting: "Connecting…", down: "Not answering" };
export const STATUS_TONE = { live: "green", connecting: "amber", down: "red" };

// Polling runs only while someone can see the preview.
export function shouldPoll({ open, hasApp, visible }) {
  return !!open && !!hasApp && !!visible;
}
