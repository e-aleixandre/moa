import { test, expect, beforeEach } from 'bun:test';
import { store, setState } from './store.js';
import {
  beginHistoryHydration, confirmHistoryHydrationInit, finishHistoryHydration,
  HISTORY_DELTA_HYDRATION_GRACE_MS, HISTORY_HYDRATION_GRACE_MS,
} from './history-hydration.js';
import { handleWsInit } from './ws-handlers.js';
import {
  INIT_IDLE_TIMEOUT_MS, reconnectAll, retryHistoryHydration, syncConnections,
} from './api.js';
import { loadSessions } from './session-actions.js';
import { historyHydrationTailVisible } from '../components/HistoryHydrationTail/HistoryHydrationTail.jsx';

beforeEach(() => {
  setState({ sessions: {}, activeSession: null, isMobile: false });
});

test('history hydration starts on socket open and ends at init', () => {
  setState({ sessions: { s1: { id: 's1', messages: [{ role: 'user' }], subagents: {} } } });

  expect(beginHistoryHydration('s1')).toBe(true);
  expect(store.get().sessions.s1.historyPending).toBe(true);

  handleWsInit('s1', { messages: [], subagents: [] });
  expect(store.get().sessions.s1.historyPending).toBe(false);
});

test('a delta resume keeps an uncertain cached transcript behind its boundary', () => {
  setState({ sessions: { s1: {
    id: 's1', messages: [{ role: 'user', _msg_id: 'durable-base' }], subagents: {},
  } } });

  beginHistoryHydration('s1', { deltaResume: true });

  expect(store.get().sessions.s1).toMatchObject({ historyPending: true, historyHydrated: false });
});

test('a settled session opens without a catching-up tail', () => {
  setState({ sessions: { s1: {
    id: 's1', messages: [{ role: 'user', _msg_id: 'durable-base' }], subagents: {},
  } } });

  beginHistoryHydration('s1');

  expect(store.get().sessions.s1).toMatchObject({
    historyPending: true, historyTailNeeded: false,
  });
});

test('a delta resume gives uncertain cached history extra grace', () => {
  const originalSetTimeout = globalThis.setTimeout;
  const originalClearTimeout = globalThis.clearTimeout;
  const timers = [];
  globalThis.setTimeout = (callback, delay) => {
    const timer = { callback, delay };
    timers.push(timer);
    return timer;
  };
  globalThis.clearTimeout = (timer) => {
    const index = timers.indexOf(timer);
    if (index >= 0) timers.splice(index, 1);
  };
  try {
    setState({ sessions: { s1: {
      id: 's1', unseen: true, unseenSeq: 2, historyCacheSeq: 1,
      messages: [{ role: 'user', _msg_id: 'durable-base' }], subagents: {},
    } } });

    beginHistoryHydration('s1', { deltaResume: true });

    expect(timers[0].delay).toBe(HISTORY_DELTA_HYDRATION_GRACE_MS);
    expect(store.get().sessions.s1.historyTailReady).toBe(false);
    confirmHistoryHydrationInit('s1', { deltaBase: true });
    expect(store.get().sessions.s1).toMatchObject({
      historyTailNeeded: false, historyTailReady: false,
    });
  } finally {
    globalThis.setTimeout = originalSetTimeout;
    globalThis.clearTimeout = originalClearTimeout;
  }
});

test('a full-init fallback inside the grace period never flashes a catching-up tail', () => {
  setState({ sessions: { s1: {
    id: 's1', unseen: true, unseenSeq: 2, historyCacheSeq: 1,
    messages: [{ role: 'user', _msg_id: 'durable-base' }], subagents: {},
  } } });

  beginHistoryHydration('s1', { deltaResume: true });
  confirmHistoryHydrationInit('s1');

  expect(historyHydrationTailVisible(store.get().sessions.s1)).toBe(false);
});

