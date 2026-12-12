import { test, expect, beforeEach, afterEach } from 'bun:test';
import { setState } from './store.js';

// The bootstrap read of the task list and the first greeting of the
// invalidation socket used to fetch the list twice (741 KB each), and the
// three views of a session each read its tasks again.

let requests;
let sockets;
let revision;

class FakeSocket {
  constructor(url) { this.url = url; this.readyState = 1; sockets.push(this); }
  greet(rev) { this.onmessage({ data: JSON.stringify({ type: 'tasks_changed', revision: rev }) }); }
  close() {}
}

const saved = {};
const KEYS = ['location', 'WebSocket', 'localStorage', 'fetch'];

afterEach(() => {
  for (const key of KEYS) {
    if (saved[key] === undefined) delete globalThis[key]; else globalThis[key] = saved[key];
  }
});

beforeEach(() => {
  for (const key of KEYS) saved[key] = globalThis[key];
  requests = [];
  sockets = [];
  revision = 7;
  globalThis.location = { protocol: 'http:', host: 'moa.test' };
  globalThis.WebSocket = FakeSocket;
  globalThis.localStorage = globalThis.localStorage || { getItem: () => null, setItem() {} };
  globalThis.fetch = async (url) => {
    requests.push(String(url));
    const body = String(url).includes('/api/tasks?')
      ? { tasks: [], counts: {}, revision }
      : { requests: [], checklist: [], scheduled: [] };
    return { ok: true, status: 200, headers: new Headers(), json: async () => body, text: async () => JSON.stringify(body) };
  };
  setState({ sessions: {}, activeSession: null });
});

const lists = () => requests.filter((u) => u.startsWith('/api/tasks?'));
const settle = () => new Promise((resolve) => setTimeout(resolve, 400));

test('a greeting that carries the revision already read costs no second list request', async () => {
  const tasks = await import('./tasks.js?greeting-same');
  tasks.startTasksSync();
  expect(sockets).toHaveLength(1);
  sockets[0].greet(7);
  await settle();
  expect(lists()).toHaveLength(1);

  sockets[0].greet(8);
  await settle();
  expect(lists()).toHaveLength(2);
});

test('a greeting that reveals a change made after the first read still refreshes', async () => {
  const tasks = await import('./tasks.js?greeting-newer');
  tasks.startTasksSync();
  sockets[0].greet(9);
  await settle();
  expect(lists()).toHaveLength(2);
});

test('three views of one session read its tasks once', async () => {
  const tasks = await import('./tasks.js?session-views');
  const stops = [tasks.watchSessionTasks('s1'), tasks.watchSessionTasks('s1'), tasks.watchSessionTasks('s1')];
  await settle();
  expect(requests.filter((u) => u.includes('/api/sessions/s1/tasks'))).toHaveLength(1);

  stops.forEach((stop) => stop());
  tasks.watchSessionTasks('s1');
  await settle();
  expect(requests.filter((u) => u.includes('/api/sessions/s1/tasks'))).toHaveLength(2);
});

test('global socket refreshes hidden sessions and For you mid-turn, once per burst', async () => {
  const { store } = await import('./store.js');
  const { syncConnections } = await import('./api.js');
  const { startTasksSync } = await import('./tasks.js?live-roster');
  const { startPolling, stopPolling, invalidateRoster } = await import('./session-actions.js');
  const { forYouCount, unreadNewsCount, __resetForYouForTests } = await import('./for-you.js');
  __resetForYouForTests();
  const { childrenSummary, ownerRows } = await import('./owners-model.js');
  const owner = { id: 'o', name: 'Owner', session_id: 'a' };
  const roster = [{ id: 'a', title: 'Owner', kind: 'owner', state: 'running' }];
  const inbox = { items: [], news: [] };
  setState({ sessions: { a: { ...roster[0], messages: [], readThroughMsgId: 'm7' } }, activeSession: 'a', isMobile: true });
  globalThis.fetch = async (url) => {
    requests.push(url);
    const body = url.startsWith('/api/tasks?') ? { revision, tasks: [{ id: revision }] }
      : url === '/api/owners' ? [owner] : url === '/api/for-you' ? inbox : roster;
    return Response.json(body);
  };
  startPolling();
  try {
    startTasksSync(invalidateRoster);
    const ws = sockets[0];
    syncConnections(['a']);
    sockets[1].onmessage({ data: JSON.stringify({ type: 'init', data: {
      messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1', read_through_msg_id: 'm7',
    } }) });
    ws.greet(revision);
    await settle();
    expect(requests).toHaveLength(1);
    requests.length = 0;
    const change = () => ws.onmessage({ data: '{"type":"roster_changed"}' });
    for (let i = 0; i < 4; i++) {
      roster.push({ id: `c${i}`, owner_id: owner.id, state: 'running', title: `Child ${i}` });
      change();
    }
    await settle();
    const summary = () => childrenSummary(ownerRows([owner], store.get().sessions)[0].children);
    expect(summary().working).toBe(4);
    expect(requests.sort()).toEqual(['/api/for-you', '/api/owners', '/api/sessions?include=owners']);
    requests.length = 0;
    roster[1].open_question_ids = ['q'];
    inbox.items.push({ id: 'q', kind: 'question', session_id: 'c0' });
    inbox.news.push({ id: 'n' });
    for (let i = 0; i < 4; i++) { ws.greet(++revision); change(); }
    await settle();
    await settle(); // even a second window must not trigger a feedback loop
    expect(lists()).toHaveLength(1);
    expect(requests).toHaveLength(4);
    expect(store.get().tasks.list).toEqual([{ id: revision }]);
    expect(store.get().sessions.a.readThroughMsgId).toBe('m7');
    expect(store.get().sessions.c0.state).toBe('running');
    expect(summary().waiting).toBe(1);
    expect(forYouCount(store.get())).toBe(1);
    expect(unreadNewsCount(store.get())).toBe(1);
    inbox.items.length = 0;
    roster[1].open_question_ids = [];
    ws.greet(++revision);
    await settle();
    expect(forYouCount(store.get())).toBe(0);
    expect(summary().waiting).toBe(0);
  } finally {
    stopPolling();
    syncConnections([]);
    setState({ sessions: {}, activeSession: null, isMobile: false });
  }
});

test('changes during a slow live read schedule just one follow-up with fresh data', async () => {
  const { store } = await import('./store.js');
  const { startPolling, stopPolling, invalidateRoster } = await import('./session-actions.js');
  const { forYouCount, __resetForYouForTests } = await import('./for-you.js');
  __resetForYouForTests();
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  let reads = 0;
  globalThis.fetch = async (url) => {
    if (url !== '/api/for-you') return Response.json([]);
    if (++reads === 1) return held;
    return Response.json({ items: [{ id: 'later', kind: 'question' }] });
  };
  startPolling();
  try {
    invalidateRoster();
    await settle();
    for (let i = 0; i < 10; i++) invalidateRoster();
    await settle();
    expect(reads).toBe(1);
    release(Response.json({ items: [] }));
    await settle();
    expect(reads).toBe(2);
    expect(forYouCount(store.get())).toBe(1);
  } finally {
    release(Response.json({ items: [] }));
    stopPolling();
    setState({ forYou: undefined });
  }
});
