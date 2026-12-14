import { useState, useEffect } from 'preact/hooks';

// useCanTranscribe — whether the backend has speech-to-text configured.
//
// The answer is a property of the server, not of any one component, and it
// cannot change while the page is open, so it is fetched once and shared by
// every caller instead of each one hitting /api/capabilities on mount.
let cached = null;
let inFlight = null;
const subscribers = new Set();

export function loadCapabilities() {
  if (cached !== null) return Promise.resolve(cached);
  if (!inFlight) {
    inFlight = fetch('/api/capabilities', { headers: { 'X-Moa-Request': '1' } })
      .then((r) => r.json())
      .then((caps) => {
        cached = {
          transcribe: !!caps?.transcribe,
          transcribe_live: !!caps?.transcribe_live,
          goal_flags: Array.isArray(caps?.goal_flags) ? caps.goal_flags : [],
        };
        return cached;
      })
      .catch(() => {
        // A failed probe means "no voice" for now, but must not be cached as a
        // permanent no: a later mount retries.
        inFlight = null;
        return { transcribe: false, transcribe_live: false, goal_flags: [] };
      })
      .then((value) => {
        subscribers.forEach((fn) => fn(value.transcribe));
        return value;
      });
  }
  return inFlight;
}

export function useCanTranscribe() {
  const [can, setCan] = useState(cached ? cached.transcribe : false);

  useEffect(() => {
    if (cached !== null) {
      setCan(cached.transcribe);
      return undefined;
    }
    subscribers.add(setCan);
    loadCapabilities();
    return () => subscribers.delete(setCan);
  }, []);

  return can;
}

// Exposed for tests, which need each case to start from a clean slate.
export function __resetCanTranscribeCache() {
  cached = null;
  inFlight = null;
  subscribers.clear();
}
