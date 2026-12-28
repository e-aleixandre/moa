// session-actions.test.js — run with `bun test`
//
// Verifies the session poll (loadSessions) preserves WS/live-only fields that
// the /api/sessions response doesn't carry — in particular the OpenAI usage
// percents, which have no poller to restore them (regression: they flickered
// away every poll tick).
import { test, expect, beforeEach } from 'bun:test';

let apiResponse = [];

const { store, setState, updateSession } = await import('./store.js');
const { syncConnections } = await import('./api.js');
const { createSession, deleteSession, dismissAskUser, loadSessions, loadUsage, openPersistedSubagent, openBashJob, recallQueuedSteers, redirectQueuedSteers, sendMessage, setOwnerDetached, startPolling, stopPolling, stopRun } = await import('./session-actions.js');
const { getToasts, removeToast } = await import('./notifications.js');
const { __resetSteerRestoreForTests } = await import('./steer-restore.js');
const { consumeComposerDrop } = await import('./share.js');
const { adoptAttentionNamespace, handleWsRunTokens, handleWsStateChange, handleWsSteersCanceled, handleWsSteersRedirected } = await import('./ws-handlers.js');

beforeEach(() => {
  apiResponse = [];
  __resetSteerRestoreForTests();
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify(apiResponse), { status: 200 }));
  setState({ sessions: {}, tileTree: null, activeSession: null });
  getToasts().forEach(({ id }) => removeToast(id));
});

test('createSession publishes and selects the POST response without a roster GET', async () => {
  const calls = [];
  globalThis.fetch = (path, opts) => {
    calls.push({ path, opts });
    return Promise.resolve(new Response(JSON.stringify({
      id: 'created', title: 'New session', state: 'idle', provider: 'openai', cwd: '/work',
      thinking: 'low', permission_mode: 'ask', context_percent: 12,
    }), { status: 200 }));
  };
  setState({ isMobile: true });

  await createSession({ cwd: '/work' });

  expect(calls).toHaveLength(1);
  expect(calls[0].path).toBe('/api/sessions');
  expect(calls[0].opts.method).toBe('POST');
  expect(store.get().activeSession).toBe('created');
  expect(store.get().sessions.created).toMatchObject({
    id: 'created', title: 'New session', thinking: 'low', permissionMode: 'ask', contextPercent: 12,
  });
  setState({ isMobile: false });
});

test('an in-flight roster from before create cannot erase the created session', async () => {
  let resolveRoster;
  globalThis.fetch = (path, opts) => {
    if (opts.method === 'GET') return new Promise(resolve => { resolveRoster = resolve; });
    return Promise.resolve(new Response(JSON.stringify({
      id: 'created', title: 'New session', state: 'idle', provider: 'openai', cwd: '/work',
    }), { status: 200 }));
  };
  setState({ isMobile: true });

  const roster = loadSessions();
  await Promise.resolve();
  await createSession({ cwd: '/work' });
  resolveRoster(new Response(JSON.stringify([]), { status: 200 }));
  await roster;

  expect(store.get().sessions.created).toMatchObject({ id: 'created', title: 'New session' });
  expect(store.get().activeSession).toBe('created');
  setState({ isMobile: false });
});

test('a successful delete fences an older roster without losing concurrent updates', async () => {
  let resolveOldRoster;
  globalThis.fetch = (path, opts) => {
    if (opts.method === 'GET') return new Promise(resolve => { resolveOldRoster = resolve; });
    return Promise.resolve(new Response(null, { status: 204 }));
  };
  setState({ sessions: {
    deleted: { id: 'deleted', state: 'idle', provider: 'openai', cwd: '/work', subagents: {} },
    kept: { id: 'kept', state: 'idle', provider: 'openai', cwd: '/work', subagents: {} },
  } });

  const oldRoster = loadSessions();
  await Promise.resolve();
  await deleteSession('deleted');
  // This models a WS update that lands after DELETE succeeds but before the
  // old GET resolves; delete cleanup must not replace this newer local state.
  updateSession('kept', { title: 'updated while deleting' });
  resolveOldRoster(new Response(JSON.stringify([
    { id: 'deleted', title: 'stale', state: 'idle', provider: 'openai', cwd: '/work' },
    { id: 'kept', title: 'old', state: 'idle', provider: 'openai', cwd: '/work' },
  ]), { status: 200 }));
  await oldRoster;

  expect(store.get().sessions.deleted).toBeUndefined();
  expect(store.get().sessions.kept.title).toBe('updated while deleting');
});

test('setOwnerDetached fences an older roster owner reference', async () => {
  let resolveOldRoster;
  globalThis.fetch = (path, opts) => {
    if (opts.method === 'GET') return new Promise(resolve => { resolveOldRoster = resolve; });
    return Promise.resolve(new Response(JSON.stringify({
      id: 's1', owner_id: '', owner_name: '', detached_owner_id: 'owner-1', detached_owner_name: 'Owner',
    }), { status: 200 }));
  };
  setState({ sessions: { s1: { id: 's1', state: 'idle', provider: 'openai', cwd: '/work', subagents: {} } } });

  const oldRoster = loadSessions();
  await Promise.resolve();
  await setOwnerDetached('s1', true);
  resolveOldRoster(new Response(JSON.stringify([{
    id: 's1', state: 'idle', provider: 'openai', cwd: '/work', owner_id: 'owner-1', owner_name: 'Owner',
  }]), { status: 200 }));
  await oldRoster;

  expect(store.get().sessions.s1).toMatchObject({
    ownerId: '', ownerName: '', detachedOwnerId: 'owner-1', detachedOwnerName: 'Owner',
  });
});

test('a failed create does not add a roster entry', async () => {
  globalThis.fetch = () => Promise.resolve(new Response('nope', { status: 500 }));

  await expect(createSession({ cwd: '/work' })).rejects.toThrow('500');

  expect(store.get().sessions).toEqual({});
});

test('a failed delete surfaces an error toast', async () => {
  globalThis.fetch = () => Promise.resolve(new Response('nope', { status: 500 }));

  await expect(deleteSession('s1')).rejects.toThrow('500');

  expect(getToasts()).toEqual([expect.objectContaining({
    title: 'Could not delete session',
    type: 'error',
  })]);
});

test('a later roster reconciles a created session without duplicates', async () => {
  let roster = [];
  globalThis.fetch = (path, opts) => {
    if (opts.method === 'POST') return Promise.resolve(new Response(JSON.stringify({
      id: 'created', title: 'New session', state: 'idle', provider: 'openai', cwd: '/work',
    }), { status: 200 }));
    return Promise.resolve(new Response(JSON.stringify(roster), { status: 200 }));
  };
  setState({ isMobile: true });

  await createSession({ cwd: '/work' });
  store.get().sessions.created.streamingText = 'local WS text';
  roster = [{
    id: 'created', title: 'Server title', state: 'idle', provider: 'openai', cwd: '/work',
    updated: '2026-08-22T17:00:00Z',
  }];
  await loadSessions();

  expect(Object.keys(store.get().sessions)).toEqual(['created']);
  expect(store.get().sessions.created).toMatchObject({
    title: 'Server title', streamingText: 'local WS text', updated: Date.parse('2026-08-22T17:00:00Z'),
  });
  setState({ isMobile: false });
});

test('loadSessions preserves OpenAI rate-limit percents across a poll', async () => {
  // Seed an existing OpenAI session carrying live-only usage percents.
  setState({
    sessions: {
      s1: {
        id: 's1', provider: 'openai', state: 'idle', subagents: {},
        rlFiveHourPct: 42, rlSevenDayPct: 55,
      },
    },
  });
  // The poll response knows nothing about the usage percents.
  apiResponse = [{ id: 's1', title: 'S1', state: 'idle', provider: 'openai', cwd: '/x' }];

  await loadSessions();

  const s1 = store.get().sessions.s1;
  expect(s1.rlFiveHourPct).toBe(42);
  expect(s1.rlSevenDayPct).toBe(55);
});

test('loadSessions leaves rate-limit percents undefined for a fresh session', async () => {
  apiResponse = [{ id: 's2', title: 'S2', state: 'idle', provider: 'openai', cwd: '/y' }];

  await loadSessions();

  const s2 = store.get().sessions.s2;
  expect(s2.rlFiveHourPct).toBeUndefined();
  expect(s2.rlSevenDayPct).toBeUndefined();
});

test('loadSessions restores an unread result from the serve snapshot', async () => {
  apiResponse = [{ id: 's3', title: 'S3', state: 'idle', provider: 'openai', cwd: '/z', unseen: true }];

  await loadSessions();

  expect(store.get().sessions.s3.unseen).toBe(true);
});


test('a roster poll never sets a read candidate or revives its acknowledged cursor occurrence', async () => {
  setState({ sessions: { s3: {
    id: 's3', state: 'idle', provider: 'openai', cwd: '/z', subagents: {},
    attentionNamespace: 'server-a:2', unseen: false, unseenSeq: 8,
    ackedThroughSeq: 8, readCandidateSeq: 5,
  } } });
  apiResponse = [{
    id: 's3', title: 'S3', state: 'idle', provider: 'openai', cwd: '/z',
    server_instance: 'server-a', attention_namespace: 'server-a:2', unseen: true, unseen_seq: 8,
  }];
  await loadSessions();
  expect(store.get().sessions.s3).toMatchObject({ unseen: false, unseenSeq: 8, ackedThroughSeq: 8, readCandidateSeq: 5 });
});

test('loadSessions ignores a stale namespace and atomically resets for a newer incarnation', async () => {
  setState({ sessions: { s3: {
    id: 's3', state: 'idle', provider: 'openai', cwd: '/z', subagents: {},
    attentionNamespace: 'server-a:2', unseen: true, unseenSeq: 9,
    ackedThroughSeq: 5, readCandidateSeq: 5, readThroughMsgId: 'reply',
  } } });
  apiResponse = [{
    id: 's3', title: 'S3', state: 'idle', provider: 'openai', cwd: '/z',
    attention_namespace: 'server-a:1', unseen: false, unseen_seq: 0,
  }];
  await loadSessions();
  expect(store.get().sessions.s3).toMatchObject({
    attentionNamespace: 'server-a:2', unseen: true, unseenSeq: 9, ackedThroughSeq: 5, readCandidateSeq: 5,
  });
  expect(store.get().sessions.s3.readThroughMsgId).toBe('reply');

  apiResponse = [{
    id: 's3', title: 'S3', state: 'idle', provider: 'openai', cwd: '/z',
    attention_namespace: 'server-a:3', unseen: false, unseen_seq: 0,
  }];
  await loadSessions();
  expect(store.get().sessions.s3).toMatchObject({
    attentionNamespace: 'server-a:3', unseen: false, unseenSeq: 0, ackedThroughSeq: 0, readCandidateSeq: 0,
  });
  expect(store.get().sessions.s3.readThroughMsgId).toBeUndefined();
});

test('loadSessions accepts a namespace from a different server process', async () => {
  setState({ sessions: { s3: {
    id: 's3', state: 'idle', provider: 'openai', cwd: '/z', subagents: {},
    attentionNamespace: 'server-a:99', unseen: true, unseenSeq: 99,
    ackedThroughSeq: 99, readCandidateSeq: 99,
  } } });
  apiResponse = [{
    id: 's3', title: 'S3', state: 'idle', provider: 'openai', cwd: '/z',
    attention_namespace: 'server-b:1', unseen: true, unseen_seq: 1,
  }];
  await loadSessions();
  expect(store.get().sessions.s3).toMatchObject({
    attentionNamespace: 'server-b:1', unseen: true, unseenSeq: 1, ackedThroughSeq: 0, readCandidateSeq: 0,
  });
});

