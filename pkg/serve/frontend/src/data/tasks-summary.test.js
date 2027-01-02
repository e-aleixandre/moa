import { afterEach, describe, expect, test } from 'bun:test';
import { store, setState, TASKS_INITIAL } from './store.js';

const origFetch = globalThis.fetch;
const origLocation = globalThis.location;
const origWebSocket = globalThis.WebSocket;

function resetTasks() {
  setState({ tasks: { ...TASKS_INITIAL } });
}

function jsonResponse(body, headers = {}) {
  const text = JSON.stringify(body);
  const h = new Map(Object.entries({ 'content-type': 'application/json', ...headers }).map(([k, v]) => [k.toLowerCase(), v]));
  return {
    ok: true,
    status: 200,
    headers: { get: (k) => h.get(String(k).toLowerCase()) ?? null },
    text: async () => text,
    json: async () => body,
  };
}

describe('tasks summary cold start and on-demand titles', () => {
  afterEach(() => {
    globalThis.fetch = origFetch;
    globalThis.location = origLocation;
    globalThis.WebSocket = origWebSocket;
    resetTasks();
  });

  test('loadTasksSummary populates counts and revision without loading full list, then ensureTasksLoaded upgrades', async () => {
    resetTasks();
    const calls = [];
    globalThis.fetch = async (url) => {
      calls.push(String(url));
      if (String(url).includes('summary=1')) {
        return jsonResponse({
          counts: { open_requests: 3, late_occurrences: 1, attention: 4, you: 5, backlog: 10, agents: 2 },
          revision: 42,
        });
      }
      return jsonResponse({
        tasks: [{ id: 1, title: 'Task one', place: 'you', status: 'pending', revision: 1 }],
        counts: { open_requests: 3, late_occurrences: 1, attention: 4, you: 5, backlog: 10, agents: 2 },
        revision: 42,
      }, { 'X-Moa-Tasks-Rev': 'inst:1' });
    };

    const { loadTasksSummary, ensureTasksLoaded, tasksSlice } = await import(`./tasks.js?summary-upgrade=${Date.now()}`);
    await loadTasksSummary();

    let slice = tasksSlice(store.get());
    expect(slice.summaryLoaded).toBe(true);
    expect(slice.loaded).toBe(false);
    expect(slice.counts.attention).toBe(4);
    expect(slice.revision).toBe(42);
    expect(slice.list).toEqual([]);
    expect(calls).toEqual(['/api/tasks?include_owners=1&summary=1']);

    await ensureTasksLoaded();
    slice = tasksSlice(store.get());
    expect(slice.loaded).toBe(true);
    expect(slice.list.length).toBe(1);
    expect(slice.list[0].title).toBe('Task one');
    expect(calls).toEqual([
      '/api/tasks?include_owners=1&summary=1',
      '/api/tasks?include_owners=1',
    ]);
  });

  test('requestTaskTitle batches IDs in one microtask and populates tasks.titles', async () => {
    resetTasks();
    const calls = [];
    globalThis.fetch = async (url) => {
      calls.push(String(url));
      if (String(url).startsWith('/api/tasks/titles')) {
        return jsonResponse({ titles: { '7': 'Menu renamed', '8': 'Check the oven' } });
      }
      return jsonResponse({ counts: TASKS_INITIAL.counts, revision: 10 });
    };

    const { requestTaskTitle, tasksSlice } = await import(`./tasks.js?titles-batch=${Date.now()}`);
    requestTaskTitle(7);
    requestTaskTitle(8);
    requestTaskTitle(7); // duplicate in same tick

    await new Promise((r) => setTimeout(r, 20));
    expect(calls).toEqual(['/api/tasks/titles?ids=7,8']);
    expect(tasksSlice(store.get()).titles).toEqual({ '7': 'Menu renamed', '8': 'Check the oven' });
  });

  test('loadTasksSummary accepts full list response from an older server (rollback compatibility)', async () => {
    resetTasks();
    globalThis.fetch = async () => jsonResponse({
      tasks: [{ id: 9, title: 'From old server', place: 'you', status: 'pending', revision: 1 }],
      counts: { open_requests: 1, late_occurrences: 0, attention: 1, you: 1, backlog: 0, agents: 0 },
      revision: 99,
    });

    const { loadTasksSummary, tasksSlice } = await import(`./tasks.js?rollback=${Date.now()}`);
    await loadTasksSummary();
    const slice = tasksSlice(store.get());
    expect(slice.loaded).toBe(true);
    expect(slice.summaryLoaded).toBe(true);
    expect(slice.list[0].title).toBe('From old server');
  });

  test('startTasksSync without full fetches summary only and WS greeting with matching revision does not refetch', async () => {
    resetTasks();
    const calls = [];
    let wsInstance = null;
    globalThis.location = { protocol: 'http:', host: 'localhost:8090' };
    globalThis.WebSocket = class FakeWS {
      constructor() { wsInstance = this; this.readyState = 1; }
      close() {}
    };
    globalThis.fetch = async (url) => {
      calls.push(String(url));
      return jsonResponse({
        counts: { open_requests: 2, late_occurrences: 0, attention: 2, you: 2, backlog: 0, agents: 0 },
        revision: 77,
      });
    };

    const { startTasksSync, tasksSlice } = await import(`./tasks.js?ws-summary=${Date.now()}`);
    startTasksSync(() => {});
    await new Promise((r) => setTimeout(r, 20));
    wsInstance.onmessage({ data: JSON.stringify({ type: 'tasks_changed', revision: 77 }) });
    await new Promise((r) => setTimeout(r, 180));

    expect(calls).toEqual(['/api/tasks?include_owners=1&summary=1']);
    expect(tasksSlice(store.get()).counts.attention).toBe(2);
    expect(tasksSlice(store.get()).loaded).toBe(false);
  });

  // B1: summary populates recurringWatch and Keep/Pause/Delete update it.
  test('B1: loadTasksSummary populates recurringWatch and keep/pause/delete update it in summary mode', async () => {
    resetTasks();
    const watchRec = {
      id: 55, title: 'Daily check', place: 'you', status: 'pending', revision: 1,
      when: { kind: 'repeat', rule: { freq: 'daily', h: 9, mi: 0 } },
      tz: 'UTC', next: Date.now() + 3600000, schedule_state: 'scheduled',
      created_by_session_id: 'sess-agent',
      run_stats: { ran: 3, first_at: Date.now() - 86400000 },
    };
    let kept = false;
    globalThis.fetch = async (url, opts) => {
      const u = String(url);
      if (u.includes('summary=1')) {
        return jsonResponse({
          counts: TASKS_INITIAL.counts,
          revision: kept ? 2 : 1,
          recurring_watch: kept ? [] : [watchRec],
        });
      }
      if (u === '/api/tasks/55/keep' && opts?.method === 'POST') {
        kept = true;
        return jsonResponse({ ...watchRec, revision: 2, kept_at: Date.now() });
      }
      if (u === '/api/tasks/55') {
        return jsonResponse({ ...watchRec, revision: 2, kept_at: Date.now() });
      }
      return jsonResponse({});
    };

    const { loadTasksSummary, keepSchedule, tasksSlice } = await import(`./tasks.js?b1-watch=${Date.now()}`);
    await loadTasksSummary();
    expect(tasksSlice(store.get()).recurringWatch.length).toBe(1);
    expect(tasksSlice(store.get()).recurringWatch[0].id).toBe(55);

    await keepSchedule(watchRec);
    // Immediately reflected in recurringWatch via storeTask even before refresh.
    expect(tasksSlice(store.get()).recurringWatch[0].kept_at).toBeTruthy();
    await new Promise((r) => setTimeout(r, 160));
    expect(tasksSlice(store.get()).recurringWatch).toEqual([]);
  });

  // B2: an older full response arriving after a newer summary must be discarded
  // even when loaded is false, keeping summary + watch intact while refreshing.
  test('B2: stale cold-start full response is discarded (keeps summary, watch, loaded=false) and schedules refresh', async () => {
    resetTasks();
    let resolveFirstFull;
    let fullCount = 0;
    const watchRec = {
      id: 55, title: 'Daily check', place: 'you', status: 'pending', revision: 2,
      when: { kind: 'repeat', rule: { freq: 'daily', h: 9, mi: 0 } },
      tz: 'UTC', next: Date.now() + 3600000, schedule_state: 'scheduled',
      created_by_session_id: 'sess-agent',
      run_stats: { ran: 3, first_at: Date.now() - 86400000 },
    };
    globalThis.fetch = (url) => {
      const u = String(url);
      if (u.includes('summary=1')) {
        return Promise.resolve(jsonResponse({
          counts: { open_requests: 5, late_occurrences: 0, attention: 5, you: 5, backlog: 0, agents: 0 },
          revision: 2,
          recurring_watch: [watchRec],
        }));
      }
      fullCount++;
      if (fullCount === 1) {
        return new Promise((resolve) => {
          resolveFirstFull = () => resolve(jsonResponse({
            tasks: [{ id: 1, title: 'Old rev 1', place: 'you', status: 'pending', revision: 1 }],
            counts: { open_requests: 1, late_occurrences: 0, attention: 1, you: 1, backlog: 0, agents: 0 },
            revision: 1,
          }));
        });
      }
      return Promise.resolve(jsonResponse({
        tasks: [
          { id: 1, title: 'Old rev 1', place: 'you', status: 'pending', revision: 1 },
          { id: 2, title: 'New rev 2', place: 'you', status: 'pending', revision: 2 },
        ],
        counts: { open_requests: 5, late_occurrences: 0, attention: 5, you: 5, backlog: 0, agents: 0 },
        revision: 2,
      }));
    };

    const { loadTasks, loadTasksSummary, tasksSlice } = await import(`./tasks.js?b2-race=${Date.now()}`);
    const firstFullPromise = loadTasks();
    await loadTasksSummary();
    expect(tasksSlice(store.get()).revision).toBe(2);
    expect(tasksSlice(store.get()).counts.attention).toBe(5);
    expect(tasksSlice(store.get()).recurringWatch).toEqual([watchRec]);
    expect(tasksSlice(store.get()).loaded).toBe(false);

    // Late rev-1 full arrives after rev-2 summary: must be discarded completely.
    resolveFirstFull();
    await firstFullPromise;

    // Intermediate state while scheduled refresh is pending:
    // loaded stays false, list stays empty, summary counts/revision/watch intact.
    const mid = tasksSlice(store.get());
    expect(mid.loaded).toBe(false);
    expect(mid.list).toEqual([]);
    expect(mid.revision).toBe(2);
    expect(mid.counts.attention).toBe(5);
    expect(mid.recurringWatch).toEqual([watchRec]);

    // Scheduled refresh catches up to rev 2 full list.
    await new Promise((r) => setTimeout(r, 180));
    expect(fullCount).toBe(2);
    expect(tasksSlice(store.get()).loaded).toBe(true);
    expect(tasksSlice(store.get()).list.length).toBe(2);
    expect(tasksSlice(store.get()).revision).toBe(2);
  });

  test('B2: when scheduled refresh after discarded stale cold-start full fails with 500, error stays visible (loaded=false)', async () => {
    resetTasks();
    let resolveFirstFull;
    let fullCount = 0;
    globalThis.fetch = (url) => {
      const u = String(url);
      if (u.includes('summary=1')) {
        return Promise.resolve(jsonResponse({
          counts: { open_requests: 3, late_occurrences: 0, attention: 3, you: 3, backlog: 0, agents: 0 },
          revision: 2,
        }));
      }
      fullCount++;
      if (fullCount === 1) {
        return new Promise((resolve) => {
          resolveFirstFull = () => resolve(jsonResponse({
            tasks: [{ id: 1, title: 'Old rev 1', place: 'you', status: 'pending', revision: 1 }],
            counts: { open_requests: 1, late_occurrences: 0, attention: 1, you: 1, backlog: 0, agents: 0 },
            revision: 1,
          }));
        });
      }
      return Promise.resolve({
        ok: false,
        status: 500,
        headers: { get: () => 'application/json' },
        text: async () => JSON.stringify({ error: 'server down' }),
        json: async () => ({ error: 'server down' }),
      });
    };

    const { loadTasks, loadTasksSummary, tasksSlice } = await import(`./tasks.js?b2-500=${Date.now()}`);
    const firstFullPromise = loadTasks();
    await loadTasksSummary();
    resolveFirstFull();
    await firstFullPromise;

    expect(tasksSlice(store.get()).loaded).toBe(false);
    await new Promise((r) => setTimeout(r, 180));

    const after = tasksSlice(store.get());
    expect(fullCount).toBe(2);
    expect(after.loaded).toBe(false);
    expect(after.list).toEqual([]);
    expect(after.error).toBeTruthy();
  });

  // B3: after first full load fails (HTTP 500), subsequent refreshes must retry full load, never fall back to summary.
  test('B3: failed initial full load keeps requesting full on refreshTasks, never falls back to summary', async () => {
    resetTasks();
    let attempt = 0;
    const calls = [];
    globalThis.fetch = async (url) => {
      const u = String(url);
      calls.push(u);
      attempt++;
      if (attempt === 1) {
        return {
          ok: false,
          status: 500,
          headers: { get: () => 'application/json' },
          text: async () => JSON.stringify({ error: 'boom' }),
          json: async () => ({ error: 'boom' }),
        };
      }
      return jsonResponse({
        tasks: [{ id: 10, title: 'Recovered', place: 'you', status: 'pending', revision: 3 }],
        counts: { open_requests: 1, late_occurrences: 0, attention: 1, you: 1, backlog: 0, agents: 0 },
        revision: 3,
      });
    };

    const { ensureTasksLoaded, refreshTasks, tasksSlice } = await import(`./tasks.js?b3-retry=${Date.now()}`);
    await ensureTasksLoaded();
    expect(tasksSlice(store.get()).loaded).toBe(false);
    expect(tasksSlice(store.get()).error).toBeTruthy();

    refreshTasks();
    await new Promise((r) => setTimeout(r, 180));

    expect(calls).toEqual(['/api/tasks?include_owners=1', '/api/tasks?include_owners=1']);
    expect(tasksSlice(store.get()).loaded).toBe(true);
    expect(tasksSlice(store.get()).error).toBeNull();
    expect(tasksSlice(store.get()).list[0].title).toBe('Recovered');
  });

  // B6a/b/c: title response ordering, deletion cleanup, >200 chunking, and resolution after full list is loaded.
  test('B6a: out-of-order title responses do not overwrite newer titles and deleted IDs are cleared', async () => {
    resetTasks();
    let resolveFirst;
    let callNum = 0;
    globalThis.fetch = (url) => {
      const u = String(url);
      if (u.includes('summary=1')) {
        return Promise.resolve(jsonResponse({ counts: TASKS_INITIAL.counts, revision: callNum + 10 }));
      }
      if (u.startsWith('/api/tasks/titles')) {
        callNum++;
        if (callNum === 1) {
          return new Promise((resolve) => {
            resolveFirst = () => resolve(jsonResponse({ titles: { '7': 'Stale title', '8': 'Also stale' } }));
          });
        }
        // Second response arrives first: #7 renamed, #8 deleted (missing from map).
        return Promise.resolve(jsonResponse({ titles: { '7': 'Fresh title' } }));
      }
      return Promise.resolve(jsonResponse({}));
    };

    const { requestTaskTitle, loadTasksSummary, tasksSlice } = await import(`./tasks.js?b6a-order=${Date.now()}`);
    requestTaskTitle(7);
    requestTaskTitle(8);
    await new Promise((r) => setTimeout(r, 20)); // first titles request now in flight

    // Revision bump triggers refreshTaskTitles (call #2) which resolves immediately.
    await loadTasksSummary();
    await new Promise((r) => setTimeout(r, 20));
    expect(tasksSlice(store.get()).titles).toEqual({ '7': 'Fresh title' });

    // Now the older call #1 resolves late — must NOT overwrite #7 or resurrect #8.
    resolveFirst();
    await new Promise((r) => setTimeout(r, 20));
    expect(tasksSlice(store.get()).titles).toEqual({ '7': 'Fresh title' });
  });

  test('B6b: client chunks title requests into batches of <= 200 IDs', async () => {
    resetTasks();
    const batches = [];
    globalThis.fetch = async (url) => {
      const u = String(url);
      if (u.startsWith('/api/tasks/titles?ids=')) {
        const ids = u.split('ids=')[1].split(',');
        batches.push(ids.length);
        const titles = {};
        for (const id of ids) titles[id] = `Task ${id}`;
        return jsonResponse({ titles });
      }
      return jsonResponse({});
    };

    const { requestTaskTitle, tasksSlice } = await import(`./tasks.js?b6b-chunk=${Date.now()}`);
    for (let i = 1; i <= 250; i++) requestTaskTitle(i);
    await new Promise((r) => setTimeout(r, 30));

    expect(batches).toEqual([200, 50]);
    expect(tasksSlice(store.get()).titles['1']).toBe('Task 1');
    expect(tasksSlice(store.get()).titles['250']).toBe('Task 250');
  });

  test('B6c: requestTaskTitle still resolves archived/unlisted IDs after full list is loaded', async () => {
    resetTasks();
    const calls = [];
    globalThis.fetch = async (url) => {
      const u = String(url);
      calls.push(u);
      if (u.startsWith('/api/tasks/titles')) {
        return jsonResponse({ titles: { '999': 'Archived task' } });
      }
      return jsonResponse({
        tasks: [{ id: 1, title: 'Active task', place: 'you', status: 'pending', revision: 1 }],
        counts: TASKS_INITIAL.counts,
        revision: 5,
      });
    };

    const { loadTasks, requestTaskTitle, tasksSlice } = await import(`./tasks.js?b6c-postload=${Date.now()}`);
    await loadTasks();
    expect(tasksSlice(store.get()).loaded).toBe(true);

    // #1 is in tasks.list -> should NOT call /api/tasks/titles.
    requestTaskTitle(1);
    // #999 is archived / not in tasks.list -> MUST call /api/tasks/titles.
    requestTaskTitle(999);
    await new Promise((r) => setTimeout(r, 20));

    expect(calls).toEqual(['/api/tasks?include_owners=1', '/api/tasks/titles?ids=999']);
    expect(tasksSlice(store.get()).titles['999']).toBe('Archived task');
  });

  // B6d: full lists and deltas keep cached titles in sync, advance title seq,
  // and drop deleted IDs so toggling Agents' tasks never reverts to a stale title.
  test('B6d: delta rename updates cached title so disabling Agents tasks never reverts to old title', async () => {
    resetTasks();
    let agentsFetchCount = 0;
    let resolveLateTitle = null;
    let titleCallCount = 0;
    globalThis.fetch = (url, opts) => {
      const u = String(url);
      if (u.startsWith('/api/tasks/titles')) {
        titleCallCount++;
        if (titleCallCount === 1) {
          return Promise.resolve(jsonResponse({ titles: { '42': 'old', '43': 'to-delete' } }));
        }
        return new Promise((resolve) => {
          resolveLateTitle = () => resolve(jsonResponse({ titles: { '42': 'old', '43': 'to-delete' } }));
        });
      }
      if (u === '/api/tasks?include_agents=1') {
        agentsFetchCount++;
        if (agentsFetchCount === 1) {
          return Promise.resolve(jsonResponse({
            tasks: [
              { id: 42, title: 'old', place: 'agent', status: 'pending', revision: 1 },
              { id: 43, title: 'to-delete', place: 'agent', status: 'pending', revision: 1 },
            ],
            counts: { open_requests: 0, late_occurrences: 0, attention: 0, you: 0, backlog: 0, agents: 2 },
            revision: 10,
          }, { 'X-Moa-Tasks-Rev': 'inst:10' }));
        }
        // Delta response renames #42 -> 'updated' and deletes #43.
        expect(opts?.headers?.['X-Moa-Tasks-Since']).toBe('inst:10');
        return Promise.resolve(jsonResponse({
          delta: true,
          sync_rev: 'inst:11',
          upserted: [{ id: 42, title: 'updated', place: 'agent', status: 'pending', revision: 2 }],
          deleted: [43],
          counts: { open_requests: 0, late_occurrences: 0, attention: 0, you: 0, backlog: 0, agents: 1 },
          revision: 11,
        }, { 'X-Moa-Tasks-Rev': 'inst:11' }));
      }
      // Disabling Agents' tasks returns owners-only full list at same revision (11) without #42.
      return Promise.resolve(jsonResponse({
        tasks: [],
        counts: { open_requests: 0, late_occurrences: 0, attention: 0, you: 0, backlog: 0, agents: 0 },
        revision: 11,
      }, { 'X-Moa-Tasks-Rev': 'inst:11' }));
    };

    const { requestTaskTitle, setTasksAgents, loadTasks, loadTasksSummary, tasksSlice } = await import(`./tasks.js?b6d-sync=${Date.now()}`);
    // 1. Cold-start title fetch populates 'old' and 'to-delete'.
    requestTaskTitle(42);
    requestTaskTitle(43);
    await new Promise((r) => setTimeout(r, 20));
    expect(tasksSlice(store.get()).titles).toEqual({ '42': 'old', '43': 'to-delete' });

    // Start a second /api/tasks/titles fetch (via summary rev bump) that stays in flight.
    globalThis.fetch = ((orig) => (url, opts) => {
      if (String(url).includes('summary=1')) {
        return Promise.resolve(jsonResponse({ counts: TASKS_INITIAL.counts, revision: 9 }));
      }
      return orig(url, opts);
    })(globalThis.fetch);
    await loadTasksSummary();
    await new Promise((r) => setTimeout(r, 10));
    expect(titleCallCount).toBe(2);

    // 2. Enable Agents' tasks -> full list at rev 10.
    await setTasksAgents(true);
    expect(tasksSlice(store.get()).list.find((t) => t.id === 42)?.title).toBe('old');

    // 3. Delta arrives renaming #42 -> 'updated' and deleting #43.
    await loadTasks();
    expect(tasksSlice(store.get()).list.find((t) => t.id === 42)?.title).toBe('updated');
    expect(tasksSlice(store.get()).titles['42']).toBe('updated');
    expect(tasksSlice(store.get()).titles['43']).toBeUndefined();

    // Late in-flight /api/tasks/titles response arrives — must NOT revert #42 or resurrect #43.
    resolveLateTitle();
    await new Promise((r) => setTimeout(r, 20));
    expect(tasksSlice(store.get()).titles['42']).toBe('updated');
    expect(tasksSlice(store.get()).titles['43']).toBeUndefined();

    // 4. Disable Agents' tasks -> #42 leaves list, cached title must stay 'updated'.
    await setTasksAgents(false);
    expect(tasksSlice(store.get()).list).toEqual([]);
    expect(tasksSlice(store.get()).titles['42']).toBe('updated');
  });

  // Regression 7: ?view=tasks must share the in-flight full load between ensureTasksLoaded and startTasksSync.
  test('Regression 7: ensureTasksLoaded + startTasksSync({ full: true }) only fires 1 full GET', async () => {
    resetTasks();
    const calls = [];
    globalThis.location = { protocol: 'http:', host: 'localhost:8090' };
    globalThis.WebSocket = class FakeWS {
      constructor() { this.readyState = 1; }
      close() {}
    };
    globalThis.fetch = async (url) => {
      calls.push(String(url));
      await new Promise((r) => setTimeout(r, 20));
      return jsonResponse({
        tasks: [{ id: 1, title: 'One', place: 'you', status: 'pending', revision: 1 }],
        counts: TASKS_INITIAL.counts,
        revision: 1,
      });
    };

    const { ensureTasksLoaded, startTasksSync } = await import(`./tasks.js?reg7-single=${Date.now()}`);
    // Simulate Preact child effect (TasksScreen) running before parent effect (App).
    const p1 = ensureTasksLoaded();
    startTasksSync(() => {}, { full: true });
    await p1;

    expect(calls).toEqual(['/api/tasks?include_owners=1']);
  });

  test('delta deletedIds clears requestedTitles so archived tasks re-fetch and deleted tasks do not loop', async () => {
    resetTasks();
    const titleCalls = [];
    let fullFetchCount = 0;
    globalThis.fetch = async (url, opts) => {
      const u = String(url);
      if (u.startsWith('/api/tasks/titles')) {
        titleCalls.push(u);
        if (titleCalls.length === 1) {
          return jsonResponse({ titles: { '60': 'Will be archived', '61': 'Will be deleted' } });
        }
        // After delta deletedIds: #60 is archived (still resolved by /api/tasks/titles),
        // #61 is deleted (returns empty).
        const ids = u.split('ids=')[1].split(',');
        const titles = {};
        if (ids.includes('60')) titles['60'] = 'Archived title';
        return jsonResponse({ titles });
      }
      fullFetchCount++;
      if (fullFetchCount === 1) {
        return jsonResponse({
          tasks: [
            { id: 60, title: 'Will be archived', place: 'you', status: 'pending', revision: 1 },
            { id: 61, title: 'Will be deleted', place: 'you', status: 'pending', revision: 1 },
          ],
          counts: { open_requests: 0, late_occurrences: 0, attention: 0, you: 2, backlog: 0, agents: 0 },
          revision: 20,
        }, { 'X-Moa-Tasks-Rev': 'inst:20' });
      }
      expect(opts?.headers?.['X-Moa-Tasks-Since']).toBe('inst:20');
      return jsonResponse({
        delta: true,
        sync_rev: 'inst:21',
        upserted: [],
        deleted: [60, 61],
        counts: { open_requests: 0, late_occurrences: 0, attention: 0, you: 0, backlog: 0, agents: 0 },
        revision: 21,
      }, { 'X-Moa-Tasks-Rev': 'inst:21' });
    };

    const { requestTaskTitle, loadTasks, tasksSlice } = await import(`./tasks.js?deleted-re-fetch=${Date.now()}`);
    // 1. Populate titles cache before full load.
    requestTaskTitle(60);
    requestTaskTitle(61);
    await new Promise((r) => setTimeout(r, 20));
    expect(titleCalls).toEqual(['/api/tasks/titles?ids=60,61']);
    expect(tasksSlice(store.get()).titles).toEqual({ '60': 'Will be archived', '61': 'Will be deleted' });

    // 2. Full load then delta with deleted: [60, 61].
    await loadTasks();
    await loadTasks();
    expect(tasksSlice(store.get()).titles['60']).toBeUndefined();
    expect(tasksSlice(store.get()).titles['61']).toBeUndefined();

    // 3. Re-request both IDs:
    // (a) #60 (archived) re-fetches /api/tasks/titles and recovers its title.
    // (b) #61 (deleted) fetches /api/tasks/titles, receives empty, and stays absent.
    requestTaskTitle(60);
    requestTaskTitle(61);
    await new Promise((r) => setTimeout(r, 20));
    expect(titleCalls).toEqual([
      '/api/tasks/titles?ids=60,61',
      '/api/tasks/titles?ids=60,61',
    ]);
    expect(tasksSlice(store.get()).titles['60']).toBe('Archived title');
    expect(tasksSlice(store.get()).titles['61']).toBeUndefined();

    // 4. Calling requestTaskTitle(61) again must NOT loop / re-fetch.
    requestTaskTitle(61);
    await new Promise((r) => setTimeout(r, 20));
    expect(titleCalls.length).toBe(2);
  });
});
