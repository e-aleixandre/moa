// connection.js — what is said about the connection of the conversation on
// screen, worked out from what is true now: since when a visible conversation
// has no live socket (api.js), whether the device has a network, and since when
// the page is in sight. No other request counts: an HTTP answer does not bring
// a conversation up to date.
//
// navigator.onLine only knows about the device's own network: a phone on wifi
// with its VPN off, or a server restarting, both read as online.

import { setState, store } from './store.js';

// Nothing is said before this: coming back from the background or a short
// restart reconnects well within it.
export const LINK_GRACE_MS = 4000;
// A restart is over by now: from here on, waiting may not be enough.
export const LINK_LOST_MS = 20000;

let downSince = null;
let seenSince = 0;
let timer = null;

// setDownSince — since when some visible conversation has no live socket, or
// null when all of them do.
export function setDownSince(at) {
  if (at === downSince) return;
  downSince = at;
  refreshLink();
}

function phaseNow(waited) {
  if (waited < LINK_GRACE_MS) return 'doubt';
  if (globalThis.navigator?.onLine === false) return 'offline';
  return waited < LINK_LOST_MS ? 'reconnecting' : 'unreachable';
}

export function refreshLink() {
  clearTimeout(timer);
  if (downSince === null || globalThis.document?.visibilityState === 'hidden') { put(null); return; }
  const waited = Date.now() - Math.max(downSince, seenSince);
  put(phaseNow(waited));
  const next = [LINK_GRACE_MS, LINK_LOST_MS].find((ms) => ms > waited);
  if (next) timer = setTimeout(refreshLink, next - waited);
}

function put(phase) {
  if ((store.get().link?.phase ?? null) === phase) return;
  setState({ link: phase && { phase, since: downSince } });
  // For the marks of running work (LinkLine.css), wherever they are drawn.
  globalThis.document?.documentElement?.toggleAttribute?.('data-link-gone', !!phase && phase !== 'doubt');
}

// watchLink — what changes without a socket saying so. A page in the
// background cannot tell anything about the network, so its wait starts again
// on its return.
export function watchLink({ onOffline, doc = globalThis.document, win = globalThis.window } = {}) {
  const network = () => { refreshLink(); if (globalThis.navigator?.onLine === false) onOffline?.(); };
  const visibility = () => { if (doc.visibilityState !== 'hidden') seenSince = Date.now(); refreshLink(); };
  win.addEventListener('offline', network);
  win.addEventListener('online', network);
  doc.addEventListener('visibilitychange', visibility);
  return () => {
    win.removeEventListener('offline', network);
    win.removeEventListener('online', network);
    doc.removeEventListener('visibilitychange', visibility);
  };
}

// linkShown — the connection as the user is told about it, or null.
export const linkShown = (state) => (state.link && state.link.phase !== 'doubt' ? state.link : null);

// cutWhenLost gives a request that waits without a deadline a way to end: it
// is given up once the connection is known to be gone. A heavy one can fill a
// weak uplink until nothing else gets through, so only the device saying it has
// no network ends it.
export function cutWhenLost(heavy) {
  const controller = new AbortController();
  const stop = store.subscribe(() => {
    const phase = store.get().link?.phase;
    if (phase === 'offline' || (phase === 'unreachable' && !heavy)) controller.abort();
  });
  return { signal: controller.signal, stop };
}