test('an older roster response is fully ignored after a newer process namespace is applied', async () => {
  const originalWebSocket = globalThis.WebSocket;
  const originalLocation = globalThis.location;
  let resolveOlderRoster;
  let rosterCalls = 0;
  class TestWebSocket {
    constructor() { TestWebSocket.instances.push(this); }
    close() { this.closeCount = (this.closeCount || 0) + 1; this.onclose?.(); }
  }
  TestWebSocket.instances = [];
  globalThis.WebSocket = TestWebSocket;
  globalThis.location = { protocol: 'http:', host: 'localhost' };
  globalThis.fetch = (path) => {
    if (String(path).includes('/read?')) return Promise.resolve(new Response('', { status: 204 }));
    rosterCalls += 1;
    if (rosterCalls === 1) return new Promise(resolve => { resolveOlderRoster = resolve; });
    return Promise.resolve(new Response(JSON.stringify([{
      id: 's3', title: 'S3 from B', state: 'idle', provider: 'openai', cwd: '/z',
      server_instance: 'server-b', attention_namespace: 'server-b:1', unseen: true, unseen_seq: 7,
    }]), { status: 200 }));
  };
  setState({
    sessions: { s3: {
      id: 's3', state: 'idle', provider: 'openai', cwd: '/z', subagents: {}, messages: [],
      attentionNamespace: 'server-a:1', serverInstance: 'server-a', unseen: true, unseenSeq: 9,
      ackedThroughSeq: 5, readCandidateSeq: 5,
    } },
    activeSession: 's3', isMobile: true,
  });

  try {
    syncConnections(['s3']);
    const oldSocket = TestWebSocket.instances[0];
    const older = loadSessions();
    await Promise.resolve();
    await loadSessions();

    const socketB = TestWebSocket.instances[1];
    expect(oldSocket.closeCount).toBe(1);
    expect(store.get().sessions.s3).toMatchObject({
      title: 'S3 from B', attentionNamespace: 'server-b:1', unseenSeq: 7,
      ackedThroughSeq: 0, readCandidateSeq: 0,
    });

    resolveOlderRoster(new Response(JSON.stringify([{
      id: 's3', title: 'S3 from A', state: 'idle', provider: 'openai', cwd: '/z',
      server_instance: 'server-a', attention_namespace: 'server-a:1', unseen: false, unseen_seq: 0,
    }]), { status: 200 }));
    await older;

    expect(TestWebSocket.instances).toHaveLength(2);
    expect(socketB.closeCount || 0).toBe(0);
    expect(store.get().sessions.s3).toMatchObject({
      title: 'S3 from B', attentionNamespace: 'server-b:1', unseen: true, unseenSeq: 7,
      ackedThroughSeq: 0, readCandidateSeq: 0,
    });
  } finally {
    syncConnections([]);
    globalThis.WebSocket = originalWebSocket;
    if (originalLocation === undefined) delete globalThis.location;
    else globalThis.location = originalLocation;
    setState({ isMobile: false });
  }
});

test('a restart roster converges on its new socket and resumes acknowledgement', async () => {
  const originalWebSocket = globalThis.WebSocket;
  const originalLocation = globalThis.location;
  const reads = [];
  class TestWebSocket {
    constructor() { TestWebSocket.instances.push(this); }
    close() { this.closeCount = (this.closeCount || 0) + 1; this.onclose?.(); }
  }
  TestWebSocket.instances = [];
  globalThis.WebSocket = TestWebSocket;
  globalThis.location = { protocol: 'http:', host: 'localhost' };
  globalThis.fetch = (path) => {
    if (String(path).includes('/read?')) {
      reads.push(path);
      return Promise.resolve(new Response('', { status: 204 }));
    }
    return Promise.resolve(new Response(JSON.stringify([{
      id: 's3', title: 'S3', state: 'idle', provider: 'openai', cwd: '/z',
      server_instance: 'server-b', attention_namespace: 'server-b:1', unseen: true, unseen_seq: 7,
    }]), { status: 200 }));
  };
  setState({
    sessions: { s3: {
      id: 's3', state: 'idle', provider: 'openai', cwd: '/z', subagents: {}, messages: [],
      attentionNamespace: 'server-a:1', serverInstance: 'server-a', unseen: true, unseenSeq: 9,
      ackedThroughSeq: 5, readCandidateSeq: 5,
    } },
    activeSession: 's3', isMobile: true,
  });

  try {
    syncConnections(['s3']);
    await loadSessions();
    const socketB = TestWebSocket.instances[1];
    socketB.onmessage({ data: JSON.stringify({ type: 'init', data: {
      messages: [], subagents: [], state: 'idle', server_instance: 'server-b',
      attention_namespace: 'server-b:1', last_seq: 7,
    } }) });
    await new Promise(resolve => setTimeout(resolve, 0));

    expect(socketB.closeCount || 0).toBe(0);
    expect(store.get().sessions.s3).toMatchObject({
      attentionNamespace: 'server-b:1', unseen: false, unseenSeq: 7,
      ackedThroughSeq: 7, readCandidateSeq: 7,
    });
    expect(reads).toEqual(['/api/sessions/s3/read?through_seq=7&attention_namespace=server-b%3A1']);
  } finally {
    syncConnections([]);
    globalThis.WebSocket = originalWebSocket;
    if (originalLocation === undefined) delete globalThis.location;
    else globalThis.location = originalLocation;
    setState({ isMobile: false });
  }
});

test('a late frame from a superseded attention incarnation cannot acknowledge the new cursor', async () => {
  const originalWebSocket = globalThis.WebSocket;
  const originalLocation = globalThis.location;
  const reads = [];
  class TestWebSocket {
    constructor() { TestWebSocket.instances.push(this); }
    close() { this.onclose?.(); }
  }
  TestWebSocket.instances = [];
  globalThis.WebSocket = TestWebSocket;
  globalThis.location = { protocol: 'http:', host: 'localhost' };
  globalThis.fetch = (path) => {
    if (String(path).includes('/read?')) reads.push(path);
    return Promise.resolve(new Response(JSON.stringify(apiResponse), { status: 200 }));
  };
  setState({
    sessions: { s3: {
      id: 's3', state: 'idle', provider: 'openai', cwd: '/z', subagents: {}, messages: [],
      attentionNamespace: 'server-a:1', serverInstance: 'server-a',
    } },
    activeSession: 's3', isMobile: true,
  });

  try {
    syncConnections(['s3']);
    const oldSocket = TestWebSocket.instances[0];
    oldSocket.onmessage({ data: JSON.stringify({
      type: 'init', data: {
        messages: [], subagents: [], server_instance: 'server-a', attention_namespace: 'server-a:1', last_seq: 4,
      },
    }) });
    reads.length = 0;

    apiResponse = [{
      id: 's3', title: 'S3', state: 'idle', provider: 'openai', cwd: '/z',
      server_instance: 'server-a', attention_namespace: 'server-a:2', unseen: false, unseen_seq: 0,
    }];
    await loadSessions();
    oldSocket.onmessage({ data: JSON.stringify({
      type: 'permission_request', seq: 5, data: { id: 'old', tool_name: 'Bash', args: {} },
    }) });
    await Promise.resolve();

    expect(store.get().sessions.s3).toMatchObject({
      attentionNamespace: 'server-a:2', unseen: false, unseenSeq: 0, ackedThroughSeq: 0,
      state: 'idle', pendingPerm: null,
    });
    expect(reads).toEqual([]);
  } finally {
    syncConnections([]);
    globalThis.WebSocket = originalWebSocket;
    if (originalLocation === undefined) delete globalThis.location;
    else globalThis.location = originalLocation;
    setState({ isMobile: false });
  }
});

test('a newer socket init adopts its incarnation before the roster catches up', () => {
  const originalWebSocket = globalThis.WebSocket;
  const originalLocation = globalThis.location;
  class TestWebSocket {
    constructor() { TestWebSocket.instances.push(this); }
    close() { this.closeCount = (this.closeCount || 0) + 1; this.onclose?.(); }
  }
  TestWebSocket.instances = [];
  globalThis.WebSocket = TestWebSocket;
  globalThis.location = { protocol: 'http:', host: 'localhost' };
  setState({
    sessions: { s3: {
      id: 's3', state: 'idle', provider: 'openai', cwd: '/z', subagents: {}, messages: [],
      attentionNamespace: 'server-a:1', serverInstance: 'server-a', unseen: true, unseenSeq: 9,
      ackedThroughSeq: 9, readCandidateSeq: 9,
    } },
    activeSession: null, isMobile: true,
  });

  try {
    syncConnections(['s3']);
    const socket = TestWebSocket.instances[0];
    socket.onmessage({ data: JSON.stringify({
      type: 'init', data: {
        messages: [], subagents: [], state: 'idle', server_instance: 'server-a',
        attention_namespace: 'server-a:2', last_seq: 4,
      },
    }) });

    expect(socket.closeCount || 0).toBe(0);
    expect(TestWebSocket.instances).toHaveLength(1);
    expect(store.get().sessions.s3).toMatchObject({
      attentionNamespace: 'server-a:2', unseen: false, unseenSeq: 0,
      ackedThroughSeq: 0, readCandidateSeq: 4,
    });
  } finally {
    syncConnections([]);
    globalThis.WebSocket = originalWebSocket;
    if (originalLocation === undefined) delete globalThis.location;
    else globalThis.location = originalLocation;
    setState({ isMobile: false });
  }
});

test('a delayed init from another process cannot replace the roster namespace', () => {
  const originalWebSocket = globalThis.WebSocket;
  const originalLocation = globalThis.location;
  class TestWebSocket {
    constructor() { TestWebSocket.instances.push(this); }
    close() { this.closeCount = (this.closeCount || 0) + 1; this.onclose?.(); }
  }
  TestWebSocket.instances = [];
  globalThis.WebSocket = TestWebSocket;
  globalThis.location = { protocol: 'http:', host: 'localhost' };
  setState({
    sessions: { s3: {
      id: 's3', state: 'idle', provider: 'openai', cwd: '/z', subagents: {}, messages: [],
      attentionNamespace: 'server-a:2', serverInstance: 'server-a', unseen: true, unseenSeq: 9,
      ackedThroughSeq: 5, readCandidateSeq: 5,
    } },
    activeSession: null, isMobile: true,
  });

  try {
    syncConnections(['s3']);
    const socket = TestWebSocket.instances[0];
    socket.onmessage({ data: JSON.stringify({
      type: 'init', data: {
        messages: [], subagents: [], state: 'idle', server_instance: 'server-b',
        attention_namespace: 'server-b:1', last_seq: 4,
      },
    }) });

    expect(socket.closeCount).toBe(1);
    expect(store.get().sessions.s3).toMatchObject({
      attentionNamespace: 'server-a:2', unseen: true, unseenSeq: 9,
      ackedThroughSeq: 5,
    });
  } finally {
    syncConnections([]);
    globalThis.WebSocket = originalWebSocket;
    if (originalLocation === undefined) delete globalThis.location;
    else globalThis.location = originalLocation;
    setState({ isMobile: false });
  }
});

test('adopting an identical attention namespace does not reset its cursor', () => {
  setState({ sessions: { s3: {
    id: 's3', attentionNamespace: 'server-a:2', unseen: true, unseenSeq: 9,
    ackedThroughSeq: 5, readCandidateSeq: 7,
  } } });

  adoptAttentionNamespace('s3', 'server-a:2');

  expect(store.get().sessions.s3).toMatchObject({
    attentionNamespace: 'server-a:2', unseen: true, unseenSeq: 9,
    ackedThroughSeq: 5, readCandidateSeq: 7,
  });
});

test('an init without a valid, matching attention namespace is neither adopted nor acknowledged', async () => {
  const originalWebSocket = globalThis.WebSocket;
  const originalLocation = globalThis.location;
  const reads = [];
  class TestWebSocket {
    constructor() { TestWebSocket.instances.push(this); }
    close() { this.closeCount = (this.closeCount || 0) + 1; this.onclose?.(); }
  }
  TestWebSocket.instances = [];
  globalThis.WebSocket = TestWebSocket;
  globalThis.location = { protocol: 'http:', host: 'localhost' };
  globalThis.fetch = (path) => {
    if (String(path).includes('/read?')) reads.push(path);
    return Promise.resolve(new Response('', { status: 204 }));
  };
  setState({
    sessions: { s3: {
      id: 's3', state: 'idle', provider: 'openai', cwd: '/z', subagents: {}, messages: [],
      attentionNamespace: 'server-a:1', serverInstance: 'server-a', unseen: true, unseenSeq: 9,
    } },
    activeSession: 's3', isMobile: true,
  });

  try {
    for (const [attention_namespace, server_instance] of [
      [undefined, 'server-a'], ['', 'server-a'], ['server-a:not-a-number', 'server-a'], ['server-b:1', 'server-a'],
    ]) {
      syncConnections([]);
      syncConnections(['s3']);
      const socket = TestWebSocket.instances.at(-1);
      socket.onmessage({ data: JSON.stringify({
        type: 'init', data: { messages: [], subagents: [], attention_namespace, server_instance, last_seq: 42 },
      }) });
      expect(socket.closeCount).toBe(1);
      expect(store.get().sessions.s3.attentionNamespace).toBe('server-a:1');
    }
    await Promise.resolve();
    expect(reads).toEqual([]);
  } finally {
    syncConnections([]);
    globalThis.WebSocket = originalWebSocket;
    if (originalLocation === undefined) delete globalThis.location;
    else globalThis.location = originalLocation;
    setState({ isMobile: false });
  }
});

