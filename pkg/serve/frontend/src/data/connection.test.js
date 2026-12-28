// The connection as it is told (connection.js), fed through api() and the
// sockets as in the app: nothing here tells it the state.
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
let autoInit = true; // the server says hello on its own
globalThis.WebSocket = class {
  constructor(url) {
    this.url = url; this.readyState = 0; sockets.push(this);
    if (network === 'up' || network === 'http-only') setTimeout(() => { if (network === 'http-only') return this.onclose?.(); this.readyState = 1; this.onopen?.(); if (autoInit) this.init(); }, 20);
    else if (network !== 'swallow') setTimeout(() => this.onclose?.(), 20);
  }
  close() { if (this.readyState !== 3) { this.readyState = 3; this.onclose?.(); } }
  send() { if (network === 'up' && !this.half) setTimeout(() => this.onmessage?.({ data: '{"type":"probe_ack"}' }), 20); }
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
const { api, doubtSockets, probeConnections, syncConnections, reconnectAll, retryConnection } = await import('./api.js');
const { LINK_GRACE_MS, LINK_LOST_MS, linkShown, watchLink, cutWhenLost } = await import('./connection.js');
watchLink({ onOffline: doubtSockets, doc: page, win });

const said = () => linkShown(store.get())?.phase ?? null;
// Time passes in small steps, with the promises each one leaves settled.
const wait = async (ms) => { for (let t = 0; t < ms; t += 20) { jest.advanceTimersByTime(20); for (let i = 0; i < 12; i++) await Promise.resolve(); } };
const see = (state) => { page.visibilityState = state; page.hidden = state === 'hidden'; page.listeners.visibilitychange(); };

beforeEach(() => {
  jest.useFakeTimers();
  network = 'up'; navigator.onLine = true; page.visibilityState = 'visible'; page.hidden = false; autoInit = true;
  page.listeners.visibilitychange(); // each test starts on a page just seen
  sockets.length = 0; asked = [];
  setState({ sessions: { s: { id: 's', messages: [], attentionNamespace: '' } } });
});
afterEach(() => { syncConnections([]); jest.clearAllTimers(); jest.useRealTimers(); });

// The conversation is open and live, and its socket goes with the network.
async function live() { syncConnections(['s']); await wait(40); expect(store.get().link).toBeNull(); }
const cut = (how = 'refuse') => { network = how; sockets.at(-1).close(); };

test('nothing is said during the grace, then that it reconnects, then that moa cannot be reached', async () => {
  await live(); cut();
  const at = Date.now();
  await wait(LINK_GRACE_MS - 100);
  expect(said()).toBeNull();
  await wait(200);
  expect(said()).toBe('reconnecting');
  expect(page.documentElement.on).toBe(true); // the marks of running work stand still
  await wait(LINK_LOST_MS - LINK_GRACE_MS);
  expect(said()).toBe('unreachable');
  expect(store.get().link.since).toBe(at); // what is on screen was true until then
  network = 'up'; retryConnection();
  await wait(60);
  expect(said()).toBeNull();
  expect(page.documentElement.on).toBe(false);
});

test('sockets that cannot connect are told although every other request is answered', async () => {
  await live(); cut('http-only');
  for (let i = 0; i < 5; i++) { await api('GET', '/api/version'); await wait(1000); }
  expect(said()).toBe('reconnecting');
  for (let i = 0; i < 16; i++) { await api('GET', '/api/version'); await wait(1000); }
  expect(said()).toBe('unreachable');
});

test('what it says follows the network of the device, both ways', async () => {
  await live();
  navigator.onLine = false; win.listeners.offline(); cut();
  await wait(LINK_GRACE_MS + 100);
  expect(said()).toBe('offline');
  await wait(1000);
  navigator.onLine = true; win.listeners.online(); // moa is still down
  expect(said()).toBe('reconnecting');
  await wait(LINK_LOST_MS);
  expect(said()).toBe('unreachable');
  navigator.onLine = false; win.listeners.offline();
  expect(said()).toBe('offline');
});

test('a device without a network is not told so while its conversation is live', async () => {
  await live(); // moa on this same computer
  navigator.onLine = false; win.listeners.offline();
  await wait(LINK_LOST_MS);
  expect(said()).toBeNull();
  expect(sockets).toHaveLength(1);
});

test('a socket that opens and closes with nothing said does not count as back', async () => {
  await live(); cut(); autoInit = false;
  await wait(500); network = 'up';
  for (let t = 0; t < LINK_GRACE_MS; t += 100) { await wait(100); if (sockets.at(-1).readyState === 1) sockets.at(-1).close(); }
  expect(said()).toBe('reconnecting');
});

test('the proxy of a server that is down is not the server, and an error moa words is', async () => {
  await live(); cut('gateway');
  const error = await api('GET', '/api/x').then(() => null, (e) => e);
  expect(error).toMatchObject({ unanswered: true, status: 502, message: 'Couldn’t reach moa. Try again.' });
  await wait(LINK_GRACE_MS + 100);
  expect(said()).toBe('reconnecting');
  globalThis.fetch = ((was) => (path, o) => (path === '/api/busy' ? Promise.resolve(new Response('queue full', { status: 503 })) : was(path, o)))(globalThis.fetch);
  const refused = await api('GET', '/api/busy').then(() => null, (e) => e);
  expect(refused.unanswered).toBeUndefined();
});

test('a short restart goes unnoticed: the socket is back within the grace', async () => {
  syncConnections(['s']);
  await wait(40);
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
  await wait(40);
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

// After a restart an idle conversation is saved: the server is there, answers
// its list, and refuses the socket.
test('a conversation the server has saved is not a lost connection', async () => {
  const { loadSessions } = await import('./session-actions.js');
  const was = globalThis.fetch;
  globalThis.fetch = (path, o) => (path.startsWith('/api/sessions') ? Promise.resolve(Response.json([{ id: 's', title: 'S', state: 'saved' }])) : was(path, o));
  setState({ isMobile: true, activeSession: 's' }); // on screen for the list too
  await live(); cut('http-only');
  await wait(LINK_GRACE_MS + 100);
  expect(said()).toBe('reconnecting');
  await loadSessions();
  expect(said()).toBeNull();
  const tried = sockets.length;
  await wait(LINK_LOST_MS * 2);
  expect(sockets.length).toBeGreaterThan(tried); // still its conversation, still refused
  expect(said()).toBeNull();
  globalThis.fetch = (path, o) => (path.startsWith('/api/sessions') ? Promise.resolve(Response.json([{ id: 's', title: 'S', state: 'idle' }])) : was(path, o));
  await loadSessions();
  await wait(16000 + LINK_GRACE_MS + 1000); // its next refused attempt counts again
  expect(said()).not.toBeNull();
  globalThis.fetch = was;
  setState({ activeSession: null });
});

test('a network that swallows everything is noticed by the socket that does not open', async () => {
  network = 'swallow';
  syncConnections(['s']);
  await wait(2000 + LINK_GRACE_MS + 100);
  expect(said()).toBe('reconnecting');
});

// What a VPN switched off does: the socket stays open and nothing arrives.
test('a half-open socket is found out by the request that gets no answer, and a busy live one is kept', async () => {
  await live();
  network = 'swallow';
  api('GET', '/api/x').catch(() => {});
  await wait(5000 + LINK_GRACE_MS + 100);
  expect(said()).toBe('reconnecting');
  network = 'up'; retryConnection(); await wait(60);
  const kept = sockets.length;
  globalThis.fetch = ((was) => (path, o) => (path === '/api/slow' ? new Promise(() => {}) : was(path, o)))(globalThis.fetch);
  api('GET', '/api/slow').catch(() => {});
  await wait(12000);
  expect([said(), sockets.length]).toEqual([null, kept]);
});

// Two panes. Only the one that does not answer is reopened, and one that is
// waiting for its retry does not keep the others from being asked.
test('a pane that answers keeps its socket when another one is half-open', async () => {
  const of = (id) => sockets.filter((s) => s.url.includes(`/sessions/${id}/`));
  setState((s) => ({ sessions: { ...s.sessions, b: { id: 'b', messages: [], attentionNamespace: '' }, c: { id: 'c', messages: [], attentionNamespace: '' } } }));
  syncConnections(['s', 'b', 'c']);
  await wait(40);
  network = 'http-only'; of('c')[0].close(); network = 'up';
  of('b')[0].half = true;
  doubtSockets();
  await wait(3100);
  expect([of('s').length, of('b').length]).toEqual([1, 2]);
  expect(of('s')[0].readyState).toBe(1);
  await wait(LINK_LOST_MS);
  expect(said()).toBeNull();
});

test('two questions to one socket at once are both answered', async () => {
  await live();
  let foreground = null;
  probeConnections().then((alive) => { foreground = alive; });
  doubtSockets();
  await wait(100);
  expect(foreground).toBe(true);
  await wait(4000);
  expect(sockets).toHaveLength(1);
});

test('an outage asks nothing of its own, and Reconnect tries at once', async () => {
  syncConnections(['s']);
  await wait(40);
  network = 'refuse'; sockets[0].close();
  await wait(LINK_LOST_MS + 10000);
  expect(asked.filter((p) => p === '/api/version')).toHaveLength(0);
  network = 'up';
  const before = sockets.length;
  retryConnection();
  expect(sockets).toHaveLength(before + 1);
  await wait(60);
  expect(said()).toBeNull();
});

test('a send with no deadline ends once the connection is gone; one with photos only without a network', async () => {
  await live(); cut();
  const text = cutWhenLost(false), photo = cutWhenLost(true);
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
  network = 'up'; autoInit = false;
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
