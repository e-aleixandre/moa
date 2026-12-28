import { afterEach, beforeEach, expect, test } from 'bun:test';
import { store, setState, updateSession } from './store.js';
import * as SA from './session-actions.js';
import * as FY from './for-you.js';
import * as EV from './events.js';
import * as OW from './owners.js';
import * as TK from './tasks.js';
import * as API from './api.js';
import { keepWords, wordsOf, __resetWordsForTests } from './question-words.js';
import { openAskedQuestion } from './case-actions.js';

const realFetch = globalThis.fetch, realWS = globalThis.WebSocket, realLoc = globalThis.location;
const tick = (n = 5) => new Promise((r) => setTimeout(r, n));
// A server with the real contract: full list + rev, or delta since rev.
let S;
function server() {
  const st = { rev: 1, items: new Map(), del: new Map(), handlers: [], fy: { items: [], news: [] }, fyV: 1, log: [] };
  st.put = (info) => { st.rev++; st.items.set(info.id, { info, at: st.rev }); };
  st.sessions = (o) => {
    const since = Number((o?.headers?.['X-Moa-Sessions-Since'] || '').split(':').pop() || 0);
    const h = new Headers({ 'X-Moa-Sessions-Rev': `i:owners:${st.rev}` });
    const all = [...st.items.values()];
    const body = since ? { delta: true, revision: `i:owners:${st.rev}`, upserted: all.filter((e) => e.at > since).map((e) => e.info), deleted: [] } : all.map((e) => e.info);
    return new Response(JSON.stringify(body), { headers: h });
  };
  st.foryou = (o) => {
    const etag = `W/"fy${st.fyV}"`;
    if (o?.headers?.['If-None-Match'] === etag) return new Response(null, { status: 304, headers: { ETag: etag } });
    return new Response(JSON.stringify(st.fy), { headers: { ETag: etag } });
  };
  return st;
}
beforeEach(() => {
  S = server();
  globalThis.fetch = async (url, o) => {
    url = String(url); S.log.push(`${o?.method || 'GET'} ${url}`);
    for (const h of S.handlers) { const r = await h(url, o); if (r) return r; }
    if (url.startsWith('/api/sessions?')) return S.sessions(o);
    if (url === '/api/for-you') return S.foryou(o);
    return Response.json({});
  };
  FY.__resetForYouForTests();
  EV.__resetEventAnnouncementsForTests();
  setState({ forYou: undefined, events: [], eventsLoaded: false, owners: undefined, tasks: undefined, sessions: {}, activeSession: null, isMobile: true });
});
afterEach(() => { globalThis.fetch = realFetch; globalThis.WebSocket = realWS; globalThis.location = realLoc; });
const info = (id, x = {}) => ({ id, title: id, state: 'idle', cwd: '/p', server_instance: 'i', ...x });