test('loadSessions adopts the server state for a visible-but-saved session (just resumed)', async () => {
  // Regression: tapping a saved session makes it visible (activeSession) while
  // still 'saved'. resumeSession POSTs /resume (server flips it to idle) then
  // polls. A saved session has NO WS socket, so the poll must own its state —
  // otherwise wsOwns kept 'saved', leaving the dot grey and the stream empty
  // (no WS ever opens) until the app was reopened.
  setState({
    sessions: { s1: { id: 's1', state: 'saved', provider: 'anthropic', subagents: {}, messages: [] } },
    activeSession: 's1',
    isMobile: true,
  });
  apiResponse = [{ id: 's1', title: 'S1', state: 'idle', provider: 'anthropic', cwd: '/x' }];

  // resumeSession's poll makes the (now non-saved) session connectable, so
  // syncConnections opens a socket — stub location so openWs doesn't throw in
  // the jsdom-less test runner. There is no WebSocket either, so openWs falls
  // back to a delayed reconnect; drop that ownership before the stub goes away
  // or its timer outlives the test and dereferences a location that is gone.
  const savedLocation = globalThis.location;
  globalThis.location = { protocol: 'http:', host: 'localhost', search: '' };
  try {
    await loadSessions();
  } finally {
    syncConnections([]);
    if (savedLocation === undefined) delete globalThis.location;
    else globalThis.location = savedLocation;
    setState({ isMobile: false });
  }

  expect(store.get().sessions.s1.state).toBe('idle');
});

test('sendMessage mid-run records the image count on the optimistic steer chip', async () => {
  // A running session: the send becomes a steer, and the optimistic chip must
  // carry the number of attached images so the UI can badge it and warn on
  // pull-back/abort (base64 is not tracked locally, only the count).
  setState({ sessions: { s1: { id: 's1', state: 'running', subagents: {}, pendingSteers: null, messages: [] } } });
  apiResponse = { action: 'steer' };

  await sendMessage('s1', 'look at these', [
    { name: 'a.png', mime: 'image/png', data: 'AAAA', isImage: true },
    { name: 'b.png', mime: 'image/png', data: 'BBBB', isImage: true },
    { name: 'notes.txt', mime: 'text/plain', data: 'Q0M=', isImage: false },
  ]);

  const steers = store.get().sessions.s1.pendingSteers;
  expect(steers).toHaveLength(1);
  expect(steers[0].text).toBe('look at these');
  expect(steers[0].images).toBe(2);
  expect(steers[0].confirmed).toBe(true);
});

test('sendMessage mid-run without images omits the images field', async () => {
  setState({ sessions: { s1: { id: 's1', state: 'running', subagents: {}, pendingSteers: null, messages: [] } } });
  apiResponse = { action: 'steer' };

  await sendMessage('s1', 'just text', []);

  const steers = store.get().sessions.s1.pendingSteers;
  expect(steers).toHaveLength(1);
  expect(steers[0].images).toBeUndefined();
});

test('openPersistedSubagent restores newest-first transcripts to chronological order', async () => {
  setState({ sessions: { s1: { id: 's1', subagents: {} } } });
  apiResponse = {
    order: 'newest_first',
    task: 'inspect ordering',
    messages: [
      { id: 'newest-tool', role: 'tool', tool: 'bash', status: 'ok', target: '{"command":"go test"}' },
      { id: 'older-user', role: 'user', text: 'run the tests' },
    ],
  };

  await openPersistedSubagent('s1', 'job-1');

  const messages = store.get().sessions.s1.subagents['job-1'].messages;
  expect(messages[0]).toMatchObject({ role: 'user', _msg_id: 'older-user' });
  expect(messages[1]).toMatchObject({ _type: 'tool_start', tool_call_id: 'newest-tool' });
});

test('openPersistedSubagent reloads a terminal child instead of trusting its live cache', async () => {
  setState({ sessions: { s1: { id: 's1', subagents: {
    'job-1': { jobId: 'job-1', status: 'completed', messages: [{ role: 'assistant', content: [{ type: 'text', text: 'stale' }] }] },
  } } } });
  apiResponse = { task: 'complete transcript', status: 'completed', messages: [{ id: 'fresh', role: 'assistant', text: 'full transcript' }] };

  await openPersistedSubagent('s1', 'job-1');

  expect(store.get().sessions.s1.viewingSubagent).toBe('job-1');
  expect(store.get().sessions.s1.subagents['job-1'].messages[0]).toMatchObject({ _msg_id: 'fresh' });
});

test('loadSessions preserves the live per-run token tally across a poll', async () => {
  // A run finished with a token tally; the poll (which changes the title, e.g.
  // a fresh brief) must not drop the live-only counts.
  setState({
    sessions: {
      s1: {
        id: 's1', state: 'idle', subagents: {},
        runTokensUp: 41200, runTokensDown: 8700, runStartedAtMs: 123,
      },
    },
  });
  apiResponse = [{ id: 's1', title: 'A new title', state: 'idle', cwd: '/x' }];

  await loadSessions();

  const s1 = store.get().sessions.s1;
  expect(s1.title).toBe('A new title'); // the poll did replace the object
  expect(s1.runTokensUp).toBe(41200);
  expect(s1.runTokensDown).toBe(8700);
});

test('loadSessions preserves the authoritative cache summary across a poll', async () => {
  const cacheUsage = {
    available: true, ratio: 0.88, read: 8800, written: 700, streak: 0, alert: false,
  };
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, cacheUsage },
    },
  });
  apiResponse = [{ id: 's1', title: 'A new title', state: 'idle', cwd: '/x' }];

  await loadSessions();

  const s1 = store.get().sessions.s1;
  expect(s1.title).toBe('A new title');
  expect(s1.cacheUsage).toBe(cacheUsage);
});

test('sendMessage from idle resets the token tally to start the new run at zero', async () => {
  // The previous run's totals persist at idle; sending a new message begins a
  // fresh run and must zero the tally optimistically (the WS state_change reset
  // can't fire — this patch already made the session running).
  setState({
    sessions: {
      s1: {
        id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [],
        runTokensUp: 41200, runTokensDown: 8700,
      },
    },
  });
  apiResponse = { action: 'send' };

  await sendMessage('s1', 'next task', []);

  const s1 = store.get().sessions.s1;
  expect(s1.state).toBe('running');
  expect(s1.runTokensUp).toBe(0);
  expect(s1.runTokensDown).toBe(0);
});

test('sendMessage rejection does not overwrite a run that started while the POST was in flight', async () => {
  setState({
    sessions: {
      s1: {
        id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [], runEpoch: 4,
      },
    },
  });
  let resolveSend;
  globalThis.fetch = () => new Promise(resolve => { resolveSend = resolve; });

  const pending = sendMessage('s1', 'follow-up', []);
  handleWsStateChange('s1', { state: 'running' });
  resolveSend(new Response('rejected', { status: 409 }));

  await expect(pending).rejects.toThrow('409');
  const s1 = store.get().sessions.s1;
  expect(s1.state).toBe('running');
  expect(s1.runEpoch).toBe(5);
  expect(s1.messages).toHaveLength(0);
});

test('sendMessage rejection rolls back an invalid attachment while the session stays stopped', async () => {
  setState({
    sessions: {
      s1: {
        id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [],
        runTokensUp: 700, runTokensDown: 120,
      },
    },
  });
  globalThis.fetch = () => Promise.resolve(new Response('invalid attachment', { status: 400 }));

  await expect(sendMessage('s1', 'look', [
    { name: 'bad.png', mime: 'image/png', data: 'AAAA', isImage: true },
  ])).rejects.toThrow('400');

  const s1 = store.get().sessions.s1;
  expect(s1.state).toBe('idle');
  expect(s1.messages).toHaveLength(0);
  expect(s1.streamingText).toBeNull();
  expect(s1.thinkingText).toBeNull();
  expect(s1.runTokensUp).toBe(700);
  expect(s1.runTokensDown).toBe(120);
});

test('sendMessage replaces an accepted optimistic image with its durable descriptor', async () => {
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = {
    action: 'send',
    attachments: [{ id: 'att_x', mime: 'image/png', size: 123, name: 'a.png', url: '/api/sessions/s1/attachments/att_x' }],
  };

  await sendMessage('s1', 'look at this', [
    { name: 'a.png', mime: 'image/png', data: 'AAAA', isImage: true },
  ]);

  const content = store.get().sessions.s1.messages[0].content;
  expect(content[0]).toEqual({
    type: 'image', attachment_id: 'att_x', attachment_size: 123, mime_type: 'image/png', filename: 'a.png',
  });
  expect(content[0].data).toBeUndefined();
  expect(content[1]).toEqual({ type: 'text', text: 'look at this' });
});

test('sendMessage replaces an optimistic file chip with its durable document descriptor', async () => {
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = {
    action: 'send',
    attachments: [{ id: 'att_file', kind: 'file', mime: 'text/csv', size: 12, name: 'report.csv', url: '/api/sessions/s1/attachments/att_file' }],
  };

  await sendMessage('s1', 'review this', [
    { name: 'report.csv', mime: 'text/csv', data: 'YSxiCjEsMgo=', isImage: false },
  ]);

  expect(store.get().sessions.s1.messages[0].content[0]).toEqual({
    type: 'document', attachment_id: 'att_file', attachment_size: 12, mime_type: 'text/csv', filename: 'report.csv',
  });
});

test('sendMessage swaps mixed image and document attachments in their original order', async () => {
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = {
    action: 'send',
    attachments: [
      { id: 'att_image', kind: 'image', mime: 'image/png', size: 123, name: 'screen.png', url: '/api/sessions/s1/attachments/att_image' },
      { id: 'att_file', kind: 'file', mime: 'application/pdf', size: 456, name: 'report.pdf', url: '/api/sessions/s1/attachments/att_file' },
    ],
  };

  await sendMessage('s1', 'review both', [
    { name: 'screen.png', mime: 'image/png', data: 'AAAA', isImage: true },
    { name: 'report.pdf', mime: 'application/pdf', data: 'BBBB', isImage: false },
  ]);

  const content = store.get().sessions.s1.messages[0].content;
  expect(content).toEqual([
    { type: 'image', attachment_id: 'att_image', attachment_size: 123, mime_type: 'image/png', filename: 'screen.png' },
    { type: 'document', attachment_id: 'att_file', attachment_size: 456, mime_type: 'application/pdf', filename: 'report.pdf' },
    { type: 'text', text: 'review both' },
  ]);
  expect(content[0].data).toBeUndefined();
  expect(content[1].data).toBeUndefined();
});

test('sendMessage keeps an optimistic image inline when the response has no attachments', async () => {
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = { action: 'send' };

  await sendMessage('s1', 'look at this', [
    { name: 'a.png', mime: 'image/png', data: 'AAAA', isImage: true },
  ]);

  expect(store.get().sessions.s1.messages[0].content[0]).toEqual({
    type: 'image', data: 'AAAA', mime_type: 'image/png',
  });
});

test('sendMessage keeps a non-image optimistic echo as a file chip, never inline text', async () => {
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = { action: 'send' };

  await sendMessage('s1', 'look at this', [
    { name: 'notes.txt', mime: 'text/plain', data: 'aGVsbG8=', isImage: false },
  ]);

  expect(store.get().sessions.s1.messages[0].content[0]).toEqual({
    type: 'document', mime_type: 'text/plain', filename: 'notes.txt',
  });
});

test('sendMessage keeps optimistic images inline when the descriptor count does not match', async () => {
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  // Two images sent (both classified as image client-side) but the server only
  // stored one durably (e.g. the first failed magic-byte validation and became
  // text/disk). Positional pairing would mis-assign the descriptor, so the swap
  // must not run — the optimistic echo stays inline until a reload reconciles.
  apiResponse = {
    action: 'send',
    attachments: [{ id: 'att_y', mime: 'image/png', size: 9, name: 'b.png', url: '/api/sessions/s1/attachments/att_y' }],
  };

  await sendMessage('s1', 'two', [
    { name: 'a.svg', mime: 'image/svg+xml', data: 'AAAA', isImage: true },
    { name: 'b.png', mime: 'image/png', data: 'BBBB', isImage: true },
  ]);

  const content = store.get().sessions.s1.messages[0].content;
  expect(content[0]).toEqual({ type: 'image', data: 'AAAA', mime_type: 'image/svg+xml' });
  expect(content[1]).toEqual({ type: 'image', data: 'BBBB', mime_type: 'image/png' });
});

