// The connection as it is told (connection.js), fed through api() and the
// sockets as in the app: nothing here calls noteContact or doubtLink itself.
import { afterEach, beforeEach, expect, jest, test } from 'bun:test';

const page = { visibilityState: 'visible', hidden: false, listeners: {}, documentElement: { on: false, toggleAttribute(_, on) { this.on = on; } },
  addEventListener(t, f) { this.listeners[t] = f; }, removeEventListener() {} };
const win = { listeners: {}, addEventListener(t, f) { this.listeners[t] = f; }, removeEventListener() {} };
globalThis.document = page;
globalThis.window = win;
globalThis.location = { protocol: 'http:', host: 'moa.test' };
Object.defineProperty(globalThis, 'navigator', { value: { onLine: true }, configurable: true });

const sockets = [];
let network = 'up'; // 'up' | 'refuse' | 'swallow' | 'gateway'
let asked = [];
globalThis.WebSocket = class {
  constructor(url) {
    this.url = url; this.readyState = 0; sockets.push(this);
    if (network === 'up') setTimeout(() => { this.readyState = 1; this.onopen?.(); }, 20);
    else if (network !== 'swallow') setTimeout(() => this.onclose?.(), 20);
  }
  close() { if (this.readyState !== 3) { this.readyState = 3; this.onclose?.(); } }
  send() { if (network === 'up') setTimeout(() => this.onmessage?.({ data: '{"type":"probe_ack"}' }), 20); }
  init(extra = {}) { this.onmessage?.({ data: JSON.stringify({ type: 'init', data: { state: 'idle', messages: [], last_seq: 1, attention_namespace: 'n:1', server_instance: 'n', attention_generation: 1, ...extra } }) }); }
};
globalThis.fetch = (path, opts) => {
  asked.push(path);
  if (network === 'refuse') return Promise.reject(new TypeError('Failed to fetch'));
  if (network === 'gateway') return Promise.resolve(new Response('', { status: 502 }));
  if (network === 'swallow') return new Promise((_, no) => opts.signal?.addEventListener('abort', () => no(new DOMException('x', 'AbortError'))));
  return Promise.resolve(Response.json({}));
};

const { setState, store } = await import('./store.js');
const { api, syncConnections, reconnectAll, retryConnection } = await import('./api.js');
const { LINK_GRACE_MS, LINK_LOST_MS, linkShown, noteContact, watchLink, cutWhenLost } = await import('./connection.js');
watchLink({ doc: page, win });

const said = () => linkShown(store.get())?.phase ?? null;
// Time passes in small steps, with the promises each one leaves settled.
const wait = async (ms) => { for (let t = 0; t < ms; t += 20) { jest.advanceTimersByTime(20); for (let i = 0; i < 12; i++) await Promise.resolve(); } };
const see = (state) => { page.visibilityState = state; page.hidden = state === 'hidden'; page.listeners.visibilitychange(); };

beforeEach(() => {
  jest.useFakeTimers();
  network = 'up'; navigator.onLine = true; page.visibilityState = 'visible'; page.hidden = false;
  noteContact(); sockets.length = 0; asked = [];
  setState({ sessions: { s: { id: 's', messages: [], attentionNamespace: '' } } });
});
afterEach(() => { syncConnections([]); jest.clearAllTimers(); jest.useRealTimers(); });

test('nothing is said during the grace, then that it reconnects, then that moa cannot be reached', async () => {
  network = 'refuse';
  api('GET', '/api/sessions').catch(() => {});
  await wait(LINK_GRACE_MS - 100);
  expect(said()).toBeNull();
  await wait(200);
  expect(said()).toBe('reconnecting');
  expect(page.documentElement.on).toBe(true); // the marks of running work stand still
  await wait(LINK_LOST_MS - LINK_GRACE_MS);
  expect(said()).toBe('unreachable');
  network = 'up';
  await api('GET', '/api/sessions');
  expect(said()).toBeNull();
  expect(page.documentElement.on).toBe(false);
});

test('a device without a network says so, and one that has it but cannot reach moa does not', async () => {
  network = 'refuse'; navigator.onLine = false;
  win.listeners.offline();
  await wait(LINK_GRACE_MS + 100);
  expect(said()).toBe('offline');
});

