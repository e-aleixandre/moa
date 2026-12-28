import { afterEach, beforeEach, expect, test } from 'bun:test';
import { store, setState } from './store.js';

const realFetch = globalThis.fetch;
const realWS = globalThis.WebSocket;
const realLoc = globalThis.location;
const tick = (ms = 25) => new Promise((r) => setTimeout(r, ms));

let log = [];
let handlers = [];
let sockets = [];

beforeEach(() => {
  log = [];
  handlers = [];
  sockets = [];
  globalThis.location = { protocol: 'http:', host: '127.0.0.1:8080' };
  globalThis.WebSocket = class {
    constructor(url) {
      this.url = url;
      this.readyState = 1;
      sockets.push(this);
    }
    greet(revision) {
      this.onmessage?.({ data: JSON.stringify({ type: 'tasks_changed', revision }) });
    }
    close() {
      this.readyState = 3;
    }
  };
  globalThis.fetch = async (url, opts) => {
    const u = String(url);
    log.push(`${opts?.method || 'GET'} ${u}`);
    for (const h of handlers) {
      const r = await h(u, opts);
      if (r) return r;
    }
    return Response.json({});
  };
  setState({ tasks: undefined, sessions: {}, activeSession: null });
});

afterEach(() => {
  globalThis.fetch = realFetch;
  globalThis.WebSocket = realWS;
  globalThis.location = realLoc;
});

test('P1 tasks.js protection: WS reconnect with unchanged revision retries failed watched task detail (initial and post-load failure)', async () => {
  const TK = await import('./tasks.js?p1-detail-retry');
  let failDetail = true;
  let detailTitle = 'Detail v1';
  let detailRev = 7;

  handlers = [(u) => {
    if (u.startsWith('/api/tasks?')) {
      return new Response(JSON.stringify({ tasks: [{ id: 42, title: 'Row', revision: 7 }], revision: 7, counts: {} }), {
        headers: { 'X-Moa-Tasks-Rev': 'i:7' },
      });
    }
    if (u === '/api/tasks/42') {
      if (failDetail) return new Response('gateway timeout', { status: 504 });
      return Response.json({ id: 42, title: detailTitle, description: 'Full body', revision: detailRev });
    }
    return null;
  }];

  TK.startTasksSync(() => {});
  sockets[0].greet(7);
  await tick();

  // 1. Initial detail watch fails while offline:
  const unwatch = TK.watchTask(42);
  await tick();
  expect(TK.tasksSlice(store.get()).details[42]).toBeUndefined();

  // Reconnect with same global revision 7: must retry /api/tasks/42 without re-fetching /api/tasks list.
  failDetail = false;
  log = [];
  TK.resumeTasksSync({ skipGreetingRoster: true });
  sockets.at(-1).greet(7);
  await tick();
  expect(TK.tasksSlice(store.get()).details[42]?.title).toBe('Detail v1');
  expect(log.filter((l) => l.startsWith('GET /api/tasks?'))).toHaveLength(0);

  // 2. Detail is already in slice.details[42], then a refresh fails (failedTasks.has(42) = true):
  failDetail = true;
  await TK.loadTask(42);
  failDetail = false;
  detailTitle = 'Detail v2 recovered';
  detailRev = 8;
  log = [];
  TK.resumeTasksSync({ skipGreetingRoster: true });
  sockets.at(-1).greet(7);
  await tick();
  unwatch();

  expect(TK.tasksSlice(store.get()).details[42]?.title).toBe('Detail v2 recovered');
  expect(log).toContain('GET /api/tasks/42');
});

test('P2 tasks.js protection: WS reconnect with unchanged revision retries failed watched comments thread (initial and post-load failure)', async () => {
  const TK = await import('./tasks.js?p2-thread-retry');
  let failThread = true;
  let comments = [{ id: 1, body: 'First comment' }];

  handlers = [(u) => {
    if (u.startsWith('/api/tasks?')) {
      return new Response(JSON.stringify({ tasks: [{ id: 99, title: 'T', revision: 5 }], revision: 5, counts: {} }), {
        headers: { 'X-Moa-Tasks-Rev': 'i:5' },
      });
    }
    if (u === '/api/tasks/99/comments') {
      if (failThread) return new Response('offline', { status: 503 });
      return Response.json({ comments });
    }
    return null;
  }];

  TK.startTasksSync(() => {});
  sockets[0].greet(5);
  await tick();

  // 1. Initial thread load fails:
  const unwatch = TK.watchThread(99);
  await tick();
  expect(TK.tasksSlice(store.get()).threads?.[99]?.loaded).toBeFalsy();

  failThread = false;
  log = [];
  TK.resumeTasksSync({ skipGreetingRoster: true });
  sockets.at(-1).greet(5);
  await tick();
  expect(TK.tasksSlice(store.get()).threads?.[99]?.loaded).toBe(true);
  expect(TK.tasksSlice(store.get()).threads?.[99]?.comments.map((c) => c.body)).toEqual(['First comment']);
  expect(log.filter((l) => l.startsWith('GET /api/tasks?'))).toHaveLength(0);

  // 2. Thread already loaded=true, then a refresh fails (failedThreads.has(99) = true):
  failThread = true;
  await TK.loadThread(99);
  failThread = false;
  comments = [{ id: 1, body: 'First comment' }, { id: 2, body: 'Recovered comment' }];
  log = [];
  TK.resumeTasksSync({ skipGreetingRoster: true });
  sockets.at(-1).greet(5);
  await tick();
  unwatch();

  expect(TK.tasksSlice(store.get()).threads?.[99]?.comments.map((c) => c.body)).toEqual([
    'First comment',
    'Recovered comment',
  ]);
});