test('socket resume token uses the last durable row before a terminal subagent card', () => {
  const originalWebSocket = globalThis.WebSocket;
  const originalLocation = globalThis.location;
  class TestWebSocket {
    constructor(url) { this.url = url; TestWebSocket.instances.push(this); }
    close() { this.onclose?.(); }
  }
  TestWebSocket.instances = [];
  globalThis.WebSocket = TestWebSocket;
  globalThis.location = { protocol: 'http:', host: 'localhost' };
  try {
    setState({ sessions: { s1: { id: 's1', messages: [], subagents: {} } } });
    syncConnections(['s1']);
    expect(TestWebSocket.instances[0].url).not.toContain('since_msg');
    syncConnections([]);

    setState({ sessions: { s1: {
      id: 's1', messages: [{ role: 'user', _msg_id: 'durable-base' }], subagents: {},
    } } });
    syncConnections(['s1']);
    expect(TestWebSocket.instances[1].url).toContain('since_msg=durable-base');
    syncConnections([]);

    setState({ sessions: { s1: {
      id: 's1', messages: [
        { role: 'user', _msg_id: 'durable-base' },
        { _type: 'tool_start', tool_call_id: 'subagent-job-1', tool_name: 'subagent', status: 'done', result: 'finished' },
      ], subagents: {},
    } } });
    syncConnections(['s1']);
    expect(TestWebSocket.instances[2].url).toContain('since_msg=durable-base');
    syncConnections([]);

    setState({ sessions: { s1: {
      id: 's1', messages: [
        { role: 'user', _msg_id: 'durable-base' },
        { role: 'user', _msg_id: 'c-pending', _optimistic: true },
      ], subagents: {},
    } } });
    syncConnections(['s1']);
    expect(TestWebSocket.instances[3].url).toContain('since_msg=durable-base');
    syncConnections([]);

    setState({ sessions: { s1: {
      id: 's1', messages: [{ _type: 'tool_start', tool_call_id: 'subagent-job-1', tool_name: 'subagent', status: 'done' }], subagents: {},
    } } });
    syncConnections(['s1']);
    expect(TestWebSocket.instances[4].url).not.toContain('since_msg');
    syncConnections([]);
  } finally {
    globalThis.WebSocket = originalWebSocket;
    globalThis.location = originalLocation;
  }
});

test('a delta after a terminal subagent card keeps one reconciled card', () => {
  const base = { role: 'user', _msg_id: 'durable-base', timestamp: 1, content: [{ type: 'text', text: 'start' }] };
  const terminal = {
    _type: 'tool_start', tool_call_id: 'subagent-job-1', subagentJobId: 'job-1', tool_name: 'subagent',
    args: { task: 'inspect' }, status: 'done', result: 'cached result', finishedAtMs: 2000,
  };
  setState({ sessions: { s1: { id: 's1', messages: [base, terminal], subagents: {} } } });

  handleWsInit('s1', {
    delta_base: 'durable-base',
    messages: [{ role: 'assistant', msg_id: 'after-base', timestamp: 3, content: [{ type: 'text', text: 'after' }] }],
    subagents: [],
    subagent_outcomes: [{ job_id: 'job-1', task: 'inspect', status: 'completed', result: 'authoritative result', finished_at_ms: 2000 }],
  });

  const messages = store.get().sessions.s1.messages;
  expect(messages.map(m => m.tool_call_id || m._msg_id)).toEqual(['durable-base', 'subagent-job-1', 'after-base']);
  expect(messages.filter(m => m.tool_call_id === 'subagent-job-1')).toHaveLength(1);
  expect(messages[1]).toMatchObject({ result: 'authoritative result', status: 'done' });
});

function withSockets(run) {
  const originals = { WebSocket, location: globalThis.location, setTimeout, clearTimeout };
  const timers = new Set();
  const sockets = [];
  globalThis.WebSocket = class {
    constructor() { sockets.push(this); }
    close() { this.onclose?.(); }
  };
  globalThis.location = { protocol: 'http:', host: 'localhost' };
  globalThis.setTimeout = (callback, delay) => {
    const timer = { callback, delay };
    timers.add(timer);
    return timer;
  };
  globalThis.clearTimeout = timer => timers.delete(timer);
  const timerFor = delay => [...timers].find(timer => timer.delay === delay);
  const fire = delay => {
    const timer = timerFor(delay);
    expect(timer).toBeDefined();
    timers.delete(timer);
    timer.callback();
  };
  const session = () => store.get().sessions.s1;
  const socket = () => sockets.at(-1);
  const init = () => socket().onmessage({ data: JSON.stringify({
    type: 'init', data: {
      messages: [{ role: 'user', msg_id: 'base', content: [] }], subagents: [],
      server_instance: 'instance-a', attention_namespace: 'instance-a:1',
    },
  }) });
  try {
    setState({ sessions: { s1: { id: 's1', messages: [], subagents: {} } } });
    run({ socket, session, timerFor, fire, init });
  } finally {
    syncConnections([]);
    Object.assign(globalThis, originals);
  }
}