test('the proxy of a server that is down is not the server, and an error moa words is', async () => {
  network = 'gateway';
  const error = await api('GET', '/api/x').then(() => null, (e) => e);
  expect(error).toMatchObject({ unanswered: true, status: 502, message: 'Couldn’t reach moa. Try again.' });
  await wait(LINK_GRACE_MS + 100);
  expect(said()).toBe('reconnecting');
  globalThis.fetch = ((was) => (path, o) => (path === '/api/busy' ? Promise.resolve(new Response('queue full', { status: 503 })) : was(path, o)))(globalThis.fetch);
  const refused = await api('GET', '/api/busy').then(() => null, (e) => e);
  expect(refused.unanswered).toBeUndefined();
  expect(said()).toBeNull();
});

test('a short restart goes unnoticed: the socket is back within the grace', async () => {
  syncConnections(['s']);
  await wait(40); sockets[0].init();
  network = 'refuse'; sockets[0].close();
  const heard = [];
  const stop = store.subscribe(() => heard.push(said()));
  await wait(2400);
  network = 'up';
  await wait(LINK_LOST_MS);
  stop();
  expect(heard.filter(Boolean)).toEqual([]);
});

test('coming back from the background never flickers, whatever happened meanwhile', async () => {
  syncConnections(['s']);
  await wait(40); sockets[0].init();
  // It was being told when the phone was put away.
  network = 'refuse'; sockets[0].close();
  await wait(LINK_GRACE_MS + 500);
  expect(said()).toBe('reconnecting');
  see('hidden');
  expect(said()).toBeNull();
  sockets.at(-1).close(); // iOS drops sockets and requests in the background
  await api('GET', '/api/x').catch(() => {});
  await wait(60000);
  expect(said()).toBeNull();
  network = 'up'; see('visible');
  const heard = [];
  const stop = store.subscribe(() => heard.push(said()));
  reconnectAll();
  await wait(LINK_LOST_MS);
  stop();
  expect(heard.filter(Boolean)).toEqual([]);
});

test('a network that swallows everything is noticed by the socket that does not open', async () => {
  network = 'swallow';
  syncConnections(['s']);
  await wait(2000 + LINK_GRACE_MS + 100);
  expect(said()).toBe('reconnecting');
});

test('an outage asks the server once, not on every failure, and Reconnect tries at once', async () => {
  syncConnections(['s']);
  await wait(40); sockets[0].init();
  network = 'refuse'; sockets[0].close();
  await wait(LINK_LOST_MS + 10000);
  expect(asked.filter((p) => p === '/api/version')).toHaveLength(1);
  network = 'up';
  const before = sockets.length;
  retryConnection();
  expect(sockets).toHaveLength(before + 1);
  await wait(60);
  expect(said()).toBeNull();
});

test('a send with no deadline ends once the connection is gone; one with photos only without a network', async () => {
  network = 'refuse';
  const text = cutWhenLost(false), photo = cutWhenLost(true);
  api('GET', '/api/x').catch(() => {});
  await wait(LINK_GRACE_MS + 100);
  expect(text.signal.aborted).toBe(false);
  await wait(LINK_LOST_MS);
  expect([text.signal.aborted, photo.signal.aborted]).toEqual([true, false]);
  text.stop(); photo.stop();
});

// A transcript with live work rejects the delta it asked for. That costs one
// more init, at the first retry's pace; if that one fails too, the attempts
// space out as always and none of them asks for the delta again.
test('a rejected delta is retried soon once, and does not hold the backoff down', async () => {
  setState({ sessions: { s: { id: 's', attentionNamespace: '', messages: [{ role: 'user', _msg_id: 'm1' }, { _type: 'tool_start', tool_name: 'bash', status: 'running' }] } } });
  network = 'refuse';
  syncConnections(['s']);
  await wait(8000); // failures had earned a long wait
  network = 'up';
  await wait(16000);
  const delta = sockets.at(-1);
  expect(delta.url).toContain('since_msg=m1');
  const at = sockets.length;
  delta.init({ delta_base: 'm1' });
  network = 'refuse';
  await wait(1100);
  expect(sockets).toHaveLength(at + 1);
  await wait(30000);
  const later = sockets.slice(at);
  expect(later.length).toBeLessThanOrEqual(5); // 1, 2, 4, 8, 16 s
  expect(later.every((s) => !s.url.includes('since_msg'))).toBe(true);
});