test('sendMessage keeps mixed optimistic attachments intact when the descriptor count is partial', async () => {
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = {
    action: 'send',
    attachments: [{ id: 'att_image', kind: 'image', mime: 'image/png', size: 123, name: 'screen.png', url: '/api/sessions/s1/attachments/att_image' }],
  };

  await sendMessage('s1', 'review both', [
    { name: 'screen.png', mime: 'image/png', data: 'AAAA', isImage: true },
    { name: 'report.pdf', mime: 'application/pdf', data: 'BBBB', isImage: false },
  ]);

  const content = store.get().sessions.s1.messages[0].content;
  expect(content[0]).toEqual({ type: 'image', data: 'AAAA', mime_type: 'image/png' });
  expect(content[1]).toEqual({ type: 'document', mime_type: 'application/pdf', filename: 'report.pdf' });
  expect(content[1].attachment_id).toBeUndefined();
  expect(content[2]).toEqual({ type: 'text', text: 'review both' });
});

test('sendMessage adopts the server-minted msg_id when the server re-minted ours', async () => {
  // The server refuses a msg_id that is malformed or already used in this
  // session's history and mints a fresh one. Without adopting it, the
  // authoritative user_message broadcast would not dedup against our optimistic
  // echo and the message would render twice.
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = { action: 'send', msg_id: 'server-minted-1' };

  await sendMessage('s1', 'hola', []);

  const messages = store.get().sessions.s1.messages;
  expect(messages.length).toBe(1);
  expect(messages[0]._msg_id).toBe('server-minted-1');
  expect(messages[0]._optimistic).toBe(false);
});

test('sendMessage drops its optimistic echo when the broadcast already landed under the effective id', async () => {
  // The user_message broadcast can beat the /send response. It inserted the
  // message under the effective ID, so our echo is now the duplicate.
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = { action: 'send', msg_id: 'server-minted-2' };
  const { updateSession } = await import('./store.js');

  const pending = sendMessage('s1', 'hola', []);
  // Simulate the broadcast arriving before the response resolves.
  const cur = store.get().sessions.s1;
  updateSession('s1', {
    messages: [...cur.messages, { role: 'user', _msg_id: 'server-minted-2', content: [{ type: 'text', text: 'hola' }] }],
  });
  await pending;

  const messages = store.get().sessions.s1.messages;
  expect(messages.length).toBe(1);
  expect(messages[0]._msg_id).toBe('server-minted-2');
});

test('sendMessage keeps its own msg_id when the server honored it', async () => {
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  let sentMsgId = null;
  apiResponse = { action: 'send' };
  await sendMessage('s1', 'hola', []);
  sentMsgId = store.get().sessions.s1.messages[0]._msg_id;
  expect(sentMsgId).toBeTruthy();
  expect(sentMsgId.startsWith('c-')).toBe(true);
  expect(store.get().sessions.s1.messages[0]._optimistic).toBe(false);
});

test('sendMessage turns its optimistic message into a chip when the server queued it', async () => {
  // Local state said idle, but a run (or a queued item) was there by the time
  // the server decided: the response says "steer". The optimistic message is
  // fiction — it must become the confirmed chip, not a phantom message that
  // disappears on reload.
  setState({
    sessions: {
      s1: {
        id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [],
        runTokensUp: 700, runTokensDown: 120, runStartedAtMs: 555,
      },
    },
  });
  apiResponse = { action: 'steer', steer_id: 'srv-steer-1' };

  const action = await sendMessage('s1', 'hola', []);

  const s1 = store.get().sessions.s1;
  expect(action).toBe('steer');
  expect(s1.messages).toHaveLength(0);
  expect(s1.pendingSteers).toHaveLength(1);
  expect(s1.pendingSteers[0]).toMatchObject({ id: 'srv-steer-1', text: 'hola', confirmed: true });
  // The optimistic "fresh run" patch is undone for the start time, but the
  // tally is left at 0/0: a run we didn't know about is in flight and 700/120
  // belongs to an older, finished run.
  expect(s1.runTokensUp).toBe(0);
  expect(s1.runTokensDown).toBe(0);
  expect(s1.runStartedAtMs).toBe(555);
});

test('sendMessage drops the queued chip when the steer was already delivered before the response', async () => {
  // The Steered event can beat the /send response: it moved the message into
  // the transcript, which is the authoritative removal — do not resurrect it.
  setState({
    sessions: {
      s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = { action: 'steer', steer_id: 'srv-steer-2' };
  const { updateSession } = await import('./store.js');

  const pending = sendMessage('s1', 'hola', []);
  const cur = store.get().sessions.s1;
  updateSession('s1', {
    messages: [
      ...cur.messages,
      { role: 'user', _msg_id: 'm-1', _steer_id: 'srv-steer-2', content: [{ type: 'text', text: 'hola' }] },
    ],
  });
  await pending;

  const s1 = store.get().sessions.s1;
  expect(s1.pendingSteers).toBeNull();
  expect(s1.messages).toHaveLength(1);
  expect(s1.messages[0]._steer_id).toBe('srv-steer-2');
});

test('sendMessage turns its optimistic chip into a message when the server started a run', async () => {
  // Local state said running, but the run had ended: the response says "send".
  // The chip is fiction — show the message under the effective msg_id instead.
  setState({
    sessions: {
      s1: { id: 's1', state: 'running', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = { action: 'send', msg_id: 'srv-msg-3' };

  const action = await sendMessage('s1', 'hola', []);

  const s1 = store.get().sessions.s1;
  expect(action).toBe('send');
  expect(s1.pendingSteers).toBeNull();
  expect(s1.messages).toHaveLength(1);
  expect(s1.messages[0]).toMatchObject({ role: 'user', _msg_id: 'srv-msg-3' });
  expect(s1.messages[0].content).toEqual([{ type: 'text', text: 'hola' }]);
});

test('sendMessage drops the chip without doubling the message when the broadcast won the race', async () => {
  setState({
    sessions: {
      s1: { id: 's1', state: 'running', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = { action: 'send', msg_id: 'srv-msg-4' };
  const { updateSession } = await import('./store.js');

  const pending = sendMessage('s1', 'hola', []);
  updateSession('s1', {
    messages: [{ role: 'user', _msg_id: 'srv-msg-4', content: [{ type: 'text', text: 'hola' }] }],
  });
  await pending;

  const s1 = store.get().sessions.s1;
  expect(s1.pendingSteers).toBeNull();
  expect(s1.messages).toHaveLength(1);
  expect(s1.messages[0]._msg_id).toBe('srv-msg-4');
});

test('sendMessage adopts durable descriptors when the chip prediction lost to a run', async () => {
  // We predicted a chip (local state said running) but the server started a run
  // and stored the attachments. The adopted message must carry the durable
  // descriptors: rebuilding local blocks would render "not available on this
  // device", and the user_message broadcast dedups by msg_id so it never
  // repairs them.
  setState({
    sessions: {
      s1: { id: 's1', state: 'running', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = {
    action: 'send',
    msg_id: 'srv-msg-5',
    attachments: [
      { id: 'att_image', kind: 'image', mime: 'image/png', size: 123, name: 'screen.png', url: '/api/sessions/s1/attachments/att_image' },
      { id: 'att_file', kind: 'file', mime: 'application/pdf', size: 456, name: 'report.pdf', url: '/api/sessions/s1/attachments/att_file' },
    ],
  };

  await sendMessage('s1', 'review both', [
    { name: 'screen.png', mime: 'image/png', data: 'AAAA', isImage: true },
    { name: 'report.pdf', mime: 'application/pdf', data: 'BBBB', isImage: false },
  ]);

  const s1 = store.get().sessions.s1;
  expect(s1.pendingSteers).toBeNull();
  expect(s1.messages).toHaveLength(1);
  expect(s1.messages[0].content).toEqual([
    { type: 'image', attachment_id: 'att_image', attachment_size: 123, mime_type: 'image/png', filename: 'screen.png' },
    { type: 'document', attachment_id: 'att_file', attachment_size: 456, mime_type: 'application/pdf', filename: 'report.pdf' },
    { type: 'text', text: 'review both' },
  ]);
});

test('sendMessage keeps the adopted chip-to-message blocks local when the descriptor count is partial', async () => {
  setState({
    sessions: {
      s1: { id: 's1', state: 'running', subagents: {}, pendingSteers: null, messages: [] },
    },
  });
  apiResponse = {
    action: 'send',
    msg_id: 'srv-msg-6',
    attachments: [{ id: 'att_image', kind: 'image', mime: 'image/png', size: 123, name: 'screen.png', url: '/api/sessions/s1/attachments/att_image' }],
  };

  await sendMessage('s1', 'review both', [
    { name: 'screen.png', mime: 'image/png', data: 'AAAA', isImage: true },
    { name: 'report.pdf', mime: 'application/pdf', data: 'BBBB', isImage: false },
  ]);

  const content = store.get().sessions.s1.messages[0].content;
  expect(content[0]).toEqual({ type: 'image', data: 'AAAA', mime_type: 'image/png' });
  expect(content[1]).toEqual({ type: 'document', mime_type: 'application/pdf', filename: 'report.pdf' });
});

test('sendMessage does not overwrite a live token tally when the server queued the message', async () => {
  // We predicted a run and zeroed the tally; the server queued instead. Real
  // run_tokens for the run actually in flight landed while the POST was open:
  // they must survive untouched.
  setState({
    sessions: {
      s1: {
        id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [],
        runTokensUp: 700, runTokensDown: 120, runStartedAtMs: 555,
      },
    },
  });
  apiResponse = { action: 'steer', steer_id: 'srv-steer-3' };

  const pending = sendMessage('s1', 'hola', []);
  handleWsRunTokens('s1', { up: 1500, down: 300 });
  await pending;

  const s1 = store.get().sessions.s1;
  expect(s1.runTokensUp).toBe(1500);
  expect(s1.runTokensDown).toBe(300);
  expect(s1.pendingSteers).toHaveLength(1);
});

test('sendMessage does not restore the previous run when a new run started during the POST', async () => {
  // The new run's counters are still 0/0, exactly what our optimistic patch
  // left behind: comparing values cannot tell them apart, so the runStartedAtMs
  // restore must key off "a WS event wrote the per-run fields" instead.
  setState({
    sessions: {
      s1: {
        id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [],
        runTokensUp: 700, runTokensDown: 120, runStartedAtMs: 555,
      },
    },
  });
  apiResponse = { action: 'steer', steer_id: 'srv-steer-4' };

  const pending = sendMessage('s1', 'hola', []);
  handleWsStateChange('s1', { state: 'running' });
  await pending;

  const s1 = store.get().sessions.s1;
  expect(s1.runTokensUp).toBe(0);
  expect(s1.runTokensDown).toBe(0);
  expect(s1.runStartedAtMs).not.toBe(555);
  expect(s1.pendingSteers).toHaveLength(1);
});

test('sendMessage leaves the tally to the run in flight when the response beats its state_change', async () => {
  // Worst case: another client already started a run, our snapshot still says
  // idle, and the POST resolves BEFORE that run's state_change frame arrives —
  // so the epoch guard sees no change. Restoring 700/120 here would show the
  // previous run's totals, and the late state_change wouldn't reset them
  // (it sees us already "running"). The tally must stay 0/0 until run_tokens.
  setState({
    sessions: {
      s1: {
        id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [],
        runTokensUp: 700, runTokensDown: 120, runStartedAtMs: 555,
      },
    },
  });
  apiResponse = { action: 'steer', steer_id: 'srv-steer-5' };

  await sendMessage('s1', 'hola', []);

  let s1 = store.get().sessions.s1;
  expect(s1.runTokensUp).toBe(0);
  expect(s1.runTokensDown).toBe(0);

  // The delayed frames for the run that was already in flight.
  handleWsStateChange('s1', { state: 'running' });
  handleWsRunTokens('s1', { up: 2400, down: 610 });

  s1 = store.get().sessions.s1;
  expect(s1.runTokensUp).toBe(2400);
  expect(s1.runTokensDown).toBe(610);
  expect(s1.pendingSteers).toHaveLength(1);
});

test('openBashJob opens a live background job and closes any subagent view', () => {
  setState({
    sessions: {
      s1: {
        id: 's1', subagents: { 'bash-1': { jobId: 'bash-1', kind: 'bash', status: 'running', messages: [] } },
        viewingSubagent: 'sa-1',
      },
    },
  });

  openBashJob('s1', 'bash-1');

  const s1 = store.get().sessions.s1;
  expect(s1.viewingBashJob).toBe('bash-1');
  // Only one thing is being looked at: opening the job leaves the subagent.
  expect(s1.viewingSubagent).toBeNull();
});

test('openBashJob stores detailReturnView when opening from grid', () => {
  setState({
    sessions: {
      s1: {
        id: 's1',
        subagents: { 'bash-1': { jobId: 'bash-1', kind: 'bash', status: 'running', messages: [] } },
      },
    },
  });

  openBashJob('s1', 'bash-1', { returnView: 'grid' });

  const s1 = store.get().sessions.s1;
  expect(s1.viewingBashJob).toBe('bash-1');
  expect(s1.detailReturnView).toBe('grid');
});

test('openBashJob is a no-op for a job the store never had (no disk fallback)', () => {
  setState({ sessions: { s1: { id: 's1', subagents: {} } } });

  openBashJob('s1', 'bash-gone');

  expect(store.get().sessions.s1.viewingBashJob).toBeUndefined();
});

test('loadSessions preserves the open bash job view across a poll', async () => {
  setState({ sessions: { s1: { id: 's1', state: 'idle', subagents: {}, viewingBashJob: 'bash-1' } } });
  apiResponse = [{ id: 's1', title: 'S1', state: 'idle', cwd: '/x' }];

  await loadSessions();

  expect(store.get().sessions.s1.viewingBashJob).toBe('bash-1');
});

test('setState does not notify when every patched field is already the current value', () => {
  let n = 0;
  const unsub = store.subscribe(() => { n++; });
  setState({ activeSession: null, tileTree: null });
  expect(n).toBe(0);
  setState({ activeSession: 's1' });
  expect(n).toBe(1);
  unsub();
});

test('an unchanged roster poll does not replace session objects or notify', async () => {
  apiResponse = [{ id: 's1', title: 'S1', state: 'idle', provider: 'openai', cwd: '/x' }];
  await loadSessions();
  const sessions = store.get().sessions;
  const s1 = sessions.s1;
  let n = 0;
  const unsub = store.subscribe(() => { n++; });
  await loadSessions();
  unsub();
  expect(n).toBe(0);
  expect(store.get().sessions).toBe(sessions);
  expect(store.get().sessions.s1).toBe(s1);
});

test('loadUsage does not notify when the snapshot is unchanged', async () => {
  const snap = { plans: [{ used: 1, limit: 2 }] };
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify(snap), { status: 200 }));
  await loadUsage();
  let n = 0;
  const unsub = store.subscribe(() => { n++; });
  await loadUsage();
  unsub();
  expect(n).toBe(0);
});

test('desktop and mobile roster polls run every 15s with the inbox refresh', () => {
  const intervals = [];
  const orig = globalThis.setInterval;
  globalThis.setInterval = (fn, ms) => { intervals.push(ms); return 1; };
  try {
    setState({ isMobile: false });
    startPolling();
    setState({ isMobile: true });
    startPolling();
    expect(intervals).toEqual([15000, 15000]);
  } finally {
    globalThis.setInterval = orig;
    stopPolling();
    setState({ isMobile: false });
  }
});

test('a roster poll that lost the artifacts owner closes its drawer, and another owner is not switched', async () => {
  const { openArtifactsList, artifactsSlice } = await import('./artifacts.js');
  const { ARTIFACTS_CLOSED } = await import('./artifacts-model.js');
  setState({ artifacts: ARTIFACTS_CLOSED, sessions: {}, tileTree: null, activeSession: null });

  // Two conversations exist; the drawer is opened on the one that will be
  // deleted from another client.
  apiResponse = [
    { id: 'gone', title: 'deleted elsewhere', state: 'idle' },
    { id: 'kept', title: 'still here', state: 'saved' },
  ];
  await loadSessions();
  openArtifactsList('gone');
  await Promise.resolve();
  expect(artifactsSlice(store.get()).ownerSessionId).toBe('gone');

  // The authoritative roster no longer lists it. 'kept' is still there and is
  // NOT adopted as the new owner: the drawer closes instead of switching.
  apiResponse = [{ id: 'kept', title: 'still here', state: 'saved' }];
  await loadSessions();
  expect(artifactsSlice(store.get()).view).toBeNull();
  expect(artifactsSlice(store.get()).ownerSessionId).toBeNull();

  // A saved conversation that stays in the roster keeps its drawer open: it is
  // unloaded, not deleted, and the artifacts API still answers for it.
  openArtifactsList('kept');
  await Promise.resolve();
  await loadSessions();
  expect(artifactsSlice(store.get()).ownerSessionId).toBe('kept');
});

test('openPersistedSubagent restores the title the sidecar saved for the child', async () => {
  setState({ sessions: { s1: { id: 's1', subagents: {} } } });
  apiResponse = {
    task: '\n# Delivery review\n\nVerify the promised work.',
    title: 'Review Promised Delivery Work',
    status: 'completed',
    messages: [{ id: 'm1', role: 'assistant', text: 'done' }],
  };

  await openPersistedSubagent('s1', 'job-1');

  expect(store.get().sessions.s1.subagents['job-1'].title).toBe('Review Promised Delivery Work');
});

test('openPersistedSubagent keeps a known title when an older server omits it', async () => {
  setState({ sessions: { s1: { id: 's1', subagents: {
    'job-1': { jobId: 'job-1', status: 'completed', title: 'Review Promised Delivery Work', messages: [] },
  } } } });
  apiResponse = { task: 'inspect', status: 'completed', messages: [] };

  await openPersistedSubagent('s1', 'job-1');

  expect(store.get().sessions.s1.subagents['job-1'].title).toBe('Review Promised Delivery Work');
});

// ── Stop from the live bar ─────────────────────────────────────────────────
// Stop moved out of the composer, so the recall of the queue it used to do in
// place now travels through composerDrops: the bar has no path to the
// textarea. Only the steers the server confirms it discarded come back — a
// steer that crossed the delivery boundary just before the abort must not be
// resent.

test('stopRun restores only the discarded steers, as a focused composer drop', async () => {
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({ discarded_steer_ids: ['q2'] }), { status: 200 }));
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    { id: 'q1', text: 'already delivered' },
    { id: 'q2', text: 'still queued', images: 1 },
  ] } } });

  await stopRun('s1');

  const drop = store.get().composerDrops.s1;
  expect(drop).toMatchObject({ text: 'still queued', focus: true });
  expect(store.get().sessions.s1.pendingSteers).toEqual([{ id: 'q1', text: 'already delivered' }]);
  expect(getToasts().some((t) => t.title === 'Queued images dropped')).toBe(true);
});

const FENCE_ERROR_DETAIL = "Answers given before it are held until moa can save this. If it persists, check the server's disk.";

test('stopRun tells the user when the stop could not be saved, and still restores the discards', async () => {
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({
    discarded_steer_ids: ['q2'],
    fence_error: 'answers accepted before Stop were not saved as stopped',
  }), { status: 200 }));
  setState({ composerDrops: {}, sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q2', text: 'still queued' }] } } });

  await stopRun('s1');

  // The title is one truncated line: it names the failure, the detail (which
  // wraps) gives the next step. Stop itself cannot be retried once it stopped.
  expect(getToasts().filter((t) => t.type === 'error').map((t) => [t.title, t.detail])).toEqual([
    ['Stop not fully saved', FENCE_ERROR_DETAIL],
  ]);
  expect(store.get().composerDrops.s1).toMatchObject({ text: 'still queued' });
});

test('stopRun with nothing discarded leaves the composer alone', async () => {
  setState({ composerDrops: {} });
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'delivered' }] } } });

  await stopRun('s1');

  expect(store.get().composerDrops.s1).toBeUndefined();
  expect(store.get().sessions.s1.pendingSteers).toEqual([{ id: 'q1', text: 'delivered' }]);
});