test('T1 run finished while the open session had a dead socket, then user switches', async () => {
  S.put(info('s1', { state: 'running' })); S.put(info('s2'));
  await SA.loadSessions();
  setState({ activeSession: 's1' });
  S.put(info('s1', { state: 'idle' }));
  await SA.loadSessions();                       // poll: visible, value dropped
  setState({ activeSession: 's2' });             // user opens another one
  await SA.loadSessions(); await SA.loadSessions();
  expect(store.get().sessions.s1.state).toBe('idle');
});
test('T1b question answered elsewhere while socket dead: pendingAsk of hidden session', async () => {
  S.put(info('s1', { state: 'permission', open_question_ids: ['q'] })); S.put(info('s2'));
  await SA.loadSessions();
  setState({ activeSession: 's1' }); updateSession('s1', { pendingAsk: { id: 'q', questions: [] } });
  S.put(info('s1', { state: 'idle' }));
  await SA.loadSessions(); setState({ activeSession: 's2' });
  await SA.loadSessions(); await SA.loadSessions();
  const s = store.get().sessions.s1;
  expect([s.state, s.pendingAsk]).toEqual(['idle', null]);
});
test('T1c closed here, reopened elsewhere before any poll saw it closed', async () => {
  S.put(info('s1')); S.put(info('s2')); await SA.loadSessions();
  SA.markSessionClosedLocally('s1');
  setState({ activeSession: 's2' });
  await SA.loadSessions(); await SA.loadSessions();
  expect(store.get().sessions.s1.state).toBe('idle');
});
test('T1d socket jobs die while link is dead', async () => {
  S.put(info('s1', { background_jobs: 1 })); S.put(info('s2')); await SA.loadSessions();
  setState({ activeSession: 's1' }); updateSession('s1', { jobsFrom: 'socket', subagentCount: 1, subagents: { j: { status: 'running' } } });
  S.put(info('s1')); await SA.loadSessions();
  setState({ activeSession: 's2' }); await SA.loadSessions(); await SA.loadSessions();
  expect(store.get().sessions.s1.jobsFrom).toBe('roster');
});
test('T2 for-you: an invalidation while a GET is in flight', async () => {
  await FY.loadForYou();
  S.fy = { items: [], news: [] }; S.fyV = 1;
  let go; const gate = new Promise((r) => { go = r; });
  S.fy = { items: [{ id: 'q1', kind: 'question', session_id: 's1' }], news: [] }; S.fyV = 2;
  S.handlers = [async (u) => { if (u === '/api/for-you') await gate; }];
  const a = FY.loadForYou(); const b = FY.reloadAfterChange(); go(); await a; await b; await tick();
  S.handlers = [];
  await FY.loadForYou(); await FY.loadForYou();
  expect(FY.forYouSlice(store.get()).items.map((i) => i.id)).toEqual(['q1']);
});
test('T3 for-you: headers arrive, body is cut (bad network)', async () => {
  S.fy = { items: [{ id: 'q1', kind: 'question' }], news: [] };
  await FY.loadForYou();
  S.fy = { items: [], news: [] }; S.fyV = 2;     // answered on another device
  let cut = true;
  S.handlers = [(u) => { if (u === '/api/for-you' && cut) { cut = false; const r = S.foryou({}); r.text = async () => { throw new Error('aborted'); }; return r; } }];
  await FY.loadForYou(); await FY.loadForYou(); await FY.loadForYou();
  expect(FY.forYouSlice(store.get()).items).toEqual([]);
});
test('T3b events and owners: cut body after headers does not freeze manual ETag at 304', async () => {
  let evList = [{ id: 'e1', state: 'new', created: 1 }], evV = 1, cutEv = false;
  let owList = [{ id: 'o1', name: 'Old' }], owV = 1, cutOw = false;
  S.handlers = [(u, o) => {
    if (u === '/api/events') {
      const etag = `W/"ev${evV}"`;
      if (o?.headers?.['If-None-Match'] === etag) return new Response(null, { status: 304, headers: { ETag: etag } });
      const r = new Response(JSON.stringify(evList), { headers: { ETag: etag } });
      if (cutEv) { cutEv = false; r.text = async () => { throw new Error('aborted'); }; }
      return r;
    }
    if (u === '/api/owners') {
      const etag = `W/"ow${owV}"`;
      if (o?.headers?.['If-None-Match'] === etag) return new Response(null, { status: 304, headers: { ETag: etag } });
      const r = new Response(JSON.stringify(owList), { headers: { ETag: etag } });
      if (cutOw) { cutOw = false; r.text = async () => { throw new Error('aborted'); }; }
      return r;
    }
    return null;
  }];
  await EV.loadEvents();
  await OW.loadOwners();
  evList = []; evV = 2; cutEv = true;
  owList = [{ id: 'o1', name: 'New' }]; owV = 2; cutOw = true;
  await EV.loadEvents(); await EV.loadEvents();
  await OW.loadOwners(); await OW.loadOwners();
  expect(store.get().events).toEqual([]);
  expect(OW.ownersSlice(store.get()).list[0].name).toBe('New');
});
test('T4 closing a request fails: the row must come back', async () => {
  S.fy = { items: [{ id: 'task:1', kind: 'task_request', task_id: 1, task_revision: 1 }], news: [] };
  await FY.loadForYou();
  S.handlers = [(u, o) => (o?.method === 'PATCH' ? new Response('no', { status: 500 }) : null)];
  expect(await FY.closeTaskRequest(FY.forYouSlice(store.get()).items[0], 'done')).toBe('error');
  await tick(); await FY.loadForYou(); await FY.loadForYou();
  expect(FY.forYouSlice(store.get()).items.map((i) => i.id)).toEqual(['task:1']);
});
test('T5 marking news read fails: it must be unread again', async () => {
  S.fy = { items: [], news: [{ id: 'n1', revision: 1 }] };
  await FY.loadForYou();
  S.handlers = [(u, o) => (o?.method === 'POST' ? new Response('no', { status: 500 }) : null)];
  await FY.markNewsRead([{ id: 'n1', revision: 1 }]); await tick(); await FY.loadForYou();
  expect(FY.unreadNewsCount(store.get())).toBe(1);
});
test('T6 tasks: late detail GET overwrites a newer list row', async () => {
  let rev = 1, title = 'old', since;
  let release; const slow = new Promise((r) => { release = r; });
  S.handlers = [async (u, o) => {
    if (u.startsWith('/api/tasks?')) {
      since = o?.headers?.['X-Moa-Tasks-Since'];
      const n = Number(since?.split(':')[1] || 0); const t = [{ id: 1, title, revision: rev }];
      return new Response(JSON.stringify(since ? { delta: true, revision: rev, counts: {}, upserted: n < rev ? t : [], deleted: [] } : { tasks: t, revision: rev, counts: {} }), { headers: { 'X-Moa-Tasks-Rev': `i:${rev}` } });
    }
    if (u === '/api/tasks/1') { const b = JSON.stringify({ id: 1, title, revision: rev }); await slow; return new Response(b); }
  }];
  await TK.loadTasks(); const d = TK.loadTask(1);
  rev = 2; title = 'new'; await TK.loadTasks(); release(); await d;
  await TK.loadTasks(); await TK.loadTasks();
  expect(TK.tasksSlice(store.get()).list[0].title).toBe('new');
  expect(TK.tasksSlice(store.get()).details[1]).toBeUndefined();
});
test('T7 tasks: reconnect retries a failed session tasks load even when global revision is unchanged', async () => {
  const socks = [];
  globalThis.WebSocket = class {
    constructor(u) { this.u = u; this.readyState = 1; socks.push(this); }
    greet(r) { this.onmessage?.({ data: JSON.stringify({ type: 'tasks_changed', revision: r }) }); }
    close() { this.readyState = 3; }
  };
  globalThis.location = { protocol: 'http:', host: 'x' };
  let failSessionTasks = true;
  S.handlers = [(u) => {
    if (u.startsWith('/api/tasks?')) {
      return new Response(JSON.stringify({ tasks: [{ id: 1, title: 't', revision: 7 }], revision: 7, counts: {} }), {
        headers: { 'X-Moa-Tasks-Rev': 'i:7' },
      });
    }
    if (u === '/api/sessions/s1/tasks') {
      if (failSessionTasks) return new Response('offline', { status: 503 });
      return Response.json({ checklist: [{ id: 10, title: 'check' }], requests: [], scheduled: [] });
    }
    return null;
  }];
  const tasksMod = await import('./tasks.js?t7-session-retry');
  tasksMod.startTasksSync(() => {});
  socks[0].greet(7);
  await tick(20);
  const stopWatch = tasksMod.watchSessionTasks('s1');
  await tick(20);
  expect(tasksMod.selectSessionTasks(store.get(), 's1')).toBeNull();

  // Network recovers, global revision is still 7: reconnecting /api/tasks/ws must retry s1's tasks
  // without re-downloading the global /api/tasks list!
  failSessionTasks = false;
  S.log.length = 0;
  tasksMod.resumeTasksSync({ skipGreetingRoster: true });
  socks.at(-1).greet(7);
  await tick(30);
  stopWatch();
  expect(tasksMod.selectSessionTasks(store.get(), 's1')?.loaded).toBe(true);
  expect(tasksMod.selectSessionTasks(store.get(), 's1')?.checklist.map((x) => x.id)).toEqual([10]);
  expect(S.log.filter((l) => l.startsWith('GET /api/tasks?'))).toHaveLength(0);
});
test('T8 network switches in the middle of an init: online must redial', async () => {
  const socks = [];
  globalThis.WebSocket = class { constructor(u) { this.u = u; this.readyState = 0; socks.push(this); } send() {} close() { this.readyState = 3; } };
  globalThis.location = { protocol: 'http:', host: 'x' };
  setState({ sessions: { s1: { id: 's1', state: 'idle', messages: [], subagents: {} } }, activeSession: 's1' });
  API.syncConnections(['s1']); socks[0].readyState = 1; socks[0].onopen();
  API.reconnectAll();                            // wifi -> cell: 'online' event
  const n = socks.length; API.syncConnections([]);
  expect(n).toBe(2);
});
test('T9 PROBE_TIMEOUT_MS stays at 3000ms so slow live connections are not cut at 1800ms', () => {
  expect(API.PROBE_TIMEOUT_MS).toBe(3000);
});
test('T10 Ask integration: sweepWords only runs on an applied ForYou response, and full question detail thread never enters ForYou list', async () => {
  const mem = new Map();
  const prevLS = globalThis.localStorage;
  globalThis.localStorage = {
    get length() { return mem.size; },
    key: (i) => [...mem.keys()][i] ?? null,
    getItem: (k) => (mem.has(k) ? mem.get(k) : null),
    setItem: (k, v) => { mem.set(k, String(v)); },
    removeItem: (k) => { mem.delete(k); },
  };
  try {
    __resetWordsForTests();
    keepWords('q-draft', { session: 's1', ask: 'keep my draft' });
    let outcomeReads = 0;
    let cut = true;
    S.fy = { items: [], news: [] };
    S.handlers = [(u) => {
      if (u === '/api/for-you' && cut) {
        cut = false;
        const r = new Response(JSON.stringify(S.fy));
        r.text = async () => { throw new Error('aborted'); };
        return r;
      }
      if (u === '/api/sessions/s1/questions/q-draft') {
        outcomeReads++;
        return Response.json({ state: 'answered' });
      }
      if (u === '/api/sessions/s1/questions/q-closed') {
        return Response.json({
          state: 'answered',
          item: {
            id: 'q-closed',
            kind: 'question',
            session_id: 's1',
            questions: [{ question: 'Deploy?' }],
            thread: Array.from({ length: 20 }, (_, i) => ({ id: i + 1, role: 'user', text: `full-msg-${i}` })),
          },
        });
      }
      return null;
    }];
    // 1. Aborted / cut /api/for-you must NOT run sweepWords or touch drafts:
    await FY.loadForYou();
    expect(outcomeReads).toBe(0);
    expect(wordsOf('q-draft').ask).toBe('keep my draft');

    // 2. Superseded /api/for-you (seen !== changes) must NOT run sweepWords on the dropped response:
    let releaseFirst;
    const gateFirst = new Promise((r) => { releaseFirst = r; });
    let fyCalls = 0;
    S.handlers.unshift(async (u) => {
      if (u === '/api/for-you') {
        fyCalls++;
        if (fyCalls === 1) {
          await gateFirst;
          return Response.json({ items: [], news: [] });
        }
        return Response.json({ items: [{ id: 'q-draft', kind: 'question', session_id: 's1', async: true }], news: [] });
      }
      return null;
    });
    const first = FY.loadForYou();
    const second = FY.reloadAfterChange();
    releaseFirst();
    await first;
    await second;
    await tick(15);
    // Dropped first response had items:[], applied second response listed q-draft -> draft survives untouched!
    expect(outcomeReads).toBe(0);
    expect(wordsOf('q-draft').ask).toBe('keep my draft');

    // 3. Opening a question's detail (full thread) keeps it on openQuestion.item and out of forYou.items:
    await openAskedQuestion('s1', 'q-closed', { talk: true });
    expect(FY.openQuestionOf(store.get())?.item?.thread).toHaveLength(20);
    expect(FY.forYouSlice(store.get()).items.find((it) => it.id === 'q-closed')).toBeUndefined();
  } finally {
    globalThis.localStorage = prevLS;
    __resetWordsForTests();
  }
});
