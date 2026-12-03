import { test, expect, beforeEach, afterEach, describe } from 'bun:test';
import { setState } from './store.js';

// Only the probe's own answer proves a session socket is alive after a short
// trip to the background: frames queued before the link died must not.

let now = 0;
let timers = [];
let sockets = [];
let fetched = [];
let saved;

function advance(ms) {
  const target = now + ms;
  for (;;) {
    timers.sort((a, b) => a.due - b.due);
    const next = timers[0];
    if (!next || next.due > target) break;
    timers.shift();
    now = next.due;
    next.callback();
    if (next.every) { next.due = now + next.every; timers.push(next); }
  }
  now = target;
}

class FakeSocket {
  constructor(url) {
    this.url = url;
    this.readyState = 1;
    this.sent = [];
    sockets.push(this);
  }
  send(data) { this.sent.push(data); }
  close() { this.readyState = 3; this.onclose?.(); }
}

const KEYS = ['WebSocket', 'location', 'setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'fetch', 'localStorage'];

beforeEach(() => {
  saved = Object.fromEntries(KEYS.map((k) => [k, globalThis[k]]));
  saved.dateNow = Date.now;
  now = 1_000_000;
  timers = [];
  sockets = [];
  fetched = [];
  globalThis.WebSocket = FakeSocket;
  globalThis.location = { protocol: 'http:', host: 'moa.test' };
  globalThis.localStorage = globalThis.localStorage || { getItem: () => null, setItem() {} };
  Date.now = () => now;
  globalThis.setTimeout = (callback, delay = 0) => {
    const t = { callback, due: now + delay };
    timers.push(t);
    return t;
  };
  globalThis.clearTimeout = (t) => { timers = timers.filter((x) => x !== t); };
  globalThis.setInterval = (callback, delay) => {
    const t = { callback, due: now + delay, every: delay };
    timers.push(t);
    return t;
  };
  globalThis.clearInterval = globalThis.clearTimeout;
  globalThis.fetch = (path) => {
    fetched.push(String(path));
    return new Promise(() => {});
  };
});

afterEach(() => {
  for (const k of KEYS) {
    if (saved[k] === undefined) delete globalThis[k]; else globalThis[k] = saved[k];
  }
  Date.now = saved.dateNow;
});

describe('probe evidence', () => {
  const init = JSON.stringify({ type: 'init', data: {
    messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1', last_seq: 10,
  } });

  afterEach(async () => {
    (await import('./api.js')).syncConnections([]);
  });

  // A WebView suspended in the background still has frames the OS received
  // before the link died; they are dispatched when the page runs again, which
  // can be after the visibilitychange handler that sent the probe. Such a
  // frame says nothing about the link now: only the probe's own answer does.
  test('a frame received before the probe was sent does not prove the link', async () => {
    globalThis.requestAnimationFrame = globalThis.requestAnimationFrame || (() => 1);
    const api = await import('./api.js');
    setState({ sessions: { s1: { id: 's1', messages: [], subagents: {} } }, activeSession: null, isMobile: true });
    api.syncConnections(['s1']);
    const ws = sockets.at(-1);
    ws.onmessage({ data: init });
    const result = api.probeConnections();
    // queued while hidden, delivered after resume: the stream that was running
    ws.onmessage({ data: JSON.stringify({ type: 'text_delta', seq: 11, data: { delta: 'stale' } }) });
    advance(api.PROBE_TIMEOUT_MS);
    expect(await result).toBe(false);
  });
});