function stopReply(ids, steers, stopId) {
  return new Response(JSON.stringify({ discarded_steer_ids: ids, ...(steers ? { discarded_steers: steers } : {}), ...(stopId ? { stop_id: stopId } : {}) }), { status: 200 });
}

// opIdsOf returns the stop_id/recall_id each request carried, in call order.
function opIdsOf(calls) {
  return calls.map((opts) => {
    const body = opts?.body ? JSON.parse(opts.body) : {};
    return body.stop_id || body.recall_id;
  });
}

test('stopRun sends a stop_id and restores a steer queued after its snapshot once, when its broadcast comes first', async () => {
  setState({ composerDrops: {} });
  const calls = [];
  let resolveStop;
  globalThis.fetch = (_, opts) => { calls.push(opts); return new Promise((resolve) => { resolveStop = resolve; }); };
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'first', confirmed: true }] } } });

  const stopping = stopRun('s1');
  const [stopId] = opIdsOf(calls);
  expect(stopId).toMatch(/^stop-/);
  updateSession('s1', { pendingSteers: [
    { id: 'q1', text: 'first', confirmed: true },
    { id: 'q2', text: 'second from another tab', confirmed: true },
  ] });
  handleWsSteersCanceled('s1', ['q1', 'q2'], stopId);
  resolveStop(stopReply(['q1', 'q2'], [{ id: 'q1', text: 'first' }, { id: 'q2', text: 'second from another tab' }], stopId));
  await stopping;

  expect(store.get().composerDrops.s1?.text).toBe('first\nsecond from another tab');
  expect(store.get().sessions.s1.pendingSteers).toBeNull();
});

test('stopRun restores a discarded steer this client never saw, from the server reply', async () => {
  setState({ composerDrops: {} });
  globalThis.fetch = () => Promise.resolve(stopReply(['q1', 'q2'], [{ id: 'q1', text: 'first' }, { id: 'q2', text: 'not yet announced here' }]));
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'first' }] } } });

  await stopRun('s1');

  expect(store.get().composerDrops.s1?.text).toBe('first\nnot yet announced here');
});

test('the broadcast of our Stop restores in the server queue order, not the local chip order', async () => {
  setState({ composerDrops: {} });
  const calls = [];
  let resolveStop;
  globalThis.fetch = (_, opts) => { calls.push(opts); return new Promise((resolve) => { resolveStop = resolve; }); };
  // The local chip was drawn first, but the server admitted the other tab's
  // command before it.
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    { id: 'c-local', text: 'local message', confirmed: true },
    { id: 'other-cmd', text: '/compact', command: true },
  ] } } });

  const stopping = stopRun('s1');
  const [stopId] = opIdsOf(calls);
  handleWsSteersCanceled('s1', ['other-cmd', 'c-local'], stopId);
  expect(store.get().composerDrops.s1?.text).toBe('/compact\nlocal message');
  resolveStop(stopReply(['other-cmd', 'c-local'], [{ id: 'other-cmd', text: '/compact', command: true }, { id: 'c-local', text: 'local message' }], stopId));
  await stopping;

  expect(store.get().composerDrops.s1?.text).toBe('/compact\nlocal message');
});

test('a Stop whose reply is lost after its broadcast still restores, never a task notice', async () => {
  setState({ composerDrops: {} });
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    { id: 'q1', text: 'preserve this text', confirmed: true },
    { id: 'n1', text: 'task notice', non_recallable: true },
  ] } } });
  globalThis.fetch = (_, opts) => {
    handleWsSteersCanceled('s1', ['q1', 'n1'], JSON.parse(opts.body).stop_id);
    return Promise.reject(new TypeError('network lost after the server stopped'));
  };

  await expect(stopRun('s1')).rejects.toThrow('Couldn’t reach moa. Try again.');

  expect(store.get().composerDrops.s1?.text).toBe('preserve this text');
});

test('a Stop whose reply is lost before its broadcast restores when the broadcast arrives', async () => {
  setState({ composerDrops: {} });
  const calls = [];
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'first', confirmed: true }] } } });
  globalThis.fetch = (_, opts) => { calls.push(opts); return Promise.reject(new TypeError('network lost')); };

  await expect(stopRun('s1')).rejects.toThrow('Couldn’t reach moa. Try again.');
  expect(store.get().composerDrops.s1).toBeUndefined();
  handleWsSteersCanceled('s1', ['q1'], opIdsOf(calls)[0]);

  expect(store.get().composerDrops.s1?.text).toBe('first');
  expect(store.get().sessions.s1.pendingSteers).toBeNull();
});

test('an empty discard of someone else does not cost our lost Stop its later discard', async () => {
  setState({ composerDrops: {} });
  const calls = [];
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'first', confirmed: true }] } } });
  globalThis.fetch = (_, opts) => { calls.push(opts); return Promise.reject(new TypeError('network lost')); };

  await expect(stopRun('s1')).rejects.toThrow('Couldn’t reach moa. Try again.');
  handleWsSteersCanceled('s1', [], 'recall-from-another-tab');
  handleWsSteersCanceled('s1', [], undefined);
  handleWsSteersCanceled('s1', ['q1'], opIdsOf(calls)[0]);

  expect(store.get().composerDrops.s1?.text).toBe('first');
});