test('switching away during the first backoff cancels both grace and retry without a flash', () => {
  withSockets(({ socket, session, timerFor }) => {
    syncConnections(['s1']);
    socket().close();
    expect(historyHydrationTailVisible(session())).toBe(false);
    syncConnections([]);
    expect(timerFor(HISTORY_HYDRATION_GRACE_MS)).toBeUndefined();
    expect(timerFor(1000)).toBeUndefined();
    expect(session()).toMatchObject({ historyPending: false, historyStale: false });
    syncConnections(['s1']);
    expect(historyHydrationTailVisible(session())).toBe(false);
  });
});

test('the first retry keeps the no-cache skeleton and its original grace window', () => {
  withSockets(({ socket, session, fire, init }) => {
    syncConnections(['s1']);
    fire(HISTORY_HYDRATION_GRACE_MS);
    socket().close();
    expect(session()).toMatchObject({ historyPending: true, historyTailReady: true, historyStale: false });
    fire(1000);
    expect(session()).toMatchObject({ historyPending: true, historyTailReady: true, historyStale: false });
    init();
    expect(historyHydrationTailVisible(session())).toBe(false);
  });
});

test('a close after init revokes authority, syncs through retry and only then reports failure', () => {
  withSockets(({ socket, session, fire, init }) => {
    syncConnections(['s1']);
    init();
    expect(session().historyHydrated).toBe(true);
    socket().close();
    expect(session()).toMatchObject({ historyPending: true, historyHydrated: false, historyStale: false });
    expect(historyHydrationTailVisible(session())).toBe(false);
    fire(1000);
    fire(HISTORY_DELTA_HYDRATION_GRACE_MS);
    expect(historyHydrationTailVisible(session())).toBe(true);
    expect(session().historyStale).toBe(false);
    socket().close();
    expect(session().historyStale).toBe(true);
    fire(2000);
    expect(session().historyStale).toBe(true);
    init();
    expect(session()).toMatchObject({ historyHydrated: true, historyPending: false, historyStale: false });
    expect(historyHydrationTailVisible(session())).toBe(false);
    socket().close();
    expect(session().historyStale).toBe(false);
  });
});

test('a failed manual Retry restores the action immediately, not after another backoff', () => {
  withSockets(({ socket, session, fire, init }) => {
    syncConnections(['s1']);
    socket().close();
    fire(1000);
    socket().close();
    expect(session().historyStale).toBe(true);
    retryHistoryHydration('s1');
    expect(session().historyStale).toBe(false);
    socket().close();
    expect(session().historyStale).toBe(true);
    retryHistoryHydration('s1');
    init();
    expect(session()).toMatchObject({ historyStale: false, historyHydrated: true });
  });
});

test('a full idle timeout is persistent even on the first attempt', () => {
  withSockets(({ session, fire }) => {
    syncConnections(['s1']);
    fire(INIT_IDLE_TIMEOUT_MS);
    expect(session()).toMatchObject({ historyPending: false, historyStale: true });
  });
});

test('an offline close offers retry without waiting for another failure', () => {
  const previous = Object.getOwnPropertyDescriptor(navigator, 'onLine');
  Object.defineProperty(navigator, 'onLine', { value: false, configurable: true });
  try {
    withSockets(({ socket, session }) => {
      syncConnections(['s1']);
      socket().close();
      expect(session().historyStale).toBe(true);
    });
  } finally {
    if (previous) Object.defineProperty(navigator, 'onLine', previous);
    else delete navigator.onLine;
  }
});

