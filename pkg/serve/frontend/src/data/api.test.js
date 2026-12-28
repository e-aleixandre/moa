import { test, expect, beforeEach } from 'bun:test';
import { store, setState } from './store.js';

const { api, getVersion, acknowledgeVisibleAttentionThrough } = await import('./api.js?timeout-test');

beforeEach(() => {
  setState({ sessions: {}, activeSession: null, isMobile: true });
});

test('getVersion bypasses the HTTP cache', async () => {
  const originalFetch = globalThis.fetch;
  let options;
  globalThis.fetch = (_, nextOptions) => {
    options = nextOptions;
    return Promise.resolve(new Response('{"current":"dev"}'));
  };
  try {
    await getVersion();
    expect(options.cache).toBe('no-store');
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('api aborts a request that exceeds its timeout', async () => {
  const originalFetch = globalThis.fetch;
  let signal;
  globalThis.fetch = (path, options) => new Promise((_, reject) => {
    if (path !== '/api/sessions') return; // what the timeout makes it ask the server
    signal = options.signal;
    signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')));
  });
  try {
    await expect(api('GET', '/api/sessions', undefined, { timeoutMs: 5 }))
      .rejects.toMatchObject({ name: 'TimeoutError', unanswered: true, message: 'moa took too long to answer. Try again.' });
    expect(signal.aborted).toBe(true);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('api leaves requests without a timeout pending and un-aborted', async () => {
  const originalFetch = globalThis.fetch;
  let options;
  let resolveFetch;
  globalThis.fetch = (_, nextOptions) => {
    options = nextOptions;
    return new Promise((resolve) => { resolveFetch = resolve; });
  };
  try {
    const request = api('POST', '/api/sessions', {}, { timeoutMs: 0 });
    await Promise.resolve();
    expect(options.signal).toBeUndefined();
    const result = await Promise.race([
      request.then(() => 'settled', () => 'rejected'),
      new Promise((resolve) => setTimeout(() => resolve('pending'), 10)),
    ]);
    expect(result).toBe('pending');
    resolveFetch(new Response('', { status: 204 }));
    await expect(request).resolves.toBeNull();
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('api clears its timeout after a successful response', async () => {
  const originalFetch = globalThis.fetch;
  const originalSetTimeout = globalThis.setTimeout;
  const originalClearTimeout = globalThis.clearTimeout;
  const timers = new Set();
  globalThis.fetch = () => Promise.resolve(new Response('{"ok":true}'));
  globalThis.setTimeout = (callback, delay) => {
    const timer = { callback, delay };
    timers.add(timer);
    return timer;
  };
  globalThis.clearTimeout = (timer) => timers.delete(timer);
  try {
    await expect(api('GET', '/api/sessions', undefined, { timeoutMs: 5 })).resolves.toEqual({ ok: true });
    expect(timers.size).toBe(0);
  } finally {
    globalThis.fetch = originalFetch;
    globalThis.setTimeout = originalSetTimeout;
    globalThis.clearTimeout = originalClearTimeout;
  }
});




test('a cursor acknowledgement posts its selected init boundary', async () => {
  const originalFetch = globalThis.fetch;
  const reads = [];
  globalThis.fetch = (path) => {
    reads.push(path);
    return Promise.resolve(new Response('', { status: 204 }));
  };
  setState({ sessions: { s1: {
    id: 's1', unseen: true, unseenSeq: 7, attentionNamespace: 'instance-a:1', subagents: {},
  } } });
  try {
    await expect(acknowledgeVisibleAttentionThrough('s1', 42, 'instance-a:1')).resolves.toBe(true);
    expect(reads).toEqual(['/api/sessions/s1/read?through_seq=42&attention_namespace=instance-a%3A1']);
    expect(store.get().sessions.s1).toMatchObject({ ackedThroughSeq: 42, unseen: false });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('a hidden tab never posts a cursor acknowledgement', async () => {
  const originalFetch = globalThis.fetch;
  const originalDocument = globalThis.document;
  let calls = 0;
  globalThis.fetch = () => { calls += 1; return Promise.resolve(new Response('', { status: 204 })); };
  Object.defineProperty(globalThis, 'document', { configurable: true, value: { hidden: true } });
  setState({ sessions: { s1: { id: 's1', attentionNamespace: 'instance-a:1', subagents: {} } } });
  try {
    await expect(acknowledgeVisibleAttentionThrough('s1', 42, 'instance-a:1')).resolves.toBe(false);
    expect(calls).toBe(0);
  } finally {
    globalThis.fetch = originalFetch;
    if (originalDocument === undefined) delete globalThis.document;
    else Object.defineProperty(globalThis, 'document', { configurable: true, value: originalDocument });
  }
});

// The distinction between "the server answered a rejection" and "no answer
// arrived" is what lets a caller stay silent when a suspended PWA kills an
// in-flight request: only the former proves the operation failed.
test('an answered rejection carries its HTTP status, a dead request carries none', async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = () => Promise.resolve(new Response('queue full', { status: 503 }));
    const answered = await api('POST', '/api/x', {}).then(() => null, (e) => e);
    expect(answered.status).toBe(503);

    globalThis.fetch = () => Promise.reject(new TypeError('Load failed'));
    const dead = await api('POST', '/api/x', {}).then(() => null, (e) => e);
    expect(dead.status).toBeUndefined();
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test('a native 401 renews the browser session instead of reconnecting forever', async () => {
  const originalFetch = globalThis.fetch;
  const originalBridge = globalThis.MoaNativeAuth;
  const originalLocation = globalThis.location;
  let renewals = 0;
  let reloads = 0;
  globalThis.fetch = () => Promise.resolve(new Response('unauthorized', { status: 401 }));
  globalThis.MoaNativeAuth = { reauthorize: async () => { renewals += 1; } };
  globalThis.location = { reload: () => { reloads += 1; } };
  try {
    await expect(api('GET', '/api/sessions')).rejects.toThrow('401: unauthorized');
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(renewals).toBe(1);
    expect(reloads).toBe(1);
  } finally {
    globalThis.fetch = originalFetch;
    if (originalBridge === undefined) delete globalThis.MoaNativeAuth;
    else globalThis.MoaNativeAuth = originalBridge;
    if (originalLocation === undefined) delete globalThis.location;
    else globalThis.location = originalLocation;
  }
});