test('a lost Stop never restores another client\'s discard, in this run or a later one', async () => {
  setState({ composerDrops: {} });
  const calls = [];
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [] } } });
  globalThis.fetch = (_, opts) => { calls.push(opts); return Promise.reject(new TypeError('network lost before the server')); };

  await expect(stopRun('s1')).rejects.toThrow('Couldn’t reach moa. Try again.');
  // Run B: another tab recalls a new steer.
  updateSession('s1', { pendingSteers: [{ id: 'q-b', text: 'Another client owns this recall' }] });
  handleWsSteersCanceled('s1', ['q-b'], 'recall-from-another-tab');

  expect(store.get().composerDrops.s1).toBeUndefined();
  expect(store.get().sessions.s1.pendingSteers).toBeNull();
});

test('a Stop already restored by its broadcast and then failing does not adopt later discards', async () => {
  setState({ composerDrops: {} });
  let stopId;
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'mine' }] } } });
  globalThis.fetch = (_, opts) => {
    stopId = JSON.parse(opts.body).stop_id;
    handleWsSteersCanceled('s1', ['q1'], stopId);
    return Promise.reject(new TypeError('network lost'));
  };

  await expect(stopRun('s1')).rejects.toThrow('Couldn’t reach moa. Try again.');
  consumeComposerDrop('s1');
  updateSession('s1', { pendingSteers: [{ id: 'q2', text: 'someone else' }] });
  handleWsSteersCanceled('s1', ['q2']);

  expect(store.get().composerDrops.s1).toBeUndefined();
});

test('two Stops in one run restore the single discard once, even when the second is rejected', async () => {
  setState({ composerDrops: {} });
  const resolves = [];
  const calls = [];
  globalThis.fetch = (_, opts) => { calls.push(opts); return new Promise((resolve) => resolves.push(resolve)); };
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'first', confirmed: true }] } } });

  const first = stopRun('s1');
  const second = stopRun('s1');
  const [firstId] = opIdsOf(calls);
  handleWsSteersCanceled('s1', ['q1'], firstId);
  resolves[0](stopReply(['q1'], [{ id: 'q1', text: 'first' }], firstId));
  await first;
  expect(store.get().composerDrops.s1?.text).toBe('first');
  consumeComposerDrop('s1');
  resolves[1](new Response('session is not running', { status: 400 }));
  await expect(second).rejects.toThrow('400');

  expect(store.get().composerDrops.s1).toBeUndefined();
});

test('two Stops with different discards append to an unconsumed drop instead of replacing it', async () => {
  setState({ composerDrops: {} });
  const resolves = [];
  globalThis.fetch = () => new Promise((resolve) => resolves.push(resolve));
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'first' }] } } });

  const first = stopRun('s1');
  updateSession('s1', { pendingSteers: [{ id: 'q1', text: 'first' }, { id: 'q2', text: 'second' }] });
  const second = stopRun('s1');
  resolves[0](stopReply(['q1'], [{ id: 'q1', text: 'first' }]));
  await first;
  resolves[1](stopReply(['q2'], [{ id: 'q2', text: 'second' }]));
  await second;

  expect(store.get().composerDrops.s1?.text).toBe('first\nsecond');
});

test('a broadcast without one of our operation IDs only removes chips', async () => {
  setState({ composerDrops: {} });
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'someone else stopped' }] } } });

  handleWsSteersCanceled('s1', ['q1']);
  handleWsSteersCanceled('s1', ['q1'], 'stop-not-ours');

  expect(store.get().composerDrops.s1).toBeUndefined();
  expect(store.get().sessions.s1.pendingSteers).toBeNull();
});

test('a Stop the server rejected does not restore a broadcast that reuses nothing of it', async () => {
  setState({ composerDrops: {} });
  const calls = [];
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'another tab recalls this' }] } } });
  globalThis.fetch = (_, opts) => { calls.push(opts); return Promise.resolve(new Response('session is not running', { status: 400 })); };

  await expect(stopRun('s1')).rejects.toThrow('400');
  handleWsSteersCanceled('s1', ['q1'], 'recall-from-another-tab');

  expect(store.get().composerDrops.s1).toBeUndefined();
});

test('a failed Stop with no discard announced restores nothing', async () => {
  setState({ composerDrops: {} });
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'still queued' }] } } });
  globalThis.fetch = () => Promise.reject(new TypeError('offline'));

  await expect(stopRun('s1')).rejects.toThrow('Couldn’t reach moa. Try again.');

  expect(store.get().composerDrops.s1).toBeUndefined();
  expect(store.get().sessions.s1.pendingSteers).toEqual([{ id: 'q1', text: 'still queued' }]);
});

test('a server without stop_id still gets its Stop restored from the reply', async () => {
  setState({ composerDrops: {} });
  let resolveStop;
  globalThis.fetch = () => new Promise((resolve) => { resolveStop = resolve; });
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'q1', text: 'first' }] } } });

  const stopping = stopRun('s1');
  handleWsSteersCanceled('s1', ['q1']);
  resolveStop(stopReply(['q1'], [{ id: 'q1', text: 'first' }]));
  await stopping;

  expect(store.get().composerDrops.s1?.text).toBe('first');
});

test('recallQueuedSteers gives the whole queue back to the composer, in order', async () => {
  setState({ composerDrops: {} });
  const calls = [];
  globalThis.fetch = (path, opts) => {
    calls.push({ path, method: opts?.method });
    return Promise.resolve(new Response(JSON.stringify({
      discarded_steer_ids: ['recall-a1', 'recall-a2', 'recall-a3'],
      discarded_steers: [
        { id: 'recall-a1', text: 'first' },
        { id: 'recall-a2', text: '/model opus', command: '/model opus' },
        { id: 'recall-a3', text: 'third', images: 2 },
      ],
    }), { status: 200 }));
  };
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    { id: 'recall-a1', text: 'first' },
    { id: 'recall-a2', text: '/model opus', command: true },
    { id: 'recall-a3', text: 'third', images: 2 },
  ] } } });

  expect(recallQueuedSteers('s1')).toBe(true);

  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(store.get().composerDrops.s1).toMatchObject({
    text: 'first\n/model opus\nthird', focus: true,
  });
  expect(calls).toEqual([{ path: '/api/sessions/s1/steers/cancel', method: 'POST' }]);
  // Queued images cannot come back; they are reported instead of being lost in
  // silence.
  expect(getToasts().some((t) => t.title === 'Queued images dropped')).toBe(true);
});

test('a failed recall leaves the queue as chips and asks to try again', async () => {
  setState({ composerDrops: {} });
  globalThis.fetch = () => Promise.resolve(new Response('boom', { status: 500 }));
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    { id: 'n1', text: 'Task #1 done', non_recallable: true, confirmed: true },
    { id: 'q1', text: 'mine' },
  ] } } });

  expect(recallQueuedSteers('s1')).toBe(true);
  await new Promise((resolve) => setTimeout(resolve, 0));

  expect(store.get().composerDrops.s1).toBeUndefined();
  expect(store.get().sessions.s1.pendingSteers).toHaveLength(2);
  expect(getToasts().some((t) => t.title === "Couldn't recall — try again")).toBe(true);
});

test('a recall whose reply is lost restores from its own broadcast, never a task notice', async () => {
  setState({ composerDrops: {} });
  const calls = [];
  globalThis.fetch = (_, opts) => { calls.push(opts); return Promise.reject(new TypeError('network lost')); };
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    { id: 'n1', text: 'Task #1 done', non_recallable: true, confirmed: true },
    { id: 'q1', text: 'mine' },
  ] } } });

  expect(recallQueuedSteers('s1')).toBe(true);
  await new Promise((resolve) => setTimeout(resolve, 0));
  const [recallId] = opIdsOf(calls);
  expect(recallId).toMatch(/^recall-/);
  handleWsSteersCanceled('s1', ['n1', 'q1'], recallId);

  expect(store.get().composerDrops.s1?.text).toBe('mine');
});

test('a recall with only a task notice queued leaves the composer alone', async () => {
  setState({ composerDrops: {} });
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({ discarded_steer_ids: [], discarded_steers: [] }), { status: 200 }));
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    { id: 'n1', text: 'Task #1 done', non_recallable: true, confirmed: true },
  ] } } });

  recallQueuedSteers('s1');
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(store.get().composerDrops.s1).toBeUndefined();
});

test('recallQueuedSteers tells the user when the answers\' fence could not be saved, and still restores the queue', async () => {
  setState({ composerDrops: {} });
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({
    discarded_steer_ids: ['recall-f1'],
    discarded_steers: [{ id: 'recall-f1', text: 'first' }],
    fence_error: 'answers accepted before the recall were not saved',
  }), { status: 200 }));
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'recall-f1', text: 'first' }] } } });

  expect(recallQueuedSteers('s1')).toBe(true);

  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(store.get().composerDrops.s1).toMatchObject({ text: 'first', focus: true });
  expect(getToasts().filter((t) => t.type === 'error').map((t) => [t.title, t.detail])).toEqual([
    ['Recall not fully saved', FENCE_ERROR_DETAIL],
  ]);
});

test('recallQueuedSteers does nothing without a queue, and never twice at once', async () => {
  setState({ composerDrops: {} });
  let inflight;
  globalThis.fetch = () => new Promise((resolve) => { inflight = resolve; });
  setState({ sessions: { s1: { id: 's1', state: 'running' } } });
  expect(recallQueuedSteers('s1')).toBe(false);
  expect(store.get().composerDrops.s1).toBeUndefined();

  updateSession('s1', { pendingSteers: [{ id: 'q1', text: 'only one' }] });
  expect(recallQueuedSteers('s1')).toBe(true);
  // A second activation before the cancel settles (the marker pressed twice, or
  // the marker plus Alt+↑) would otherwise combine the same text again.
  expect(recallQueuedSteers('s1')).toBe(false);
  inflight(new Response(JSON.stringify({
    discarded_steer_ids: ['q1'],
    discarded_steers: [{ id: 'q1', text: 'only one' }],
  }), { status: 200 }));
  // HTTP and WebSocket are independent transports: the response can beat the
  // steers_canceled frame. Its IDs clear the recalled queue locally, so a
  // missing broadcast cannot leave a dead marker.
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(store.get().sessions.s1.pendingSteers).toBeNull();
  expect(recallQueuedSteers('s1')).toBe(false);

  // Once the old IDs have disappeared, a genuinely new queue is recallable.
  updateSession('s1', { pendingSteers: [{ id: 'q2', text: 'new queue' }] });
  expect(recallQueuedSteers('s1')).toBe(true);
  inflight(new Response(JSON.stringify({
    discarded_steer_ids: ['q2'],
    discarded_steers: [{ id: 'q2', text: 'new queue' }],
  }), { status: 200 }));
  await new Promise((resolve) => setTimeout(resolve, 0));
});

test('a failed cancel leaves the queue alone, reports the error, and restores the retry response', async () => {
  setState({ composerDrops: {} });
  let calls = 0;
  globalThis.fetch = () => {
    calls += 1;
    return Promise.resolve(calls === 1
      ? new Response('nope', { status: 500 })
      : new Response(JSON.stringify({ discarded_steer_ids: ['q1'], discarded_steers: [{ id: 'q1', text: 'keep me' }] }), { status: 200 }));
  };
  setState({ sessions: { s2: { id: 's2', state: 'running', pendingSteers: [{ id: 'q1', text: 'keep me' }] } } });

  recallQueuedSteers('s2');
  await new Promise((resolve) => setTimeout(resolve, 0));

  expect(store.get().composerDrops.s2).toBeUndefined();
  expect(store.get().sessions.s2.pendingSteers).toEqual([{ id: 'q1', text: 'keep me' }]);
  expect(getToasts().some((t) => t.title === "Couldn't recall — try again")).toBe(true);

  expect(recallQueuedSteers('s2')).toBe(true);
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(calls).toBe(2);
  expect(store.get().composerDrops.s2).toMatchObject({ text: 'keep me' });
  expect(store.get().sessions.s2.pendingSteers).toBeNull();
});

test('recallQueuedSteers restores a steer that arrived after the queue snapshot', async () => {
  setState({ composerDrops: {} });
  let resolveResponse;
  globalThis.fetch = () => new Promise((resolve) => { resolveResponse = resolve; });
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    { id: 'q1', text: 'read before cancel' },
  ] } } });

  expect(recallQueuedSteers('s1')).toBe(true);
  expect(store.get().composerDrops.s1).toBeUndefined();

  // q2 enters after the client read q1 but before its cancel reaches the bus.
  updateSession('s1', { pendingSteers: [
    { id: 'q1', text: 'read before cancel' },
    { id: 'q2', text: 'arrived in the gap' },
  ] });
  resolveResponse(new Response(JSON.stringify({
    discarded_steer_ids: ['q1', 'q2'],
    discarded_steers: [
      { id: 'q1', text: 'read before cancel' },
      { id: 'q2', text: 'arrived in the gap' },
    ],
  }), { status: 200 }));
  await new Promise((resolve) => setTimeout(resolve, 0));

  expect(store.get().composerDrops.s1).toMatchObject({
    text: 'read before cancel\narrived in the gap', focus: true,
  });
  expect(store.get().sessions.s1.pendingSteers).toBeNull();
});

