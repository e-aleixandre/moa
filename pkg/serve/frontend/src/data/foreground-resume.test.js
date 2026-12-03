import { test, expect, beforeEach, afterEach, describe } from 'bun:test';
import { setState } from './store.js';

// Coming back after a few seconds in another app used to close and reopen
// every socket and re-read every list; now a short absence keeps the sockets
// that prove they still carry traffic, and a long one (or a page restored from
// the back/forward cache) rebuilds everything, the global sockets included.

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

describe('watchForeground', () => {
  function page(visibility = 'visible') {
    const listeners = { doc: {}, win: {} };
    const on = (bag) => (type, fn) => { bag[type] = fn; };
    const off = (bag) => (type) => { delete bag[type]; };
    const doc = { visibilityState: visibility, addEventListener: on(listeners.doc), removeEventListener: off(listeners.doc) };
    const win = { addEventListener: on(listeners.win), removeEventListener: off(listeners.win) };
    const calls = [];
    return {
      doc, win, calls, listeners,
      hide() { doc.visibilityState = 'hidden'; listeners.doc.visibilitychange(); },
      show() { doc.visibilityState = 'visible'; listeners.doc.visibilitychange(); },
    };
  }

  async function watch(p) {
    const { watchForeground } = await import('./foreground.js');
    return watchForeground({
      doc: p.doc, win: p.win, now: () => now,
      onHide: () => p.calls.push('hide'),
      onReturn: ({ short }) => p.calls.push(short ? 'short' : 'long'),
    });
  }

  test('a few seconds away is a short absence, half a minute a long one', async () => {
    const p = page();
    await watch(p);
    p.hide(); now += 3000; p.show();
    p.hide(); now += 30000; p.show();
    expect(p.calls).toEqual(['hide', 'short', 'hide', 'long']);
  });

  test('pagehide counts as leaving, once', async () => {
    const p = page();
    await watch(p);
    p.listeners.win.pagehide();
    now += 2000;
    p.hide();
    now += 2000;
    p.show();
    expect(p.calls).toEqual(['hide', 'short']);
  });

  test('a page restored from the back/forward cache rebuilds, however short the trip', async () => {
    const p = page();
    await watch(p);
    p.listeners.win.pagehide();
    now += 1000;
    p.listeners.win.pageshow({ persisted: true });
    // The visibilitychange that may follow is the same return.
    p.show();
    expect(p.calls).toEqual(['hide', 'long']);
    // An ordinary (non-bfcache) pageshow is not a return.
    p.listeners.win.pageshow({ persisted: false });
    expect(p.calls).toEqual(['hide', 'long']);
  });

  test('a page that starts hidden has nothing fresh to keep', async () => {
    const p = page('hidden');
    await watch(p);
    p.show();
    expect(p.calls).toEqual(['long']);
  });
});

describe('probeConnections', () => {
  const init = JSON.stringify({ type: 'init', data: {
    messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1',
  } });

  async function connected() {
    const api = await import('./api.js');
    setState({ sessions: { s1: { id: 's1', messages: [], subagents: {} } }, activeSession: null, isMobile: true });
    api.syncConnections(['s1']);
    const ws = sockets.at(-1);
    ws.onmessage({ data: init });
    return { api, ws };
  }

  afterEach(async () => {
    (await import('./api.js')).syncConnections([]);
  });

  test('a socket that answers is kept as it is', async () => {
    const { api, ws } = await connected();
    const result = api.probeConnections();
    expect(ws.sent.map((f) => JSON.parse(f).type)).toContain('probe');
    advance(200);
    ws.onmessage({ data: JSON.stringify({ type: 'probe_ack' }) });
    expect(await result).toBe(true);
    expect(sockets).toHaveLength(1);
    expect(ws.readyState).toBe(1);
  });

  test('a silent socket (half-open, or a server too old to answer) fails the probe', async () => {
    const { api } = await connected();
    const result = api.probeConnections();
    advance(api.PROBE_TIMEOUT_MS);
    expect(await result).toBe(false);
  });

  test('a socket that closed while away fails the probe', async () => {
    const { api, ws } = await connected();
    ws.readyState = 3;
    expect(await api.probeConnections()).toBe(false);
  });

  test('with no conversation open there is nothing to prove the link', async () => {
    const api = await import('./api.js');
    api.syncConnections([]);
    expect(await api.probeConnections()).toBe(false);
  });
});

describe('global sockets on return', () => {
  test('tasks: a long absence replaces even an OPEN socket, a short one keeps it', async () => {
    const tasks = await import('./tasks.js?foreground-resume');
    tasks.startTasksSync();
    expect(sockets).toHaveLength(1);
    const first = sockets[0];

    tasks.resumeTasksSync({ keep: true });
    expect(sockets).toHaveLength(1);

    tasks.resumeTasksSync(); // half-open looks OPEN
    expect(sockets).toHaveLength(2);
    expect(first.readyState).toBe(3);
    // The old socket's close does not schedule a second dial.
    advance(60000);
    expect(sockets).toHaveLength(2);

    sockets[1].readyState = 3;
    tasks.resumeTasksSync({ keep: true });
    expect(sockets).toHaveLength(3);
  });

  test('call requests: a long absence replaces even an OPEN socket, a short one keeps it', async () => {
    const calls = await import('./call-requests.js?foreground-resume');
    calls.startCallRequestsSync();
    const before = sockets.length;
    const first = sockets.at(-1);

    calls.resumeCallRequestsSync({ keep: true });
    expect(sockets).toHaveLength(before);

    calls.resumeCallRequestsSync();
    expect(sockets).toHaveLength(before + 1);
    expect(first.readyState).toBe(3);
    advance(60000);
    expect(sockets).toHaveLength(before + 1);
  });
});

describe('poll cadence', () => {
  const polled = () => fetched.filter((p) => /^\/api\/sessions(\?|$)/.test(p)).length;

  test('a short absence resumes the 15 s cadence instead of starting over', async () => {
    const actions = await import('./session-actions.js');
    actions.startPolling();
    advance(15000);
    expect(polled()).toBe(1);
    advance(5000);
    actions.stopPolling(); // hidden 5 s after a tick
    advance(3000);
    actions.startPolling({ resume: true });
    expect(polled()).toBe(1); // nothing read on the way back
    advance(6999);
    expect(polled()).toBe(1);
    advance(1); // 15 s after the last tick, not 15 s after the return
    expect(polled()).toBe(2);
    advance(15000);
    expect(polled()).toBe(3);
    actions.stopPolling();
  });

  test('a resume after more than one period reads at once', async () => {
    const actions = await import('./session-actions.js');
    actions.startPolling();
    advance(15000);
    actions.stopPolling();
    advance(20000);
    actions.startPolling({ resume: true });
    advance(0);
    expect(polled()).toBe(2);
    actions.stopPolling();
  });

  test('usage keeps its minute instead of reading on a short return', async () => {
    const actions = await import('./session-actions.js');
    const usage = () => fetched.filter((p) => p === '/api/usage').length;
    actions.startUsagePolling();
    expect(usage()).toBe(1);
    advance(10000);
    actions.stopUsagePolling();
    advance(3000);
    actions.startUsagePolling({ resume: true });
    expect(usage()).toBe(1);
    advance(47000);
    expect(usage()).toBe(2);
    actions.stopUsagePolling();
  });
});