test('P3 tasks.js protection: WS greeting retries global task list when slice.error is set even if revision matches', async () => {
  const TK = await import('./tasks.js?p3-list-retry');
  let failList = false;
  let listTitle = 'Initial list';

  handlers = [(u) => {
    if (u.startsWith('/api/tasks?')) {
      if (failList) return new Response('db busy', { status: 503 });
      return new Response(JSON.stringify({ tasks: [{ id: 1, title: listTitle, revision: 11 }], revision: 11, counts: { attention: 1 } }), {
        headers: { 'X-Moa-Tasks-Rev': 'i:11' },
      });
    }
    return null;
  }];

  TK.startTasksSync(() => {});
  sockets[0].greet(11);
  await tick();
  expect(TK.tasksSlice(store.get()).loaded).toBe(true);
  expect(TK.tasksSlice(store.get()).revision).toBe(11);

  // A subsequent list load fails -> slice.loaded is still true and slice.revision is still 11, but slice.error is set:
  failList = true;
  await TK.loadTasks();
  expect(TK.tasksSlice(store.get()).error).toBeTruthy();

  // Reconnecting /api/tasks/ws greeting with the SAME revision 11 MUST retry loadTasks() and clear error!
  failList = false;
  listTitle = 'Recovered list';
  log = [];
  TK.resumeTasksSync({ skipGreetingRoster: true });
  sockets.at(-1).greet(11);
  await tick(160); // refreshTasks() uses 120ms debounce

  expect(TK.tasksSlice(store.get()).error).toBeNull();
  expect(TK.tasksSlice(store.get()).list[0]?.title).toBe('Recovered list');
  expect(log.filter((l) => l.startsWith('GET /api/tasks?')).length).toBeGreaterThanOrEqual(1);
});

test('P4 tasks.js protection: overlapping and older-revision task detail responses are discarded without regressing details or list', async () => {
  const TK = await import('./tasks.js?p4-stale-detail');
  let releaseFirst;
  const firstGate = new Promise((r) => { releaseFirst = r; });
  let detailCalls = 0;

  handlers = [async (u, opts) => {
    if (u.startsWith('/api/tasks?')) {
      return Response.json({ tasks: [{ id: 7, title: 'v1', revision: 1 }], revision: 1, counts: {} });
    }
    if (u === '/api/tasks/7' && (!opts?.method || opts.method === 'GET')) {
      detailCalls += 1;
      if (detailCalls === 1) {
        await firstGate;
        return Response.json({ id: 7, title: 'stale-v2', revision: 2 });
      }
      if (detailCalls === 2) {
        return Response.json({ id: 7, title: 'fresh-v3', revision: 3 });
      }
      // 3rd call simulates a stale replica / late cache returning revision 2 after detail is already at revision 4:
      return Response.json({ id: 7, title: 'regressed-v2', revision: 2 });
    }
    if (u === '/api/tasks/7' && opts?.method === 'PATCH') {
      return Response.json({ id: 7, title: 'patched-v4', revision: 4 });
    }
    return null;
  }];

  await TK.loadTasks();

  // 1. Overlapping loadTask(7): first (rev 2) resolves AFTER second (rev 3):
  const slow = TK.loadTask(7);
  const fast = TK.loadTask(7);
  await fast;
  expect(TK.tasksSlice(store.get()).details[7]?.title).toBe('fresh-v3');
  releaseFirst();
  await slow;
  expect(TK.tasksSlice(store.get()).details[7]?.title).toBe('fresh-v3');
  expect(TK.tasksSlice(store.get()).list[0]?.title).toBe('fresh-v3');

  // 2. Newer revision stored via patchTask (rev 4), followed by a non-overlapping stale detail response (rev 2):
  await TK.patchTask(7, { revision: 3, title: 'patched-v4' });
  expect(TK.tasksSlice(store.get()).details[7]?.revision).toBe(4);
  await TK.loadTask(7);
  expect(TK.tasksSlice(store.get()).details[7]?.revision).toBe(4);
  expect(TK.tasksSlice(store.get()).details[7]?.title).toBe('patched-v4');
  expect(TK.tasksSlice(store.get()).list[0]?.title).toBe('patched-v4');
});