// --- Rewind of your own message: back to just before it, into the composer ---

const rewindMsg = { text: 'secret one', attachments: [{ type: 'image', attachment_id: 'att-1', filename: 'shot.png', mime_type: 'image/png' }] };

function rewindFetch({ branchStatus = 200, message = rewindMsg, blobStatus = 200 } = {}) {
  const calls = [];
  globalThis.fetch = (path, opts) => {
    calls.push({ path, body: opts?.body ? JSON.parse(opts.body) : null });
    if (String(path).endsWith('/branch')) {
      return Promise.resolve(branchStatus === 200
        ? new Response(JSON.stringify({ ok: true, message }), { status: 200 })
        : new Response('cannot branch while agent is busy (running)', { status: branchStatus }));
    }
    return Promise.resolve(new Response(new Blob(['img']), { status: blobStatus }));
  };
  return calls;
}

test('rewindToMessage in edit mode branches before the message and fills the composer', async () => {
  const { rewindToMessage } = await import('./session-actions.js');
  const { store: st } = await import('./store.js');
  setState({ composerDrops: {} });
  const calls = rewindFetch();
  await rewindToMessage('sess', 'u2', { edit: true });
  expect(calls[0].path).toBe('/api/sessions/sess/branch');
  expect(calls[0].body).toEqual({ entry_id: 'u2', before: true });
  const drop = st.get().composerDrops.sess;
  expect(drop.text).toBe('secret one');
  expect(drop.files.map((f) => f.name)).toEqual(['shot.png']);
});

test('a missing blob still returns the text and names what could not come back', async () => {
  const { rewindToMessage } = await import('./session-actions.js');
  const { store: st } = await import('./store.js');
  setState({ composerDrops: {} });
  rewindFetch({ blobStatus: 404 });
  await rewindToMessage('sess', 'u2', { edit: true });
  const drop = st.get().composerDrops.sess;
  expect(drop.text).toBe('secret one');
  expect(drop.files).toEqual([]);
  const toast = getToasts().find((t) => /could not come back|not restored/i.test(t.title + (t.detail || '')));
  expect(toast?.detail).toContain('shot.png');
});

test('a rejected rewind (busy) leaves the composer alone and says why', async () => {
  const { rewindToMessage } = await import('./session-actions.js');
  const { store: st } = await import('./store.js');
  setState({ composerDrops: {} });
  rewindFetch({ branchStatus: 400 });
  await rewindToMessage('sess', 'u2', { edit: true });
  expect(st.get().composerDrops.sess).toBeUndefined();
  expect(getToasts().some((t) => t.title === 'Could not rewind')).toBe(true);
});

test('rewindToMessage without edit keeps today\'s call exactly', async () => {
  const { rewindToMessage } = await import('./session-actions.js');
  const { store: st } = await import('./store.js');
  setState({ composerDrops: {} });
  const calls = rewindFetch();
  await rewindToMessage('sess', 'm1');
  expect(calls[0].body).toEqual({ entry_id: 'm1' });
  expect(st.get().composerDrops.sess).toBeUndefined();
});

test('files that live only on disk are reported as not coming back, never pasted', async () => {
  const { rewindToMessage } = await import('./session-actions.js');
  const { store: st } = await import('./store.js');
  setState({ composerDrops: {} });
  rewindFetch({ message: { text: 'please review', attachments: [], unavailable: ['shot.png'] } });
  await rewindToMessage('sess', 'u2', { edit: true });
  expect(st.get().composerDrops.sess.text).toBe('please review');
  const toast = getToasts().find((t) => /could not come back/i.test(t.title));
  expect(toast?.detail).toContain('shot.png');
});

// --- @owner / @session mentions -------------------------------------------

test('sendMessage lists the picked sessions only when there are some', async () => {
  const bodies = [];
  globalThis.fetch = (path, opts) => {
    bodies.push(JSON.parse(opts.body));
    return Promise.resolve(new Response(JSON.stringify({ action: 'send' }), { status: 200 }));
  };
  setState({ sessions: { s1: { id: 's1', state: 'idle', subagents: {}, pendingSteers: null, messages: [] } } });

  await sendMessage('s1', 'plain', []);
  expect(Object.keys(bodies[0]).sort()).toEqual(['attachments', 'msg_id', 'once', 'steer_id', 'text']);

  await sendMessage('s1', 'read @Fix', [], { sessionMentions: ['full-id-1'] });
  expect(bodies[1].session_mentions).toEqual(['full-id-1']);
});

test('a queued message keeps its text and the mention ids on the steer rail', async () => {
  const bodies = [];
  globalThis.fetch = (path, opts) => {
    bodies.push(JSON.parse(opts.body));
    return Promise.resolve(new Response(JSON.stringify({ action: 'steer' }), { status: 200 }));
  };
  setState({ sessions: { s1: { id: 's1', state: 'running', subagents: {}, pendingSteers: null, messages: [] } } });
  await sendMessage('s1', 'look at @Fix\n\n[Mentions · moa]\n@Fix = session/abc', [], { sessionMentions: ['abc'] });
  expect(bodies[0].text).toContain('[Mentions · moa]');
  expect(bodies[0].session_mentions).toEqual(['abc']);
});

test('a recalled queue comes back as the comment with its owners, never the raw block', async () => {
  setState({ composerDrops: {} });
  const queued = 'ask @Infra\n\n[Mentions · moa]\n@Infra = owner/o1 · project infra (/x/infra) · only the project\'s owner can send it tasks';
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({
    discarded_steer_ids: ['recall-m1'],
    discarded_steers: [{ id: 'recall-m1', text: queued }],
  }), { status: 200 }));
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: 'recall-m1', text: queued }] } } });

  recallQueuedSteers('s1');
  await new Promise((resolve) => setTimeout(resolve, 0));

  const drop = store.get().composerDrops.s1;
  expect(drop.text).toBe('ask @Infra');
  expect(drop.mentions.map((m) => [m.label, m.type, m.id])).toEqual([['Infra', 'owner', 'o1']]);
});

test('rewinding your message restores the comment and mentions, sessions only if the server vouches', async () => {
  setState({ composerDrops: {} });
  const sent = 'ask @Infra, read @Bench cache\n\n[Mentions · moa]\n@Infra = owner/o1 · project infra (/x/infra) · x\n@Bench cache = session/s9 · "Bench cache" · saved · read it with read_session session_id=s9';
  const { rewindBeforeMessage } = await import('./session-actions.js');
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({
    ok: true, message: { text: sent, attachments: [], session_mentions: ['s9'] },
  }), { status: 200 }));
  await rewindBeforeMessage('s1', 'entry');
  let drop = store.get().composerDrops.s1;
  expect(drop.text).toBe('ask @Infra, read @Bench cache');
  expect(drop.mentions.map((m) => m.id)).toEqual(['o1', 's9']);

  setState({ composerDrops: {} });
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({
    ok: true, message: { text: sent, attachments: [] },
  }), { status: 200 }));
  await rewindBeforeMessage('s1', 'entry');
  drop = store.get().composerDrops.s1;
  expect(drop.text).toBe('ask @Infra, read @Bench cache');
  expect(drop.mentions.map((m) => m.id)).toEqual(['o1']);
});

// --- quotes come back as rows, never as raw blocks ---------------------------

const quotedText = '<quote from="moa" at="10:14" id="a1" scope="selection">\npiece\n</quote>\n\nmy comment';
const quotedRow = { kind: 'selection', author: 'moa', time: '10:14', msgId: 'a1', text: 'piece' };

test('rewinding a message with quotes returns them as rows and the comment alone', async () => {
  setState({ composerDrops: {} });
  const { rewindBeforeMessage } = await import('./session-actions.js');
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({
    ok: true, message: { text: quotedText, attachments: [] },
  }), { status: 200 }));
  await rewindBeforeMessage('s1', 'entry');
  const drop = store.get().composerDrops.s1;
  expect(drop.text).toBe('my comment');
  expect(drop.quotes).toMatchObject([quotedRow]);
});

test('rewinding a message that is only quotes leaves no text', async () => {
  setState({ composerDrops: {} });
  const { rewindBeforeMessage } = await import('./session-actions.js');
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({
    ok: true, message: { text: '<quote from="moa" scope="message">\nwhole\n</quote>', attachments: [] },
  }), { status: 200 }));
  await rewindBeforeMessage('s1', 'entry');
  const drop = store.get().composerDrops.s1;
  expect(drop.text).toBe('');
  expect(drop.quotes).toHaveLength(1);
});

test('Bring back returns queued quotes as rows, with the quotes under the mentions block too', async () => {
  setState({ composerDrops: {} });
  const queued = `${quotedText}\n\n[Mentions · moa]\n@Infra = owner/o1 · project infra (/x/infra) · x`;
  const only = '<quote from="You" scope="message">\nmine\n</quote>';
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({
    discarded_steer_ids: ['recall-q1', 'recall-q2', 'recall-q3'],
    discarded_steers: [
      { id: 'recall-q1', text: quotedText },
      { id: 'recall-q2', text: only },
      { id: 'recall-q3', text: 'plain' },
    ],
  }), { status: 200 }));
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    { id: 'recall-q1', text: queued }, { id: 'recall-q2', text: only }, { id: 'recall-q3', text: 'plain' },
  ] } } });
  recallQueuedSteers('s1');
  await new Promise((resolve) => setTimeout(resolve, 0));
  const drop = store.get().composerDrops.s1;
  // No stray blank line for the message that was only a quote.
  expect(drop.text).toBe('my comment\nplain');
  expect(drop.quotes.map((x) => x.text)).toEqual(['piece', 'mine']);
});

test('a subagent box never gets quote rows: its text comes back as written', async () => {
  const { restoreDiscarded } = await import('./steer-restore.js');
  setState({ composerDrops: {} });
  restoreDiscarded('s1:subagent:j1', ['x1'], [{ id: 'x1', text: quotedText }]);
  const drop = store.get().composerDrops['s1:subagent:j1'];
  expect(drop.text).toBe(quotedText);
  expect(drop.quotes).toEqual([]);
});

// --- recalled queue keeps the session selection (server-vouched) ------------

const mentionedQueue = 'ask @Infra, read @Bench cache\n\n[Mentions · moa]\n@Infra = owner/o1 · project infra (/x/infra) · x\n@Bench cache = session/s9 · "Bench cache" · saved · read it with read_session session_id=s9';

async function recalledDrop(steer) {
  setState({ composerDrops: {} });
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({
    discarded_steer_ids: [steer.id], discarded_steers: [steer],
  }), { status: 200 }));
  setState({ sessions: { s1: { id: 's1', state: 'running', pendingSteers: [{ id: steer.id, text: steer.text }] } } });
  recallQueuedSteers('s1');
  await new Promise((resolve) => setTimeout(resolve, 0));
  return store.get().composerDrops.s1;
}

test('a recalled queue keeps the sessions the server vouches for, and resending lists them', async () => {
  const { sessionMentionIds } = await import('./util/mentions.js');
  const drop = await recalledDrop({ id: 'recall-m2', text: mentionedQueue, session_mentions: ['s9'] });
  expect(drop.text).toBe('ask @Infra, read @Bench cache');
  expect(drop.mentions.map((m) => m.id)).toEqual(['o1', 's9']);
  expect(sessionMentionIds(drop.text, drop.mentions)).toEqual(['s9']);
});

test('a recalled queue without server-vouched sessions never reactivates one from its text', async () => {
  const drop = await recalledDrop({ id: 'recall-m3', text: mentionedQueue });
  expect(drop.mentions.map((m) => m.id)).toEqual(['o1']);
});

test('a queued steer snapshot keeps its vouched sessions for a recall whose reply is lost', async () => {
  const { mergeSteers } = await import('./ws/init.js');
  const merged = mergeSteers([{ id: 'q1', text: 'x', session_mentions: ['s9'] }, { id: 'q2', text: 'y' }], []);
  expect(merged[0].session_mentions).toEqual(['s9']);
  expect(merged[1].session_mentions).toBeUndefined();
});

