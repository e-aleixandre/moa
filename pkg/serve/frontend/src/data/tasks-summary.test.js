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
});