test('an offline failure keeps Retry across network return until a replacement delivers init', () => {
  const previous = Object.getOwnPropertyDescriptor(navigator, 'onLine');
  Object.defineProperty(navigator, 'onLine', { value: false, configurable: true, writable: true });
  try {
    withSockets(({ socket, session, init }) => {
      syncConnections(['s1']);
      const offline = socket();
      offline.close();
      expect(session().historyStale).toBe(true);
      expect(historyHydrationTailVisible(session())).toBe(true);

      navigator.onLine = true;
      reconnectAll();
      expect(socket()).not.toBe(offline);
      socket().close(); // No init, and no advance to the next backoff.
      expect(session().historyStale).toBe(true);
      expect(historyHydrationTailVisible(session())).toBe(true);

      reconnectAll();
      reconnectAll(); // Replace an in-flight retry as well as a queued one.
      expect(session().historyStale).toBe(true);
      init();
      expect(session()).toMatchObject({ historyStale: false, historyHydrated: true });
      expect(historyHydrationTailVisible(session())).toBe(false);
    });
  } finally {
    if (previous) Object.defineProperty(navigator, 'onLine', previous);
    else delete navigator.onLine;
  }
});

test('a background timeout does not greet the returning reader with an error', () => {
  const previous = globalThis.document;
  try {
    globalThis.document = { hidden: true };
    withSockets(({ session, fire, init }) => {
      syncConnections(['s1']);
      fire(INIT_IDLE_TIMEOUT_MS);
      expect(session().historyStale).toBe(false);
      globalThis.document = previous;
      reconnectAll();
      expect(historyHydrationTailVisible(session())).toBe(false);
      init();
      expect(session().historyHydrated).toBe(true);
    });
  } finally {
    globalThis.document = previous;
  }
});

test('foreground replaces a connecting socket and ignores its late close', () => {
  withSockets(({ socket, session, timerFor, fire }) => {
    setState({ sessions: { s1: { ...session(), messages: [{ role: 'assistant' }], historyCacheSeq: 7 } } });
    syncConnections(['s1']);
    const old = socket();
    const timeout = timerFor(INIT_IDLE_TIMEOUT_MS);
    setState({ sessions: { s1: { ...session(), unseen: true, unseenSeq: 8 } } });
    reconnectAll();
    expect(socket()).not.toBe(old);
    old.onclose();
    expect(timerFor(INIT_IDLE_TIMEOUT_MS)).not.toBe(timeout);
    expect(timerFor(1000)).toBeUndefined();
    expect(historyHydrationTailVisible(session())).toBe(false);
    fire(HISTORY_HYDRATION_GRACE_MS);
    expect(historyHydrationTailVisible(session())).toBe(true);
    expect(session().historyStale).toBe(false);
  });
});

test('foreground starts fresh grace even during backoff, without resetting network backoff', () => {
  withSockets(({ socket, session, timerFor, fire }) => {
    syncConnections(['s1']);
    const abandonedTimeout = timerFor(INIT_IDLE_TIMEOUT_MS);
    socket().close();
    fire(HISTORY_HYDRATION_GRACE_MS);
    reconnectAll();
    expect(timerFor(INIT_IDLE_TIMEOUT_MS)).not.toBe(abandonedTimeout);
    expect(timerFor(1000)).toBeUndefined();
    expect(session()).toMatchObject({ historyPending: true, historyTailNeeded: true, historyTailReady: false });
    socket().close();
    expect(session().historyStale).toBe(false);
    fire(HISTORY_HYDRATION_GRACE_MS);
    expect(historyHydrationTailVisible(session())).toBe(true);
    fire(2000);
  });
});