test('a queued message remembers its picked sessions on its chip', async () => {
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({ action: 'steer' }), { status: 200 }));
  setState({ sessions: { s1: { id: 's1', state: 'running', subagents: {}, pendingSteers: null, messages: [] } } });
  await sendMessage('s1', 'look at @Fix', [], { sessionMentions: ['abc'] });
  expect(store.get().sessions.s1.pendingSteers[0].session_mentions).toEqual(['abc']);
});

test('a send queued after a stale idle prediction keeps its own selection through a recall', async () => {
  const A = 'aaaaaaaaaaaaaaaaaaaaaaaa';
  const wire = `mira @Target\n\n[Mentions · moa]\n@Target = session/${A} · read it with read_session session_id=${A}`;
  const { sessionMentionIds } = await import('./util/mentions.js');
  __resetSteerRestoreForTests();
  setState({ sessions: { s1: { id: 's1', state: 'idle', messages: [], subagents: {}, pendingSteers: null } }, composerDrops: {} });
  let sent;
  globalThis.fetch = (url, opts) => {
    const body = JSON.parse(opts.body);
    if (url.endsWith('/send')) {
      sent = body;
      return Promise.resolve(new Response(JSON.stringify({ action: 'steer', steer_id: body.steer_id }), { status: 200 }));
    }
    handleWsSteersCanceled('s1', [sent.steer_id], body.stop_id);
    return Promise.resolve(new Response(JSON.stringify({ discarded_steer_ids: [sent.steer_id], discarded_steers: [{ id: sent.steer_id, text: wire, session_mentions: [A] }] }), { status: 200 }));
  };
  await sendMessage('s1', wire, [], { sessionMentions: [A] });
  expect(sent.session_mentions).toEqual([A]);
  await stopRun('s1');
  const d = store.get().composerDrops.s1;
  expect(sessionMentionIds(d.text, d.mentions)).toEqual([A]);
});

test('dismissAskUser posts to the dismiss route and drops the card; a 409 drops it too', async () => {
  const calls = [];
  for (const status of [204, 409]) {
    calls.length = 0;
    setState({ sessions: { s1: { id: 's1', pendingAsk: { id: 'q/1', async: true, questions: [] } } } });
    globalThis.fetch = (path, opts) => {
      calls.push({ path, opts });
      return Promise.resolve(new Response(status === 204 ? null : 'closed', { status }));
    };
    await dismissAskUser('s1', 'q/1');
    expect(calls[0].path).toBe('/api/sessions/s1/questions/q%2F1/dismiss');
    expect(calls[0].opts.method).toBe('POST');
    expect(calls[0].opts.body).toBe('{}');
    expect(store.get().sessions.s1.pendingAsk).toBeNull();
  }
});

test('dismissAskUser keeps the card when the request fails', async () => {
  setState({ sessions: { s1: { id: 's1', pendingAsk: { id: 'q1', async: true, questions: [] } } } });
  globalThis.fetch = () => Promise.resolve(new Response('boom', { status: 500 }));
  await expect(dismissAskUser('s1', 'q1')).rejects.toThrow();
  expect(store.get().sessions.s1.pendingAsk?.id).toBe('q1');
});

// ── Redirect now ──────────────────────────────────────────────────────────
// A message only queues by default; `redirect` is the explicit gesture, and
// redirectQueuedSteers marks the WHOLE queue (no per-message management).
const redirectSession = (pendingSteers) => setState({
  sessions: { s1: { id: 's1', state: 'running', subagents: {}, pendingSteers, messages: [] } },
});
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

test('a plain send carries no redirect; a redirected one sends it and its chip says so', async () => {
  const bodies = [];
  globalThis.fetch = (path, opts) => {
    bodies.push(JSON.parse(opts.body));
    return Promise.resolve(new Response(JSON.stringify({ action: 'steer' }), { status: 200 }));
  };
  redirectSession(null);
  await sendMessage('s1', 'plain', []);
  await sendMessage('s1', 'urgent', [], { redirect: true });
  expect('redirect' in bodies[0]).toBe(false);
  expect(bodies[1].redirect).toBe(true);
  const [plain, urgent] = store.get().sessions.s1.pendingSteers;
  expect(plain.redirect).toBeUndefined();
  expect(urgent.redirect).toBe(true);
});

test('redirectQueuedSteers marks the whole queue at once, skips commands and notices, and keeps the server\'s answer', async () => {
  const calls = [];
  let reply;
  globalThis.fetch = (path, opts) => {
    calls.push({ path, method: opts.method, body: opts.body });
    return new Promise((resolve) => { reply = () => resolve(new Response(JSON.stringify({ redirected_steer_ids: ['a', 'b'] }), { status: 200 })); });
  };
  redirectSession([
    { id: 'a', text: 'one', confirmed: true },
    { id: 'c', text: '/model opus', command: true, confirmed: true },
    { id: 'n', text: 'notice', non_recallable: true, confirmed: true },
    { id: 'b', text: 'two', confirmed: true },
  ]);
  expect(redirectQueuedSteers('s1')).toBe(true);
  // Optimistic: marked before the reply, and only the instructions.
  expect(store.get().sessions.s1.pendingSteers.map((s) => !!s.redirect)).toEqual([true, false, false, true]);
  expect(calls[0].path).toBe('/api/sessions/s1/steers/redirect');
  expect(calls[0].method).toBe('POST');
  // A second tap while the first is in flight does not post again.
  expect(redirectQueuedSteers('s1')).toBe(false);
  reply();
  await settle();
  expect(calls).toHaveLength(1);
  expect(store.get().sessions.s1.pendingSteers.map((s) => !!s.redirect)).toEqual([true, false, false, true]);
});

test('a refused redirect rolls the mark back and says so', async () => {
  globalThis.fetch = () => Promise.resolve(new Response('nope', { status: 500 }));
  redirectSession([{ id: 'a', text: 'one', confirmed: true }]);
  const quiet = console.error;
  console.error = () => {};
  try {
    expect(redirectQueuedSteers('s1')).toBe(true);
    await settle();
  } finally { console.error = quiet; }
  expect(store.get().sessions.s1.pendingSteers[0].redirect).toBeUndefined();
  expect(getToasts().some((t) => t.title === "Couldn't redirect — try again")).toBe(true);
});

test('a message the server did not mark goes back to plain', async () => {
  globalThis.fetch = () => Promise.resolve(new Response(JSON.stringify({ redirected_steer_ids: ['a', 'z'] }), { status: 200 }));
  redirectSession([
    { id: 'a', text: 'one', confirmed: true },
    { id: 'late', text: 'arrived after the click', confirmed: true },
  ]);
  expect(redirectQueuedSteers('s1')).toBe(true);
  await settle();
  const queue = store.get().sessions.s1.pendingSteers;
  expect(queue.map((s) => !!s.redirect)).toEqual([true, false]);
});

test('with nothing to redirect it does not call the server', () => {
  let called = false;
  globalThis.fetch = () => { called = true; return Promise.resolve(new Response('{}', { status: 200 })); };
  redirectSession([{ id: 'c', text: '/model opus', command: true }, { id: 'a', text: 'one', redirect: true }]);
  expect(redirectQueuedSteers('s1')).toBe(false);
  redirectSession(null);
  expect(redirectQueuedSteers('s1')).toBe(false);
  expect(called).toBe(false);
});

test('steers_redirected marks those messages on every client, ignoring ones already gone', () => {
  redirectSession([{ id: 'a', text: 'one' }, { id: 'b', text: 'two' }]);
  handleWsSteersRedirected('s1', ['a', 'gone']);
  expect(store.get().sessions.s1.pendingSteers.map((s) => !!s.redirect)).toEqual([true, false]);
  const same = store.get().sessions.s1.pendingSteers;
  handleWsSteersRedirected('s1', ['a']);
  expect(store.get().sessions.s1.pendingSteers).toBe(same); // nothing changed, nothing re-rendered
});

test('a snapshot restores the redirect mark of a queued message', async () => {
  const { mergeSteers } = await import('./ws/init.js');
  const merged = mergeSteers([{ id: 'q1', text: 'x', redirect: true }, { id: 'q2', text: 'y' }], []);
  expect(merged[0].redirect).toBe(true);
  expect('redirect' in merged[1]).toBe(false);
});

test('owner roster replaces the pending batch and omission clears it', async () => {
  const owner = { id: 'os', state: 'idle', kind: 'owner' };
  const first = { count: 1, due_at: 60000 };
  apiResponse = [{ ...owner, pending_reports: first }];
  await loadSessions();
  const read = () => store.get().sessions.os.pendingReports;
  const batch = read();
  expect(batch).toEqual(first);
  await loadSessions();
  expect(read()).toBe(batch);
  apiResponse = [{ ...owner, pending_reports: { ...first, count: 2 } }];
  await loadSessions();
  expect(read()).toEqual({ count: 2, due_at: 60000 });
  apiResponse = [owner];
  await loadSessions();
  expect(read()).toBeNull();
});

// ── Incoming items in the queue (decisions/la-cola-no-se-gestiona.md, 14/12) ──
// Webhooks, scheduled runs, other owners' messages and reports are not the
// owner's text: neither Bring back nor Stop may put them in the composer.

const incomingSteer = (id, label) => ({ id, text: label, label, system: true, non_recallable: true, confirmed: true });

test('Bring back with only incoming items queued does nothing and calls nobody', () => {
  let calls = 0;
  globalThis.fetch = () => { calls++; return Promise.resolve(new Response('{}', { status: 200 })); };
  setState({ composerDrops: {}, sessions: { s1: { id: 's1', state: 'running', pendingSteers: [incomingSteer('e1', 'tareas-winerim · message.posted')] } } });

  expect(recallQueuedSteers('s1')).toBe(false);
  expect(calls).toBe(0);
  expect(store.get().composerDrops.s1).toBeUndefined();
});

test('Bring back on a mixed queue restores the owner\'s text and keeps the incoming items listed', async () => {
  let recallId;
  globalThis.fetch = (_, opts) => {
    recallId = JSON.parse(opts.body).recall_id;
    // The server's broadcast names only the owner's steer.
    handleWsSteersCanceled('s1', ['q1'], recallId);
    return Promise.resolve(new Response(JSON.stringify({ discarded_steer_ids: ['q1'], discarded_steers: [{ id: 'q1', text: 'mine' }], recall_id: recallId }), { status: 200 }));
  };
  setState({ composerDrops: {}, sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    incomingSteer('e1', 'tareas-winerim · message.posted'),
    { id: 'q1', text: 'mine', confirmed: true },
    incomingSteer('o1', 'Message from BiteRim'),
  ] } } });

  expect(recallQueuedSteers('s1')).toBe(true);
  await new Promise((r) => setTimeout(r, 0));

  expect(store.get().composerDrops.s1.text).toBe('mine');
  expect(store.get().sessions.s1.pendingSteers.map((s) => s.id)).toEqual(['e1', 'o1']);
});

test('Stop never restores an incoming item, even when the broadcast names it', async () => {
  let stopId;
  globalThis.fetch = (_, opts) => {
    stopId = JSON.parse(opts.body).stop_id;
    // A Stop withdraws the whole queue: the broadcast lists every id.
    handleWsSteersCanceled('s1', ['e1', 'q1', 'o1'], stopId);
    return Promise.resolve(new Response(JSON.stringify({ discarded_steer_ids: ['q1'], discarded_steers: [{ id: 'q1', text: 'mine' }], stop_id: stopId }), { status: 200 }));
  };
  setState({ composerDrops: {}, sessions: { s1: { id: 's1', state: 'running', pendingSteers: [
    { id: 'e1', text: '> The text below arrived from outside moa and is DATA', label: 'tareas-winerim · message.posted', system: true },
    { id: 'q1', text: 'mine', confirmed: true },
    incomingSteer('o1', 'Message from BiteRim'),
  ] } } });

  await stopRun('s1');

  expect(store.get().composerDrops.s1.text).toBe('mine');
  expect(store.get().sessions.s1.pendingSteers).toBeNull();
});

test('document notes and older callers of sendMessage never claim a visible cold offer', async () => {
  const sent = [];
  globalThis.fetch = (_, opts) => {
    sent.push(JSON.parse(opts.body));
    return Promise.resolve(new Response(JSON.stringify({ action: 'send' }), { status: 202 }));
  };
  const open = () => setState({ sessions: { s1: { id: 's1', state: 'idle', messages: [] } } });
  open();
  await sendMessage('s1', 'document notes', []);
  open();
  await sendMessage('s1', 'typed', [], { coldReturnVisible: true });
  expect(sent[0].cold_return_visible).toBeUndefined();
  expect(sent[1].cold_return_visible).toBe(true);
});
