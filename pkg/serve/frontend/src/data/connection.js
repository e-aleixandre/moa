// connection.js — whether moa's server can be reached, and since when it can't.
//
// navigator.onLine only knows about the device's own network: a phone on wifi
// with its VPN off, or a server restarting, both read as online. So the answer
// comes from the traffic the app already has: a frame or an open socket and any
// HTTP answer are contact; a socket that closed, one that does not open and a
// request without an answer are doubts. One doubt asks the server once
// (api.js says how); nothing here polls.
//
// A doubt says nothing for LINK_GRACE_MS: coming back from the background or
// changing network reconnects well within it.

import { setState, store } from './store.js';

export const LINK_GRACE_MS = 4000;
// A restart is over by now: from here on, waiting may not be enough.
export const LINK_LOST_MS = 20000;

let ask = () => {};
let lastContact = Date.now();
let timers = [];

export function setLinkCheck(fn) { ask = fn; }

function put(link) {
  setState({ link });
  // For the marks of running work (LinkLine.css), wherever they are drawn.
  globalThis.document?.documentElement?.toggleAttribute?.('data-link-gone', !!link && link.phase !== 'doubt');
}

// noteContact — the server was just heard. Called for every socket frame.
export function noteContact() {
  lastContact = Date.now();
  if (store.get().link) settle();
}

function settle() {
  timers.forEach(clearTimeout);
  timers = [];
  put(null);
}

// doubtLink — something that should have reached the server has not.
export function doubtLink() {
  if (store.get().link || globalThis.document?.visibilityState === 'hidden') return;
  const since = lastContact;
  const say = (phase) => put({ phase: globalThis.navigator?.onLine === false ? 'offline' : phase, since });
  put({ phase: 'doubt', since });
  timers = [
    setTimeout(() => say('reconnecting'), LINK_GRACE_MS),
    setTimeout(() => say('unreachable'), LINK_LOST_MS),
  ];
  ask();
}

// watchLink follows what the browser itself notices. A page in the background
// cannot tell anything about the network, and on its return starts clean.
export function watchLink({ doc = globalThis.document, win = globalThis.window } = {}) {
  const onOffline = () => doubtLink();
  const onVisibility = () => { if (doc.visibilityState === 'hidden' && store.get().link) settle(); };
  win.addEventListener('offline', onOffline);
  doc.addEventListener('visibilitychange', onVisibility);
  return () => {
    win.removeEventListener('offline', onOffline);
    doc.removeEventListener('visibilitychange', onVisibility);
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