test('a poll does not restore stale history after a successful hydration', async () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = (path) => {
    // The roster is fetched WITH the owner conversations: the store has to
    // hold an owner's session to open and stream it, and the lists filter on
    // `kind` instead (data/util/project-sessions.js).
    if (String(path).startsWith('/api/sessions')) {
      return Promise.resolve(new Response(JSON.stringify([{
        id: 's1', title: 'Poll replacement', state: 'idle', cwd: '/x',
      }]), { status: 200 }));
    }
    return Promise.resolve(new Response('', { status: 204 }));
  };
  try {
    setState({
      isMobile: true,
      sessions: {
        s1: {
          id: 's1', messages: [{ role: 'assistant' }], subagents: {},
          historyStale: true, historyHydrated: false,
        },
      },
    });
    beginHistoryHydration('s1');
    handleWsInit('s1', { messages: [], subagents: [] });
    expect(store.get().sessions.s1).toMatchObject({ historyStale: false, historyHydrated: true });

    await loadSessions();

    expect(store.get().sessions.s1).toMatchObject({
      title: 'Poll replacement', historyStale: false, historyHydrated: true,
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});


test('an ordinary up-to-date session open never renders a hydration tail', () => {
  setState({ sessions: { s1: {
    id: 's1', messages: [{ role: 'assistant' }], subagents: {},
    historyCacheSeq: 7,
  } } });

  beginHistoryHydration('s1');

  expect(store.get().sessions.s1.historyTailNeeded).toBe(false);
  expect(historyHydrationTailVisible(store.get().sessions.s1)).toBe(false);
  finishHistoryHydration('s1');
});

test('an init landing within the grace delay never flashes a hydration tail', () => {
  const originalSetTimeout = globalThis.setTimeout;
  const originalClearTimeout = globalThis.clearTimeout;
  const timers = [];
  globalThis.setTimeout = (callback, delay) => {
    const timer = { callback, delay };
    timers.push(timer);
    return timer;
  };
  globalThis.clearTimeout = (timer) => {
    const index = timers.indexOf(timer);
    if (index >= 0) timers.splice(index, 1);
  };
  try {
    setState({ sessions: { s1: { id: 's1', messages: [], subagents: {} } } });
    beginHistoryHydration('s1');
    expect(historyHydrationTailVisible(store.get().sessions.s1)).toBe(false);
    expect(timers.some(timer => timer.delay === HISTORY_HYDRATION_GRACE_MS)).toBe(true);

    finishHistoryHydration('s1', { shown: true });

    expect(timers.some(timer => timer.delay === HISTORY_HYDRATION_GRACE_MS)).toBe(false);
    expect(historyHydrationTailVisible(store.get().sessions.s1)).toBe(false);
  } finally {
    globalThis.setTimeout = originalSetTimeout;
    globalThis.clearTimeout = originalClearTimeout;
  }
});

test('a transcript behind an unseen occurrence appears after the grace delay', () => {
  const originalSetTimeout = globalThis.setTimeout;
  const originalClearTimeout = globalThis.clearTimeout;
  const timers = [];
  globalThis.setTimeout = (callback, delay) => {
    const timer = { callback, delay };
    timers.push(timer);
    return timer;
  };
  globalThis.clearTimeout = (timer) => {
    const index = timers.indexOf(timer);
    if (index >= 0) timers.splice(index, 1);
  };
  try {
    setState({ sessions: { s1: {
      id: 's1', messages: [{ role: 'assistant' }], subagents: {},
      unseen: true, unseenSeq: 8, historyCacheSeq: 7,
    } } });
    beginHistoryHydration('s1');
    expect(historyHydrationTailVisible(store.get().sessions.s1)).toBe(false);

    timers.find(timer => timer.delay === HISTORY_HYDRATION_GRACE_MS).callback();

    expect(historyHydrationTailVisible(store.get().sessions.s1)).toBe(true);
    finishHistoryHydration('s1');
  } finally {
    globalThis.setTimeout = originalSetTimeout;
    globalThis.clearTimeout = originalClearTimeout;
  }
});

test('ordinary live sessions without a hydration boundary never render a tail', () => {
  expect(historyHydrationTailVisible({ historyPending: false })).toBe(false);
  expect(historyHydrationTailVisible({})).toBe(false);
  expect(historyHydrationTailVisible({ historyPending: true })).toBe(false);
  expect(historyHydrationTailVisible({ historyPending: true, historyTailNeeded: true })).toBe(false);
  expect(historyHydrationTailVisible({ historyPending: true, historyTailNeeded: true, historyTailReady: true })).toBe(true);
  expect(historyHydrationTailVisible({ historyStale: true })).toBe(true);
});
