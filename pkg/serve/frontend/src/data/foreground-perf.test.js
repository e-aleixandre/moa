import { afterEach, beforeEach, describe, expect, test } from 'bun:test';
import { store, setState, updateSession } from './store.js';
import { rosterSessions } from './roster.js';
import { beginHistoryHydration, finishHistoryHydration } from './history-hydration.js';
import { seedOlderHistory } from './history-paging.js';
import { applyServerReadCursor } from './read-cursor.js';
import { selectMobileChrome, __resetMobileChromeForTests } from '../layout/mobile/MobileConversationScreen/chrome.js';
import { selectDesktopChrome, __resetDesktopChromeForTests } from '../layout/Sidebar/sessions.js';

describe('foreground return main-thread efficiency', () => {
  beforeEach(() => {
    __resetMobileChromeForTests();
    __resetDesktopChromeForTests();
  });

  afterEach(() => {
    setState({ sessions: {}, activeSession: null, isMobile: false });
  });

  test('conversation-only hydration, paging, cursor, reaction and cache updates keep rosterSessions stable', () => {
    const base = {
      s1: { id: 's1', title: 'Open', state: 'idle', updated: 1000, cwd: '/p', messages: [{ _msg_id: 'm1', role: 'user', content: 'hi' }] },
      s2: { id: 's2', title: 'Saved', state: 'saved', updated: 500, cwd: '/p', messages: [] },
    };
    setState({ sessions: base, activeSession: 's1', isMobile: true, sessionsLoaded: true });
    const firstRoster = rosterSessions(store.get().sessions);

    beginHistoryHydration('s1', { deltaResume: true, reconnecting: true });
    expect(rosterSessions(store.get().sessions)).toBe(firstRoster);

    seedOlderHistory('s1', 'm0');
    expect(rosterSessions(store.get().sessions)).toBe(firstRoster);

    updateSession('s1', {
      initReceived: true,
      historyTruncated: true,
      readCandidateSeq: 42,
      ackedThroughSeq: 42,
      lastSeq: 42,
      cacheUsage: { hits: 10 },
      reactions: [{ target_msg_id: 'm1', emoji: '👍' }],
    });
    expect(rosterSessions(store.get().sessions)).toBe(firstRoster);

    finishHistoryHydration('s1', { shown: true });
    expect(rosterSessions(store.get().sessions)).toBe(firstRoster);

    applyServerReadCursor('s1', 'm1');
    expect(rosterSessions(store.get().sessions)).toBe(firstRoster);
  });

  test('WS reconnectAll and init coalesce store notifications instead of firing 6+ times', async () => {
    const sockets = [];
    const savedKeys = ['WebSocket', 'location'];
    const prev = Object.fromEntries(savedKeys.map((k) => [k, globalThis[k]]));
    class FakeWS {
      constructor(url) { this.url = url; this.readyState = 1; sockets.push(this); }
      send() {}
      close() { this.readyState = 3; }
    }
    globalThis.WebSocket = FakeWS;
    globalThis.location = { protocol: 'http:', host: 'moa.test' };

    try {
      const api = await import('./api.js');
      setState({
        sessions: {
          s1: { id: 's1', title: 'A', state: 'idle', messages: [{ _msg_id: 'm1', role: 'user', content: 'hi' }], subagents: {} },
          s2: { id: 's2', title: 'B', state: 'idle', messages: [{ _msg_id: 'm2', role: 'user', content: 'yo' }], subagents: {} },
        },
        tileTree: {
          type: 'split',
          direction: 'row',
          ratio: 0.5,
          children: [
            { type: 'tile', id: 1, sessionId: 's1' },
            { type: 'tile', id: 2, sessionId: 's2' },
          ],
        },
        focusedTile: 1,
        isMobile: false,
        sessionsLoaded: true,
      });

      api.syncConnections(['s1', 's2']);
      for (const ws of sockets) {
        ws.onmessage({ data: JSON.stringify({ type: 'init', data: { messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1' } }) });
      }

      let notifications = 0;
      const unsub = store.subscribe(() => { notifications++; });
      try {
        api.reconnectAll();
        // Even with 2 visible panes (settleAndClose x2 + openWs x2), subscribers run once.
        expect(notifications).toBeLessThanOrEqual(1);

        notifications = 0;
        const latest = sockets.at(-1);
        latest.onmessage({
          data: JSON.stringify({
            type: 'init',
            data: {
              messages: [{ role: 'user', _msg_id: 'm3', content: [{ type: 'text', text: 'new' }] }],
              subagents: [],
              server_instance: 'i',
              attention_namespace: 'i:1',
              last_seq: 9,
              history_before: 'm0',
            },
          }),
        });
        // adoptAttentionNamespace + confirmHistoryHydrationInit + handleWsInit + seedOlderHistory + readCandidateSeq + finishHistoryHydration = 1 commit!
        expect(notifications).toBe(1);
      } finally {
        unsub();
        api.syncConnections([]);
      }
    } finally {
      for (const k of savedKeys) {
        if (prev[k] === undefined) delete globalThis[k]; else globalThis[k] = prev[k];
      }
    }
  });

  test('saved session cards keep their array and row references when only active sessions change, and update when a saved session changes', () => {
    const now = Date.now();
    const sessions = {
      open1: { id: 'open1', title: 'Working', state: 'idle', updated: now - 10_000, cwd: '/proj/a' },
    };
    for (let i = 0; i < 300; i++) {
      sessions[`saved_${i}`] = {
        id: `saved_${i}`,
        title: `Archived work ${i}`,
        state: 'saved',
        updated: now - (i + 2) * 86_400_000,
        cwd: `/proj/${i % 5}`,
      };
    }
    const mkState = (s, isMobile) => ({
      isMobile,
      view: null,
      activeSession: 'open1',
      tileTree: { type: 'tile', id: 1, sessionId: 'open1' },
      focusedTile: 1,
      owners: { list: [], loaded: true },
      events: [],
      sessionsLoaded: true,
      drawerCollapsed: {},
      collapsedSections: {},
      sessions: s,
    });

    const m1 = selectMobileChrome(mkState(sessions, true), true);
    const d1 = selectDesktopChrome(mkState(sessions, false));
    expect(m1.saved).toHaveLength(300);
    expect(d1.saved).toHaveLength(300);

    // Mutate only the open session: saved list reference and every saved card reference are reused.
    const nextSessions = {
      ...sessions,
      open1: { ...sessions.open1, state: 'running', updated: now },
    };
    const m2 = selectMobileChrome(mkState(nextSessions, true), true);
    const d2 = selectDesktopChrome(mkState(nextSessions, false));
    expect(m2.saved).toBe(m1.saved);
    expect(d2.saved).toBe(d1.saved);

    // Mutate one saved session (e.g. an open question arrives on saved_5 -> state becomes permission):
    // must NOT stay stale!
    const withSavedQuestion = {
      ...nextSessions,
      saved_5: { ...nextSessions.saved_5, questionIds: ['q1'] },
    };
    const m3 = selectMobileChrome(mkState(withSavedQuestion, true), true);
    const d3 = selectDesktopChrome(mkState(withSavedQuestion, false));
    expect(m3.saved).not.toBe(m2.saved);
    expect(d3.saved).not.toBe(d2.saved);
    expect(m3.saved.find((r) => r.id === 'saved_5').state).toBe('permission');
    expect(d3.saved.find((r) => r.id === 'saved_5').state).toBe('permission');
  });

  test('resumeTasksSync skips duplicate list fetch when revision is unchanged, and skips duplicate roster invalidation when caller already refreshes roster', async () => {
    const sockets = [];
    const requests = [];
    const savedKeys = ['WebSocket', 'location', 'fetch', 'localStorage'];
    const prev = Object.fromEntries(savedKeys.map((k) => [k, globalThis[k]]));
    class FakeWS {
      constructor(url) { this.url = url; this.readyState = 1; sockets.push(this); }
      greet(rev) { this.onmessage?.({ data: JSON.stringify({ type: 'tasks_changed', revision: rev }) }); }
      close() { this.readyState = 3; }
    }
    globalThis.WebSocket = FakeWS;
    globalThis.location = { protocol: 'http:', host: 'moa.test' };
    globalThis.localStorage = globalThis.localStorage || { getItem: () => null, setItem() {} };
    let serverRev = 12;
    globalThis.fetch = async (url) => {
      requests.push(String(url));
      return Response.json({ tasks: [{ id: 1 }], counts: { attention: 0 }, revision: serverRev });
    };

    try {
      const tasks = await import('./tasks.js?reconnect-dedup');
      let rosterInvalidations = 0;
      tasks.startTasksSync(() => { rosterInvalidations++; });
      sockets[0].greet(12);
      await new Promise((r) => setTimeout(r, 200));
      expect(requests.filter((u) => u.startsWith('/api/tasks?'))).toHaveLength(1);
      expect(rosterInvalidations).toBe(0);

      // Foreground return when nothing changed in tasks.sqlite (revision still 12):
      requests.length = 0;
      tasks.resumeTasksSync({ skipGreetingRoster: true });
      sockets.at(-1).greet(12);
      await new Promise((r) => setTimeout(r, 200));
      expect(requests.filter((u) => u.startsWith('/api/tasks?'))).toHaveLength(0);
      expect(rosterInvalidations).toBe(0);

      // Foreground return when tasks.sqlite revision moved to 13, and rebuild() already refreshed roster:
      serverRev = 13;
      tasks.resumeTasksSync({ skipGreetingRoster: true });
      sockets.at(-1).greet(13);
      await new Promise((r) => setTimeout(r, 200));
      expect(requests.filter((u) => u.startsWith('/api/tasks?'))).toHaveLength(1);
      expect(rosterInvalidations).toBe(0);

      // A subsequent live tasks_changed while connected STILL invalidates both tasks and roster:
      serverRev = 14;
      sockets.at(-1).greet(14);
      await new Promise((r) => setTimeout(r, 200));
      expect(requests.filter((u) => u.startsWith('/api/tasks?'))).toHaveLength(2);
      expect(rosterInvalidations).toBe(1);
    } finally {
      for (const k of savedKeys) {
        if (prev[k] === undefined) delete globalThis[k]; else globalThis[k] = prev[k];
      }
    }
  });

  test('loadSessions requests and applies incremental deltas via X-Moa-Sessions-Since, clearing answered questions and deleted sessions', async () => {
    const savedFetch = globalThis.fetch;
    const sentSince = [];
    let call = 0;
    globalThis.fetch = async (url, opts) => {
      sentSince.push(opts?.headers?.['X-Moa-Sessions-Since'] || '');
      call++;
      if (call === 1) {
        return {
          ok: true,
          status: 200,
          headers: new Headers({ 'X-Moa-Sessions-Rev': 'inst:owners:1' }),
          text: async () => JSON.stringify([
            { id: 's1', title: 'One', state: 'idle', cwd: '/p', open_question_ids: ['q1'], server_instance: 'inst' },
            { id: 's2', title: 'Two', state: 'saved', cwd: '/p', server_instance: 'inst' },
            { id: 's3', title: 'Three', state: 'saved', cwd: '/p', server_instance: 'inst' },
          ]),
        };
      }
      // Second call: delta clears q1 on s1, deletes s3, adds s4, leaves s2 untouched!
      return {
        ok: true,
        status: 200,
        headers: new Headers({ 'X-Moa-Sessions-Rev': 'inst:owners:2' }),
        text: async () => JSON.stringify({
          delta: true,
          revision: 'inst:owners:2',
          upserted: [
            { id: 's1', title: 'One-updated', state: 'idle', cwd: '/p', open_question_ids: [], server_instance: 'inst' },
            { id: 's4', title: 'Four', state: 'running', cwd: '/p', server_instance: 'inst' },
          ],
          deleted: ['s3'],
        }),
      };
    };

    try {
      const { loadSessions } = await import('./session-actions.js');
      setState({
        sessions: {},
        tileTree: { type: 'tile', id: 1, sessionId: 's3' },
        focusedTile: 1,
        isMobile: false,
      });

      await loadSessions();
      expect(sentSince[0]).toBe('');
      expect(Object.keys(store.get().sessions).sort()).toEqual(['s1', 's2', 's3']);
      expect(store.get().sessions.s1.questionIds).toEqual(['q1']);
      const prevS2 = store.get().sessions.s2;

      await loadSessions();
      expect(sentSince[1]).toBe('inst:owners:1');
      expect(Object.keys(store.get().sessions).sort()).toEqual(['s1', 's2', 's4']);
      // Untouched s2 keeps its exact object identity without ever crossing the wire again:
      expect(store.get().sessions.s2).toBe(prevS2);
      // Answered question on s1 is cleared immediately:
      expect(store.get().sessions.s1.questionIds).toEqual([]);
      expect(store.get().sessions.s1.title).toBe('One-updated');
      // Deleted s3 was pruned from tileTree:
      expect(store.get().tileTree.sessionId).toBeFalsy();
    } finally {
      globalThis.fetch = savedFetch;
    }
  });

  test('loadTasks requests and applies incremental deltas via X-Moa-Tasks-Since', async () => {
    const savedFetch = globalThis.fetch;
    const sentSince = [];
    let call = 0;
    globalThis.fetch = async (url, opts) => {
      sentSince.push(opts?.headers?.['X-Moa-Tasks-Since'] || '');
      call++;
      if (call === 1) {
        return {
          ok: true,
          status: 200,
          headers: new Headers({ 'X-Moa-Tasks-Rev': 'inst:o:1' }),
          text: async () => JSON.stringify({
            revision: 10,
            counts: { open_requests: 1, attention: 1, you: 1, backlog: 2, agents: 0 },
            tasks: [
              { id: 1, title: 'T1', revision: 1 },
              { id: 2, title: 'T2', revision: 1 },
              { id: 3, title: 'T3', revision: 1 },
            ],
          }),
        };
      }
      return {
        ok: true,
        status: 200,
        headers: new Headers({ 'X-Moa-Tasks-Rev': 'inst:o:2' }),
        text: async () => JSON.stringify({
          delta: true,
          sync_rev: 'inst:o:2',
          revision: 11,
          counts: { open_requests: 0, attention: 0, you: 0, backlog: 2, agents: 0 },
          upserted: [
            { id: 2, title: 'T2-edited', revision: 2 },
            { id: 4, title: 'T4-new', revision: 1 },
          ],
          deleted: [3],
        }),
      };
    };

    try {
      const { loadTasks, tasksSlice } = await import('./tasks.js');
      setState({ tasks: undefined });

      await loadTasks();
      expect(sentSince[0]).toBe('');
      expect(tasksSlice(store.get()).list.map((t) => t.id)).toEqual([1, 2, 3]);

      await loadTasks();
      expect(sentSince[1]).toBe('inst:o:1');
      const slice = tasksSlice(store.get());
      expect(slice.revision).toBe(11);
      expect(slice.counts.attention).toBe(0);
      expect(slice.list.map((t) => `${t.id}:${t.title}`)).toEqual(['1:T1', '2:T2-edited', '4:T4-new']);
    } finally {
      globalThis.fetch = savedFetch;
      setState({ tasks: undefined });
    }
  });

  test('out-of-order late responses are discarded in loadSessions, loadTasks, and loadSessionTasks without rewinding revisions', async () => {
    const savedFetch = globalThis.fetch;
    let resolveSessions1, resolveTasks1, resolveSessTasks1;
    const gateSessions1 = new Promise((r) => { resolveSessions1 = r; });
    const gateTasks1 = new Promise((r) => { resolveTasks1 = r; });
    const gateSessTasks1 = new Promise((r) => { resolveSessTasks1 = r; });
    let sessionsCall = 0, tasksCall = 0, sessTasksCall = 0;
    const sentSessionsSince = [], sentTasksSince = [];

    globalThis.fetch = async (url, opts) => {
      const u = String(url);
      if (u.startsWith('/api/sessions?')) {
        sentSessionsSince.push(opts?.headers?.['X-Moa-Sessions-Since'] || '');
        const n = ++sessionsCall;
        if (n === 1) {
          await gateSessions1;
          return new Response(JSON.stringify([{ id: 's1', title: 'stale-s1', state: 'idle', cwd: '/p', server_instance: 'i' }]), {
            headers: { 'X-Moa-Sessions-Rev': 'i:owners:1' },
          });
        }
        if (n === 2) {
          return new Response(JSON.stringify([{ id: 's1', title: 'fresh-s1', state: 'idle', cwd: '/p', server_instance: 'i' }]), {
            headers: { 'X-Moa-Sessions-Rev': 'i:owners:2' },
          });
        }
        return new Response(JSON.stringify({ delta: true, revision: 'i:owners:2', upserted: [], deleted: [] }), {
          headers: { 'X-Moa-Sessions-Rev': 'i:owners:2' },
        });
      }
      if (u.startsWith('/api/tasks?')) {
        sentTasksSince.push(opts?.headers?.['X-Moa-Tasks-Since'] || '');
        const n = ++tasksCall;
        if (n === 1) {
          await gateTasks1;
          return new Response(JSON.stringify({ tasks: [{ id: 1, title: 'stale-t1', revision: 1 }], revision: 1, counts: {} }), {
            headers: { 'X-Moa-Tasks-Rev': 'i:1' },
          });
        }
        if (n === 2) {
          return new Response(JSON.stringify({ tasks: [{ id: 1, title: 'fresh-t1', revision: 2 }], revision: 2, counts: {} }), {
            headers: { 'X-Moa-Tasks-Rev': 'i:2' },
          });
        }
        return new Response(JSON.stringify({ delta: true, sync_rev: 'i:2', revision: 2, counts: {}, upserted: [], deleted: [] }), {
          headers: { 'X-Moa-Tasks-Rev': 'i:2' },
        });
      }
      if (u === '/api/sessions/s1/tasks') {
        const n = ++sessTasksCall;
        if (n === 1) {
          await gateSessTasks1;
          return Response.json({ checklist: [{ id: 1, title: 'stale-check' }], requests: [], scheduled: [] });
        }
        return Response.json({ checklist: [{ id: 2, title: 'fresh-check' }], requests: [], scheduled: [] });
      }
      return Response.json({});
    };

    try {
      const { loadSessions } = await import('./session-actions.js');
      const { loadTasks, loadSessionTasks, tasksSlice, selectSessionTasks } = await import('./tasks.js');
      setState({ sessions: {}, tasks: undefined, activeSession: null, isMobile: true });

      const sSlow = loadSessions();
      const sFast = loadSessions();
      await sFast;
      resolveSessions1();
      await sSlow;
      expect(store.get().sessions.s1.title).toBe('fresh-s1');
      await loadSessions();
      expect(sentSessionsSince[2]).toBe('i:owners:2');
      expect(store.get().sessions.s1.title).toBe('fresh-s1');

      const tSlow = loadTasks();
      const tFast = loadTasks();
      await tFast;
      resolveTasks1();
      await tSlow;
      expect(tasksSlice(store.get()).list[0].title).toBe('fresh-t1');
      await loadTasks();
      expect(sentTasksSince[2]).toBe('i:2');

      const stSlow = loadSessionTasks('s1');
      const stFast = loadSessionTasks('s1');
      await stFast;
      resolveSessTasks1();
      await stSlow;
      expect(selectSessionTasks(store.get(), 's1')?.checklist.map((x) => x.title)).toEqual(['fresh-check']);
    } finally {
      globalThis.fetch = savedFetch;
      setState({ tasks: undefined });
    }
  });

  test('inboxCards and pruneDrawerCollapsed do not scan saved sessions O(events * saved) or when drawerCollapsed is empty', async () => {
    const { inboxCards } = await import('./events.js');
    const { pruneDrawerCollapsed } = await import('./util/project-sessions.js');

    let savedCwdReads = 0;
    const sessions = {
      open1: { id: 'open1', title: 'Live', state: 'idle', updated: 2000, cwd: '/work/moa' },
    };
    for (let i = 0; i < 200; i++) {
      const s = { id: `sv_${i}`, title: `Saved ${i}`, state: 'saved', updated: 1000 - i };
      Object.defineProperty(s, 'cwd', {
        enumerable: true,
        get() { savedCwdReads++; return '/work/moa'; },
      });
      sessions[s.id] = s;
    }

    // Empty drawerCollapsed must touch 0 sessions:
    expect(pruneDrawerCollapsed({}, Object.values(sessions))).toEqual({});
    expect(savedCwdReads).toBe(0);

    // 50 events against 200 saved sessions: saved sessions are never open event candidates,
    // so inboxCards must never read saved.cwd 50 * 200 = 10,000 times (in fact 0 times!).
    const events = Array.from({ length: 50 }, (_, i) => ({
      id: `ev_${i}`,
      state: 'new',
      project: '/work/moa',
      created: 1000 + i,
    }));
    const cards = inboxCards(sessions, events, []);
    expect(cards).toHaveLength(50);
    expect(cards[0].sessions.map((x) => x.id)).toEqual(['open1']);
    expect(savedCwdReads).toBe(0);
  });

  test('afterFastLinkOrInit runs parallel on a fast link (onopen <= 250ms) and waits for init on a slow link (onopen > 250ms)', async () => {
    const sockets = [];
    let now = 50_000;
    const savedKeys = ['WebSocket', 'location'];
    const prev = Object.fromEntries(savedKeys.map((k) => [k, globalThis[k]]));
    const prevDateNow = Date.now;
    Date.now = () => now;
    class FakeWS {
      constructor(url) { this.url = url; this.readyState = 0; sockets.push(this); }
      send() {}
      close() { this.readyState = 3; }
    }
    globalThis.WebSocket = FakeWS;
    globalThis.location = { protocol: 'http:', host: 'moa.test' };

    try {
      const api = await import('./api.js');
      setState({
        sessions: { s1: { id: 's1', title: 'S1', state: 'idle', messages: [], subagents: {} } },
        activeSession: 's1',
        isMobile: true,
        sessionsLoaded: true,
      });

      // 1. Fast link: socket opens in 40ms -> callback fires immediately on open (before init!)
      api.syncConnections(['s1']);
      let fastRan = 0;
      api.afterFastLinkOrInit('fg-fast', () => { fastRan++; });
      expect(fastRan).toBe(0);
      now += 40;
      sockets[0].readyState = 1;
      sockets[0].onopen?.();
      expect(fastRan).toBe(1);
      // Delivering init later must NOT run it a second time:
      sockets[0].onmessage?.({ data: JSON.stringify({ type: 'init', data: { messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1' } }) });
      expect(fastRan).toBe(1);

      // 2. Slow link (750ms RTT): socket opens in 800ms -> callback waits for init!
      now += 20_000;
      api.reconnectAll();
      const slowWs = sockets.at(-1);
      let slowRan = 0;
      api.afterFastLinkOrInit('fg-slow', () => { slowRan++; });
      expect(slowRan).toBe(0);
      now += 800;
      slowWs.readyState = 1;
      slowWs.onopen?.();
      // Must NOT fire during slow-link init download:
      expect(slowRan).toBe(0);
      // Fires once init finishes:
      slowWs.onmessage?.({ data: JSON.stringify({ type: 'init', data: { messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1' } }) });
      expect(slowRan).toBe(1);

      api.syncConnections([]);
    } finally {
      Date.now = prevDateNow;
      for (const k of savedKeys) {
        if (prev[k] === undefined) delete globalThis[k]; else globalThis[k] = prev[k];
      }
    }
  });

  test('app.jsx watchAppForeground starts delta sidebar refreshes on fast ws.onopen before init, but waits for init on slow links or without delta revision', async () => {
    const sockets = [];
    const requests = [];
    let now = 100_000;
    const savedKeys = ['WebSocket', 'location', 'fetch', 'document', 'window'];
    const prev = Object.fromEntries(savedKeys.map((k) => [k, globalThis[k]]));
    const prevDateNow = Date.now;
    Date.now = () => now;
    class FakeWS {
      constructor(url) { this.url = url; this.readyState = 0; sockets.push(this); }
      send() {}
      close() { this.readyState = 3; }
    }
    const docListeners = new Map();
    const winListeners = new Map();
    const addL = (map) => (t, fn) => { if (!map.has(t)) map.set(t, new Set()); map.get(t).add(fn); };
    const remL = (map) => (t, fn) => { map.get(t)?.delete(fn); };
    const emit = (map, t, ev) => { for (const fn of [...(map.get(t) || [])]) fn(ev); };
    const fakeDoc = {
      visibilityState: 'visible',
      hidden: false,
      addEventListener: addL(docListeners),
      removeEventListener: remL(docListeners),
      getElementById: () => null,
      documentElement: { classList: { toggle() {}, remove() {} }, dataset: {} },
    };
    const fakeWin = {
      document: fakeDoc,
      addEventListener: addL(winListeners),
      removeEventListener: remL(winListeners),
    };
    globalThis.WebSocket = FakeWS;
    globalThis.location = { protocol: 'http:', host: 'moa.test', search: '', pathname: '/' };
    globalThis.document = fakeDoc;
    globalThis.window = fakeWin;
    globalThis.fetch = async (url) => {
      const u = String(url);
      requests.push(u);
      if (u.startsWith('/api/sessions?')) {
        return new Response(JSON.stringify([{ id: 's1', title: 'S1', state: 'idle', cwd: '/p', server_instance: 'i' }]), {
          headers: { 'X-Moa-Sessions-Rev': 'i:owners:1' },
        });
      }
      if (u === '/api/for-you') return Response.json({ items: [], news: [] });
      return Response.json({});
    };

    let stopApp = null;
    try {
      const api = await import('./api.js');
      const sa = await import('./session-actions.js');
      const fy = await import('./for-you.js');
      fy.__resetForYouForTests();
      const { watchAppForeground } = await import('../app.jsx');

      // 1. Cold state (no delta revision yet): even on a fast 30ms ws.onopen,
      // full /api/sessions waits behind init!
      setState({
        sessions: { s1: { id: 's1', title: 'S1', state: 'idle', messages: [], subagents: {} } },
        activeSession: 's1',
        isMobile: true,
        sessionsLoaded: true,
      });
      expect(sa.hasRosterDeltaRevision()).toBe(false);
      api.syncConnections(['s1']);
      sockets.at(-1).readyState = 1;
      sockets.at(-1).onmessage?.({ data: JSON.stringify({ type: 'init', data: { messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1' } }) });

      stopApp = watchAppForeground({ onVersion: () => {}, doc: fakeDoc, win: fakeWin, now: () => now });
      fakeDoc.visibilityState = 'hidden';
      fakeDoc.hidden = true;
      emit(docListeners, 'visibilitychange');
      now += 20_000;
      requests.length = 0;
      fakeDoc.visibilityState = 'visible';
      fakeDoc.hidden = false;
      emit(docListeners, 'visibilitychange');

      const coldWs = sockets.findLast((w) => w.url.includes('/api/sessions/s1/ws'));
      now += 30;
      coldWs.readyState = 1;
      coldWs.onopen?.();
      expect(requests.filter((u) => u.startsWith('/api/sessions?'))).toHaveLength(0);
      coldWs.onmessage?.({ data: JSON.stringify({ type: 'init', data: { messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1' } }) });
      await new Promise((r) => setTimeout(r, 10));
      expect(requests.filter((u) => u.startsWith('/api/sessions?'))).toHaveLength(1);
      expect(sa.hasRosterDeltaRevision()).toBe(true);

      // 2. With delta revision on a FAST link (30ms <= 250ms): /api/sessions and /api/for-you
      // start right on ws.onopen BEFORE init arrives, and are not duplicated on init!
      fakeDoc.visibilityState = 'hidden';
      fakeDoc.hidden = true;
      emit(docListeners, 'visibilitychange');
      now += 20_000;
      requests.length = 0;
      fakeDoc.visibilityState = 'visible';
      fakeDoc.hidden = false;
      emit(docListeners, 'visibilitychange');

      const fastWs = sockets.findLast((w) => w.url.includes('/api/sessions/s1/ws'));
      now += 30;
      fastWs.readyState = 1;
      fastWs.onopen?.();
      await new Promise((r) => setTimeout(r, 10));
      expect(requests.filter((u) => u.startsWith('/api/sessions?'))).toHaveLength(1);
      expect(requests.filter((u) => u === '/api/for-you')).toHaveLength(1);
      expect(requests.filter((u) => u === '/api/events')).toHaveLength(0);

      fastWs.onmessage?.({ data: JSON.stringify({ type: 'init', data: { messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1' } }) });
      await new Promise((r) => setTimeout(r, 10));
      expect(requests.filter((u) => u.startsWith('/api/sessions?'))).toHaveLength(1);
      expect(requests.filter((u) => u === '/api/for-you')).toHaveLength(1);
      expect(requests.filter((u) => u === '/api/events')).toHaveLength(1);

      // 3. With delta revision on a SLOW link (800ms > 250ms, e.g. online event on weak coverage):
      // /api/sessions and /api/for-you wait behind init!
      requests.length = 0;
      emit(winListeners, 'online');
      const slowWs = sockets.findLast((w) => w.url.includes('/api/sessions/s1/ws'));
      now += 800;
      slowWs.readyState = 1;
      slowWs.onopen?.();
      await new Promise((r) => setTimeout(r, 10));
      expect(requests.filter((u) => u.startsWith('/api/sessions?'))).toHaveLength(0);
      expect(requests.filter((u) => u === '/api/for-you')).toHaveLength(0);

      slowWs.onmessage?.({ data: JSON.stringify({ type: 'init', data: { messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1' } }) });
      await new Promise((r) => setTimeout(r, 10));
      expect(requests.filter((u) => u.startsWith('/api/sessions?'))).toHaveLength(1);
      expect(requests.filter((u) => u === '/api/for-you')).toHaveLength(1);
    } finally {
      stopApp?.();
      const sa = await import('./session-actions.js');
      const api = await import('./api.js');
      sa.stopPolling();
      sa.stopUsagePolling();
      api.syncConnections([]);
      Date.now = prevDateNow;
      for (const k of savedKeys) {
        if (prev[k] === undefined) delete globalThis[k]; else globalThis[k] = prev[k];
      }
    }
  });

  test('remembered-secrets visibility refresh waits behind a replacement session socket init on return', async () => {
    const sockets = [];
    const requests = [];
    const savedKeys = ['WebSocket', 'location', 'fetch'];
    const prev = Object.fromEntries(savedKeys.map((k) => [k, globalThis[k]]));
    class FakeWS {
      constructor(url) { this.url = url; this.readyState = 1; sockets.push(this); }
      send() {}
      close() { this.readyState = 3; }
    }
    const visListeners = [];
    const fakeDoc = {
      visibilityState: 'visible',
      addEventListener(t, fn) { if (t === 'visibilitychange') visListeners.push(fn); },
    };
    globalThis.WebSocket = FakeWS;
    globalThis.location = { protocol: 'http:', host: 'moa.test' };
    globalThis.fetch = async (url) => {
      requests.push(String(url));
      return Response.json({ entries: [], uses: [] });
    };

    try {
      const api = await import('./api.js');
      const rs = await import('./remembered-secrets.js');
      rs._resetRememberedForTest();

      setState({
        sessions: { s1: { id: 's1', title: 'S1', state: 'idle', messages: [], subagents: {} } },
        activeSession: 's1',
        isMobile: true,
      });
      api.syncConnections(['s1']);
      sockets[0].onmessage?.({ data: JSON.stringify({ type: 'init', data: { messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1' } }) });

      // Register startRememberedSecrets BEFORE the foreground reconnect listener (exact app.jsx order):
      rs.startRememberedSecrets({ document: fakeDoc });
      await new Promise((r) => setTimeout(r, 10));
      expect(requests.filter((u) => u === '/api/remembered-secrets')).toHaveLength(1);
      fakeDoc.addEventListener('visibilitychange', () => {
        if (fakeDoc.visibilityState === 'visible') api.reconnectAll();
      });

      // Hide then return: remembered-secrets listener fires BEFORE reconnectAll() opens the pending socket.
      requests.length = 0;
      fakeDoc.visibilityState = 'hidden';
      for (const fn of visListeners) fn();
      fakeDoc.visibilityState = 'visible';
      for (const fn of visListeners) fn();

      await new Promise((r) => setTimeout(r, 20));
      // Must NOT fetch /api/remembered-secrets while replacement session socket's init is pending!
      expect(requests.filter((u) => u === '/api/remembered-secrets')).toHaveLength(0);

      // Once init arrives on the replacement socket, /api/remembered-secrets fires immediately:
      sockets.at(-1).onmessage?.({ data: JSON.stringify({ type: 'init', data: { messages: [], subagents: [], server_instance: 'i', attention_namespace: 'i:1' } }) });
      await new Promise((r) => setTimeout(r, 10));
      expect(requests.filter((u) => u === '/api/remembered-secrets')).toHaveLength(1);

      rs._resetRememberedForTest();
      api.syncConnections([]);
    } finally {
      for (const k of savedKeys) {
        if (prev[k] === undefined) delete globalThis[k]; else globalThis[k] = prev[k];
      }
    }
  });
});
