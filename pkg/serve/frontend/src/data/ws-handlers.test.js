// ws-handlers.test.js — run with `bun test`
import { test, expect, beforeEach } from 'bun:test';
import { store, setState } from './store.js';
import { projectStream, liveTrayAgents } from './stream-model.js';
import { handleWsInit, handleWsSubagentStart, handleWsSubagentTitle, handleWsSubagentEvent, handleWsSubagentEnd, upsertTerminalSubagentOutcome, normalizeConversationProjection, normalizeHistory, appendNormalizedHistoryDelta, handleWsGoalChange, handleWsGoalVerify, handleWsBashComplete, handleWsBashJobStart, handleWsBashJobEnd, handleWsSteer, handleWsSteersCanceled, handleWsRunEnd, handleWsMessageEnd, handleWsMessageStart, handleWsTextDelta, handleWsToolCallStart, handleWsCommand, handleWsCommandQueued, handleWsCommandDequeued, handleWsRunTokens, handleWsUserMessage, handleWsToolStart, handleWsToolUpdate, handleWsToolEnd, handleWsStateChange, handleWsAskUser, handleWsPermissionRequest, handleWsAskResolved, handleWsPermissionResolved, handleWsCompactionEnd, handleWsBackgroundCompactionState, handleWsConfigChange } from './ws-handlers.js';
import { liveVerb } from './util/activity.js';
import { bashJobView } from './bash-job-view-model.js';
import { __resetAttentionArrivalsForTests } from './attention-arrivals.js';
import { loadSessions } from './session-actions.js';

function seedSession(id) {
  setState({ sessions: { [id]: { id, messages: [], subagents: {} } } });
}

beforeEach(() => {
  globalThis.fetch = () => Promise.resolve(new Response('', { status: 204 }));
  setState({ sessions: {}, isMobile: false, activeSession: null, drawerOpen: false, paletteOpen: false });
  __resetAttentionArrivalsForTests();
});

test('an unrelated config change keeps fast mode enabled', () => {
  setState({ sessions: { fast: { id: 'fast', messages: [], subagents: {}, fast: true, fastSupported: true, fastNote: 'premium' } } });
  handleWsConfigChange('fast', { thinking: 'high' });
  expect(store.get().sessions.fast).toMatchObject({ thinking: 'high', fast: true, fastSupported: true, fastNote: 'premium' });
});

test('a provider switch clears the previous provider’s session-local quota and overage', () => {
  setState({ sessions: { s1: { id: 's1', provider: 'openai', rlFiveHourPct: 80, rlSevenDayPct: 90, onOverage: true, subagents: {} } } });
  handleWsConfigChange('s1', { provider: 'anthropic', model: 'Opus' });
  expect(store.get().sessions.s1).toMatchObject({ provider: 'anthropic', onOverage: false });
  expect(store.get().sessions.s1.rlFiveHourPct).toBeUndefined();
  expect(store.get().sessions.s1.rlSevenDayPct).toBeUndefined();
});

test('a same-provider model switch keeps session-local quota readings', () => {
  setState({ sessions: { s1: { id: 's1', provider: 'openai', rlFiveHourPct: 80, onOverage: true, subagents: {} } } });
  handleWsConfigChange('s1', { provider: 'openai', model: 'Luna' });
  expect(store.get().sessions.s1).toMatchObject({ rlFiveHourPct: 80, onOverage: true });
});

test('a tool update schedules and flushes its live result', () => {
  const original = globalThis.requestAnimationFrame;
  let flush;
  globalThis.requestAnimationFrame = callback => {
    flush = callback;
    return 1;
  };
  try {
    setState({ sessions: { s1: { id: 's1', messages: [{
      _type: 'tool_start', tool_call_id: 't1', tool_name: 'bash', streamingResult: '',
    }], subagents: {} } } });
    expect(() => handleWsToolUpdate('s1', { tool_call_id: 't1', delta: 'live output' })).not.toThrow();
    flush();
    expect(store.get().sessions.s1.messages[0].streamingResult).toBe('live output');
  } finally {
    globalThis.requestAnimationFrame = original;
  }
});


// These assert the committed acknowledgement cursor and cleared dot rather than
// the request URL: another suite in this run installs
// a module mock over api.js's `api`, so the wire call is not observable here.
// api.test.js covers the exact /read URL against the unmocked module.
// Foregroundedness is part of the read contract, so these state it explicitly
// instead of inheriting whatever `document` another suite left behind.
function foreground(run) {
  const saved = globalThis.document;
  Object.defineProperty(globalThis, 'document', { configurable: true, value: { hidden: false } });
  try {
    return run();
  } finally {
    if (saved === undefined) delete globalThis.document;
    else Object.defineProperty(globalThis, 'document', { configurable: true, value: saved });
  }
}

async function settleAcknowledgement() {
  for (let i = 0; i < 4; i++) await Promise.resolve();
}


test('a confirmed foreground init records its last sequence as the cursor candidate', async () => {
  setState({
    isMobile: true, activeSession: 'cursor-init',
    sessions: { 'cursor-init': {
      id: 'cursor-init', unseen: true, unseenSeq: 7,
      attentionNamespace: 'server-a:1', serverInstance: 'server-a', messages: [], subagents: {},
    } },
  });
  foreground(() => handleWsInit('cursor-init', {
    messages: [], subagents: [], server_instance: 'server-a', attention_namespace: 'server-a:1', last_seq: 42,
  }));
  await settleAcknowledgement();
  expect(store.get().sessions['cursor-init']).toMatchObject({ readCandidateSeq: 42, ackedThroughSeq: 42 });
});

test('a hidden tab never acknowledges a confirmed init cursor', async () => {
  const originalDocument = globalThis.document;
  const reads = [];
  globalThis.fetch = (path) => {
    reads.push(path);
    return Promise.resolve(new Response('', { status: 204 }));
  };
  Object.defineProperty(globalThis, 'document', { configurable: true, value: { hidden: true } });
  try {
    setState({
      isMobile: true, activeSession: 'cursor-hidden',
      sessions: { 'cursor-hidden': {
        id: 'cursor-hidden', attentionNamespace: 'server-a:1', serverInstance: 'server-a', messages: [], subagents: {},
      } },
    });
    handleWsInit('cursor-hidden', {
      messages: [], subagents: [], server_instance: 'server-a', attention_namespace: 'server-a:1', last_seq: 42,
    });
    await settleAcknowledgement();
    expect(reads).toEqual([]);
  } finally {
    if (originalDocument === undefined) delete globalThis.document;
    else Object.defineProperty(globalThis, 'document', { configurable: true, value: originalDocument });
  }
});

test('an init acknowledgement cannot clear a newer cursor occurrence after a stale roster response', async () => {
  const reads = [];
  let resolveRead;
  globalThis.fetch = (path) => {
    if (path.startsWith('/api/sessions/cursor-newer/read?')) {
      reads.push(path);
      return new Promise(resolve => { resolveRead = resolve; });
    }
    if (path === '/api/sessions') {
      return Promise.resolve(new Response(JSON.stringify([{
        id: 'cursor-newer', title: 'Cursor newer', state: 'idle', provider: 'openai', cwd: '/x',
        server_instance: 'server-a', attention_namespace: 'server-a:1', unseen: true, unseen_seq: 100,
      }]), { status: 200 }));
    }
    return Promise.resolve(new Response('', { status: 204 }));
  };
  setState({
    isMobile: true, activeSession: 'cursor-newer',
    sessions: { 'cursor-newer': {
      id: 'cursor-newer', unseen: true, unseenSeq: 100,
      attentionNamespace: 'server-a:1', serverInstance: 'server-a', messages: [], subagents: {},
    } },
  });
  foreground(() => handleWsInit('cursor-newer', {
    messages: [], subagents: [], server_instance: 'server-a', attention_namespace: 'server-a:1', last_seq: 100,
  }));
  await Promise.resolve();
  expect(reads).toEqual(['/api/sessions/cursor-newer/read?through_seq=100&attention_namespace=server-a%3A1']);
  setState({ activeSession: null });
  handleWsRunEnd('cursor-newer', { text: 'new result' }, 101);
  await loadSessions();
  resolveRead(new Response('', { status: 204 }));
  await settleAcknowledgement();
  expect(store.get().sessions['cursor-newer']).toMatchObject({ unseen: true, unseenSeq: 101, ackedThroughSeq: 100 });
});

test('a visible live attention event acknowledges its event sequence', async () => {
  setState({
    isMobile: true, activeSession: 'cursor-live',
    sessions: { 'cursor-live': {
      id: 'cursor-live', attentionNamespace: 'server-a:1', serverInstance: 'server-a', messages: [], subagents: {},
    } },
  });
  foreground(() => handleWsPermissionRequest('cursor-live', { id: 'p1', tool_name: 'bash', args: {} }, 57));
  await settleAcknowledgement();
  expect(store.get().sessions['cursor-live']).toMatchObject({ unseenSeq: 57, ackedThroughSeq: 57 });
});

test('a hidden live attention event never acknowledges its event sequence', async () => {
  const originalDocument = globalThis.document;
  const reads = [];
  globalThis.fetch = (path) => {
    reads.push(path);
    return Promise.resolve(new Response('', { status: 204 }));
  };
  Object.defineProperty(globalThis, 'document', { configurable: true, value: { hidden: true } });
  try {
    setState({
      isMobile: true, activeSession: 'cursor-live-hidden',
      sessions: { 'cursor-live-hidden': {
        id: 'cursor-live-hidden', attentionNamespace: 'server-a:1', serverInstance: 'server-a', messages: [], subagents: {},
      } },
    });
    handleWsPermissionRequest('cursor-live-hidden', { id: 'p1', tool_name: 'bash', args: {} }, 57);
    await settleAcknowledgement();
    expect(reads).toEqual([]);
  } finally {
    if (originalDocument === undefined) delete globalThis.document;
    else Object.defineProperty(globalThis, 'document', { configurable: true, value: originalDocument });
  }
});

test('cursor live classification ignores cancelled and error run ends', async () => {
  setState({
    isMobile: true, activeSession: 'cursor-classification',
    sessions: { 'cursor-classification': {
      id: 'cursor-classification', state: 'running', attentionNamespace: 'server-a:1', serverInstance: 'server-a', messages: [], subagents: {},
    } },
  });
  foreground(() => handleWsRunEnd('cursor-classification', { cancelled: true }, 11));
  await settleAcknowledgement();
  expect(store.get().sessions['cursor-classification'].ackedThroughSeq || 0).toBe(0);

  handleWsStateChange('cursor-classification', { state: 'running' }, 12);
  foreground(() => handleWsStateChange('cursor-classification', { state: 'error', error: 'boom' }, 13));
  foreground(() => handleWsRunEnd('cursor-classification', { has_error: true }, 14));
  await settleAcknowledgement();
  expect(store.get().sessions['cursor-classification']).toMatchObject({ unseenSeq: 13, ackedThroughSeq: 13 });
});




test('a subscribed but unselected session is never marked seen by its own init', async () => {
  setState({
    isMobile: true, activeSession: 'ack-other',
    sessions: {
      'ack-other': { id: 'ack-other', messages: [], subagents: {} },
      // Has a live socket (it is receiving init) but is not on screen. Push
      // suppression is the server's wsConns gate and is deliberately unrelated
      // to this: subscribed is not seen.
      'ack-bg': { id: 'ack-bg', unseen: true, unseenSeq: 5, serverInstance: 'ack-bg-a', messages: [], subagents: {} },
    },
  });
  foreground(() => handleWsInit('ack-bg', {
    messages: [], subagents: [], server_instance: 'ack-bg-a',
  }));
  await settleAcknowledgement();
  expect(store.get().sessions['ack-bg'].unseen).toBe(true);
  expect(store.get().sessions['ack-bg'].ackedThroughSeq || 0).toBe(0);
});


test('prompt resolutions clear pending prompts without touching unread state', () => {
  seedSession('s1');
  setState({ isMobile: true, activeSession: 's1', sessions: {
    s1: { id: 's1', messages: [], subagents: {}, unseen: true, unseenSeq: 7 },
  } });

  handleWsPermissionRequest('s1', { id: 'perm-1', tool_name: 'bash', args: {},});
  handleWsPermissionResolved('s1', { id: 'perm-1' });
  expect(store.get().sessions.s1).toMatchObject({
    pendingPerm: null,
    unseen: true,
    unseenSeq: 7,
  });

  handleWsAskUser('s1', { id: 'ask-1', questions: [],});
  expect(store.get().sessions.s1).toMatchObject({ pendingAsk: { id: 'ask-1' } });
  handleWsAskResolved('s1', { id: 'ask-1' });
  expect(store.get().sessions.s1).toMatchObject({
    pendingAsk: null,
    unseen: true,
    unseenSeq: 7,
  });
});

test('cancelled and aborted prompts clear pending asks', () => {
  seedSession('s1');
  setState({ isMobile: true, activeSession: 's1' });
  for (const id of ['cancelled', 'aborted']) {
    handleWsAskUser('s1', { id, questions: [] });
    handleWsAskResolved('s1', { id });
    expect(store.get().sessions.s1.pendingAsk).toBeNull();
  }
});

test('delta init appends while preserving the cached prefix array and rows', () => {
  const first = { role: 'user', _msg_id: 'one', content: [{ type: 'text', text: 'one' }] };
  const prefix = [first];
  const got = appendNormalizedHistoryDelta(prefix, [{
    role: 'assistant', msg_id: 'two', content: [{ type: 'text', text: 'two' }],
  }]);
  expect(got).toBe(prefix);
  expect(got[0]).toBe(first);
  expect(got).toHaveLength(2);
  expect(got[1]._msg_id).toBe('two');
});

test('delta init completes a tool whose call is in the cached prefix', () => {
  const prefix = [{ _type: 'tool_start', _msg_id: 'call-message', tool_call_id: 'tool-1', status: 'running', result: null }];
  appendNormalizedHistoryDelta(prefix, [{
    role: 'tool_result', tool_call_id: 'tool-1', content: [{ type: 'text', text: 'done' }],
  }]);
  expect(prefix[0]).toMatchObject({ status: 'done', result: 'done' });
});

// A mobile reconnect resumes by delta, so the launch row sits in the cached
// prefix while its result arrives in the suffix. Losing the job link there
// drew a second, unopenable card for a single child on every screen wake.
test('delta init links a prefix subagent launch to the job its result recorded', () => {
  const prefix = normalizeHistory([{
    role: 'assistant', msg_id: 'call-msg', timestamp: 100,
    content: [{ type: 'tool_call', tool_call_id: 'toolu_1', tool_name: 'subagent', arguments: { task: 'do it' } }],
  }]);
  setState({ sessions: { s1: { id: 's1', messages: prefix, subagents: {} } } });

  handleWsInit('s1', {
    delta_base: 'call-msg', subagents: [], server_instance: 'instance-a',
    messages: [{
      role: 'tool_result', tool_call_id: 'toolu_1', msg_id: 'res-msg', timestamp: 200,
      content: [{ type: 'text', text: 'ok' }], custom: { subagent_job_id: 'sa-1' },
    }],
    subagent_outcomes: [{
      job_id: 'sa-1', task: 'do it', status: 'completed', result: 'ok', finished_at_ms: 250,
    }],
  });

  expect(store.get().sessions.s1.messages.find(m => m.tool_call_id === 'toolu_1'))
    .toMatchObject({ subagentJobId: 'sa-1' });
  const agents = projectStream(store.get().sessions.s1)
    .flatMap(doc => (doc.blocks || []).filter(block => block.type === 'delegation'))
    .flatMap(block => block.agents);
  expect(agents).toHaveLength(1);
  expect(agents[0]).toMatchObject({ id: 'sa-1', openable: true });
});

test('handleWsInit appends a validated delta without replacing the prefix array', () => {
  const prefix = [{ role: 'user', _msg_id: 'one', content: [{ type: 'text', text: 'one' }] }];
  setState({ sessions: { s1: { id: 's1', messages: prefix, subagents: {} } } });
  handleWsInit('s1', {
    delta_base: 'one', messages: [{
      role: 'assistant', msg_id: 'two', content: [{ type: 'text', text: 'two' }],
    }], subagents: [], server_instance: 'instance-a',
  });
  expect(store.get().sessions.s1.messages).toBe(prefix);
  expect(prefix.map(message => message._msg_id)).toEqual(['one', 'two']);
});

test('handleWsInit rejects a delta whose base is not the durable local tail', () => {
  const base = { role: 'user', _msg_id: 'base', content: [{ type: 'text', text: 'base' }] };
  const marker = { _type: 'system', text: '✂ Context compacted' };
  setState({ sessions: { s1: { id: 's1', messages: [base, marker], subagents: {} } } });

  // Another client rewound the server tree to base. An empty delta is valid
  // server-side, but retaining the local marker would display a false path.
  handleWsInit('s1', {
    delta_base: 'base', messages: [], subagents: [], server_instance: 'instance-a',
  });

  expect(store.get().sessions.s1.messages).toEqual([]);
});

test('handleWsInit rejects a delta after any unidentifiable local row', () => {
  const base = { role: 'assistant', _msg_id: 'base', content: [{ type: 'text', text: 'base' }] };
  const local = { _type: 'tool_start', tool_call_id: 'live-tool', status: 'running' };
  setState({ sessions: { s1: { id: 's1', messages: [base, local], subagents: {} } } });

  handleWsInit('s1', {
    delta_base: 'base', messages: [], subagents: [], server_instance: 'instance-a',
  });

  expect(store.get().sessions.s1.messages).toEqual([]);
});

test('normalizeConversationProjection preserves persisted tool activity and its detail endpoint', async () => {
  const [tool] = normalizeConversationProjection([{
    id: 'tool:child:0', role: 'tool', tool: 'bash', action: 'bash',
    target: '{"command":"go test ./pkg/serve --token complete"}', status: 'ok',
  }], '/api/sessions/s1/subagents/sa-1');

  expect(tool).toMatchObject({
    _type: 'tool_start',
    tool_call_id: 'tool:child:0',
    tool_name: 'bash',
    args: { command: 'go test ./pkg/serve --token complete' },
    activity: { action: 'bash', target: '{"command":"go test ./pkg/serve --token complete"}' },
    status: 'done',
    detailUrl: '/api/sessions/s1/subagents/sa-1?detail=full&item_id=tool%3Achild%3A0',
  });
});

test('normalizeConversationProjection maps bounded edit and write targets back to paths', () => {
  const tools = normalizeConversationProjection([
    { id: 'edit', role: 'tool', tool: 'edit', target: '/workspace/edit.go', status: 'ok' },
    { id: 'write', role: 'tool', tool: 'write', target: '/workspace/write.go', status: 'ok' },
  ]);

  expect(tools.map((tool) => tool.args)).toEqual([
    { path: '/workspace/edit.go' },
    { path: '/workspace/write.go' },
  ]);
});

test('normalizeConversationProjection preserves parent provenance for a terminal subagent', () => {
  const messages = normalizeConversationProjection([
    { id: 'parent-task', role: 'user', text: 'Implementa el modo element pack', source: 'subagent_parent' },
    { id: 'answer', role: 'assistant', text: 'hecho' },
  ]);

  expect(messages[0]).toMatchObject({ custom: { source: 'subagent_parent' } });
  const blocks = projectStream({ messages });
  expect(blocks.find(block => block.kind === 'waypoint')).toMatchObject({
    text: 'Implementa el modo element pack', fromParent: true,
  });
});

test('handleWsSubagentStart creates a running entry with async flag, thinking level, and origin tool call ID', async () => {
  seedSession('s1');
  handleWsSubagentStart('s1', { job_id: 'j1', origin_tool_call_id: 'toolu_1', task: 't', model: 'm', thinking: 'high', async: false });
  const sa = store.get().sessions.s1.subagents.j1;
  expect(sa.status).toBe('running');
  expect(sa.async).toBe(false);
  expect(sa.thinking).toBe('high');
  expect(sa.originToolCallId).toBe('toolu_1');
});

test('handleWsInit retains a subagent thinking level and origin tool call ID', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    subagents: [{ job_id: 'j1', origin_tool_call_id: 'toolu_init', task: 't', model: 'm', thinking: 'medium', status: 'running' }],
  });
  expect(store.get().sessions.s1.subagents.j1.thinking).toBe('medium');
  expect(store.get().sessions.s1.subagents.j1.originToolCallId).toBe('toolu_init');
});

test('subagents without a thinking level normalize to off', async () => {
  seedSession('s1');
  handleWsSubagentStart('s1', { job_id: 'j1', task: 't', model: 'm', async: false });
  expect(store.get().sessions.s1.subagents.j1.thinking).toBe('off');

  handleWsInit('s1', {
    messages: [],
    subagents: [{ job_id: 'j1', task: 't', model: 'm', status: 'running' }],
  });
  expect(store.get().sessions.s1.subagents.j1.thinking).toBe('off');
});

test('handleWsSubagentStart flips async without touching a running status', async () => {
  seedSession('s1');
  handleWsSubagentStart('s1', { job_id: 'j1', task: 't', model: 'm', async: false });
  handleWsSubagentStart('s1', { job_id: 'j1', async: true });
  const sa = store.get().sessions.s1.subagents.j1;
  expect(sa.status).toBe('running');
  expect(sa.async).toBe(true);
});

// Regression test for the promote/finish race: promoting a sync subagent
// right as it completes can deliver the subagent_start echo (async:true)
// AFTER the subagent_end that already marked it terminal. The stale
// subagent_start must not resurrect it as 'running' forever.
test('handleWsSubagentStart does not downgrade a terminal status back to running', async () => {
  seedSession('s1');
  handleWsSubagentStart('s1', { job_id: 'j1', task: 't', model: 'm', async: false });
  handleWsSubagentEnd('s1', { job_id: 'j1', status: 'completed' });
  // Late-arriving promote echo.
  handleWsSubagentStart('s1', { job_id: 'j1', async: true });
  const sa = store.get().sessions.s1.subagents.j1;
  expect(sa.status).toBe('completed');
  expect(sa.async).toBe(true);
});

function queueSubagentFlush(run) {
  const original = globalThis.requestAnimationFrame;
  let flush;
  globalThis.requestAnimationFrame = callback => {
    flush = callback;
    return 1;
  };
  try {
    run();
    flush();
  } finally {
    globalThis.requestAnimationFrame = original;
  }
}

test('an init discards a queued event for a subagent absent from its live snapshot', () => {
  seedSession('s1');
  handleWsSubagentStart('s1', { job_id: 'j1', task: 'stale job', model: 'm', async: true });
  queueSubagentFlush(() => {
    handleWsSubagentEvent('s1', { job_id: 'j1', event: { type: 'text_delta', data: { delta: 'stale' } } });
    handleWsInit('s1', { messages: [], subagents: [] });
  });
  expect(store.get().sessions.s1.subagents.j1).toBeUndefined();
});

test('a live subagent continues to receive queued transcript deltas', () => {
  seedSession('s1');
  handleWsSubagentStart('s1', { job_id: 'j1', task: 'live job', model: 'm', async: true });
  queueSubagentFlush(() => {
    handleWsSubagentEvent('s1', { job_id: 'j1', event: { type: 'text_delta', data: { delta: 'live text' } } });
  });
  expect(store.get().sessions.s1.subagents.j1).toMatchObject({ status: 'running', streamingText: 'live text' });
});

test('a late transcript event does not reopen a terminal subagent stream', () => {
  seedSession('s1');
  handleWsSubagentStart('s1', { job_id: 'j1', task: 'finished job', model: 'm', async: true });
  handleWsSubagentEnd('s1', { job_id: 'j1', status: 'completed' });
  queueSubagentFlush(() => {
    handleWsSubagentEvent('s1', { job_id: 'j1', event: { type: 'text_delta', data: { delta: 'late' } } });
  });
  expect(store.get().sessions.s1.subagents.j1).toMatchObject({ status: 'completed', streamingText: null });
});

test('terminal subagent outcome is keyed by job ID and preserves result/error semantics', async () => {
  let messages = upsertTerminalSubagentOutcome([], { task: 'inspect', accentIndex: 2 }, {
    job_id: 'j1', status: 'completed', result: 'the actual child result', finished_at_ms: 10,
  });
  // A completion delivery replay must update, never add a second terminal row.
  messages = upsertTerminalSubagentOutcome(messages, { task: 'inspect', accentIndex: 2 }, {
    job_id: 'j1', status: 'completed', result: 'the actual child result', finished_at_ms: 10,
  });
  expect(messages).toHaveLength(1);
  expect(messages[0]).toMatchObject({ tool_call_id: 'subagent-j1', status: 'done', result: 'the actual child result', error: '' });

  const failed = upsertTerminalSubagentOutcome([], { task: 'inspect' }, {
    job_id: 'j2', status: 'failed', error: 'network unavailable',
  })[0];
  expect(failed).toMatchObject({ status: 'error', result: '', error: 'network unavailable' });

  const cancelled = upsertTerminalSubagentOutcome([], { task: 'inspect' }, {
    job_id: 'j3', status: 'cancelled', result: 'must not leak', error: 'must not leak',
  })[0];
  expect(cancelled).toMatchObject({ status: 'cancelled', result: '', error: '' });
});

test('terminal upsert keeps legacy parent outcome when old persisted fields are absent', async () => {
  const messages = upsertTerminalSubagentOutcome([{
    _type: 'tool_start', tool_call_id: 'subagent-old', tool_name: 'subagent',
    status: 'error', result: 'legacy failure detail', args: { task: 'old work' },
  }], { task: 'old work' }, {
    job_id: 'old', status: 'failed', error: '',
  });
  expect(messages).toHaveLength(1);
  expect(messages[0]).toMatchObject({ result: '', error: 'legacy failure detail' });
});

test('subagent_end creates the terminal card when a waiter owns model delivery', async () => {
  seedSession('s1');
  handleWsSubagentStart('s1', { job_id: 'waited', task: 'waiter path', model: 'm', async: true });
  // No subagent_complete event: subagent_wait claimed delivery to the model.
  handleWsSubagentEnd('s1', {
    job_id: 'waited', status: 'completed', result: 'wait-owned result', finished_at_ms: 12,
  });
  const cards = store.get().sessions.s1.messages.filter(m => m.tool_call_id === 'subagent-waited');
  expect(cards).toHaveLength(1);
  expect(cards[0].result).toBe('wait-owned result');
});

test('init restores persisted waiter-owned terminal outcomes without reviving the Live Dock', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [], subagents: [],
    subagent_outcomes: [{ job_id: 'saved', task: 'saved work', status: 'failed', error: 'saved error' }],
  });
  const session = store.get().sessions.s1;
  expect(session.messages).toContainEqual(expect.objectContaining({ tool_call_id: 'subagent-saved', error: 'saved error' }));
  expect(liveTrayAgents(session)).toHaveLength(0);
});

test('handleWsInit dedups restored subagent cards against a running snapshot entry', async () => {
  const cases = [
    {
      name: 'a card with its persisted job ID',
      custom: {
        source: 'subagent', subagent_job_id: 'j1', subagent_task: 'Read-only diagnosis',
        subagent_status: 'completed', subagent_result: 'done',
      },
    },
    {
      name: 'a legacy card without a persisted job ID',
      custom: {
        source: 'subagent', subagent_task: 'Read-only diagnosis',
        subagent_status: 'completed', subagent_result: 'done',
      },
    },
  ];

  for (const scenario of cases) {
    seedSession(scenario.name);
    handleWsInit(scenario.name, {
      messages: [{ role: 'user', custom: scenario.custom, content: [] }],
      subagents: [{ job_id: 'j1', task: 'Read-only diagnosis', status: 'running' }],
    });

    const blocks = projectStream(store.get().sessions[scenario.name]);
    const agents = blocks.flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
    expect(agents).toHaveLength(1);
    expect(agents[0]).toMatchObject({ id: 'j1', state: 'done' });
  }
});

test('handleWsInit suppresses a canonicalized async legacy card in both stream and dock', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [{
      role: 'user',
      custom: {
        source: 'subagent', subagent_task: 'Read-only diagnosis',
        subagent_status: 'completed', subagent_result: 'done',
      },
      content: [],
    }],
    subagents: [{ job_id: 'j1', task: 'Read-only diagnosis', status: 'running', async: true }],
  });

  const session = store.get().sessions.s1;
  const agents = projectStream(session)
    .flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
  expect(agents).toEqual([expect.objectContaining({ id: 'j1', state: 'done' })]);
  expect(liveTrayAgents(session)).toEqual([]);
});

test('handleWsInit only correlates legacy cards to a unique live job', async () => {
  seedSession('terminal');
  handleWsInit('terminal', {
    messages: [{
      role: 'user',
      custom: {
        source: 'subagent', subagent_task: 'Finished review',
        subagent_status: 'completed', subagent_result: 'done',
      },
      content: [],
    }],
    subagents: [{ job_id: 'terminal-job', task: 'Finished review', status: 'completed' }],
  });
  expect(store.get().sessions.terminal.messages[0].tool_call_id).toBe('subagent_0');

  seedSession('persisted');
  handleWsInit('persisted', {
    messages: [{
      role: 'user',
      custom: {
        source: 'subagent', subagent_job_id: 'persisted-job', subagent_task: 'Same task',
        subagent_status: 'completed', subagent_result: 'done',
      },
      content: [],
    }],
    subagents: [{ job_id: 'heuristic-job', task: 'Same task', status: 'running' }],
  });
  expect(store.get().sessions.persisted.messages[0].tool_call_id).toBe('subagent-persisted-job');
});

test('synthetic tool ids are scoped to their persisted message across separately normalized pages', () => {
  const shell = (msgId) => ({ role: 'shell', msg_id: msgId, content: [{ type: 'text', text: '$ pwd\n/work' }] });
  const subagent = (msgId) => ({
    role: 'user', msg_id: msgId, custom: { source: 'subagent', subagent_task: 'review', subagent_status: 'completed' }, content: [],
  });
  const bash = (msgId) => ({
    role: 'user', msg_id: msgId, custom: { source: 'bash_job', bash_command: 'pwd', bash_status: 'completed' }, content: [],
  });

  for (const [name, make] of [['shell', shell], ['subagent', subagent], ['bash_complete', bash]]) {
    const first = normalizeHistory([make(`${name}-first`)])[0].tool_call_id;
    const second = normalizeHistory([make(`${name}-second`)])[0].tool_call_id;
    expect(first).not.toBe(second);
  }
});

test('handleWsInit does not conflate a legacy card with multiple live jobs sharing its task', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [{
      role: 'user',
      custom: {
        source: 'subagent', subagent_task: 'Repeatable review',
        subagent_status: 'completed', subagent_result: 'done',
      },
      content: [],
    }],
    subagents: [
      { job_id: 'j1', task: 'Repeatable review', status: 'running' },
      { job_id: 'j2', task: 'Repeatable review', status: 'running' },
    ],
  });

  const blocks = projectStream(store.get().sessions.s1);
  const agents = blocks.flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
  expect(agents).toHaveLength(3);
  expect(agents.filter(agent => agent.state === 'running').map(agent => agent.id).sort()).toEqual(['j1', 'j2']);
});

test('handleWsInit keeps a distinct live subagent when a legacy card has another task', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [{
      role: 'user',
      custom: {
        source: 'subagent', subagent_task: 'Completed review',
        subagent_status: 'completed', subagent_result: 'done',
      },
      content: [],
    }],
    subagents: [{ job_id: 'j1', task: 'Still running analysis', status: 'running' }],
  });

  const blocks = projectStream(store.get().sessions.s1);
  const agents = blocks.flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
  expect(agents).toHaveLength(2);
  expect(agents.map(agent => agent.state).sort()).toEqual(['done', 'running']);
});

test('handleWsInit preserves the bounded-history marker', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [{ role: 'assistant', msg_id: 'latest', content: [{ type: 'text', text: 'latest' }] }],
    history_truncated: true,
  });
  const session = store.get().sessions.s1;
  expect(session.historyTruncated).toBe(true);
  expect(session.messages).toHaveLength(1);
});

test('handleWsInit clears a stuck subagentCount when no live jobs remain', async () => {
  seedSession('s1');
  // An async job finished while this pane had no WS, so the terminal count=0
  // event was missed and the badge/dot stayed stuck at 1.
  setState({ sessions: { s1: { ...store.get().sessions.s1, subagentCount: 1 } } });
  handleWsInit('s1', { messages: [], subagents: [] });
  expect(store.get().sessions.s1.subagentCount).toBe(0);
});

test('handleWsInit recomputes subagentCount from live async jobs in the snapshot', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    subagents: [
      { job_id: 'a', async: true, status: 'running' },
      { job_id: 'b', async: true, status: 'cancelling' },
      { job_id: 'c', async: false, status: 'running' }, // sync — not counted
      { job_id: 'd', async: true, status: 'completed' }, // terminal — not counted
    ],
  });
  expect(store.get().sessions.s1.subagentCount).toBe(2);
});

test('handleWsInit replaces server-ID steers with the authoritative snapshot', async () => {
  seedSession('s1');
  // A chip that already carries a server ID and was confirmed by its POST: the
  // snapshot is authoritative.
  setState({ sessions: { s1: { ...store.get().sessions.s1, pendingSteers: [{ id: 'srv1', text: 'Please continue with the tests', confirmed: true }] } } });

  // The server consumed the steer while this pane was hidden, so the snapshot
  // no longer lists it.
  handleWsInit('s1', {
    messages: [{ role: 'user', content: [{ type: 'text', text: 'Please continue with the tests' }] }],
  });

  const session = store.get().sessions.s1;
  expect(session.pendingSteers).toBeNull();
  expect(session.messages).toHaveLength(1);
});

test('handleWsInit keeps an in-flight local chip (ID not yet in snapshot) but adopts snapshot steers', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, pendingSteers: [{ id: 'c-local1', text: 'just typed' }] } } });

  handleWsInit('s1', {
    messages: [],
    pending_steers: [{ id: 'srv9', text: 'queued elsewhere' }],
  });

  const steers = store.get().sessions.s1.pendingSteers;
  expect(steers).toHaveLength(2);
  expect(steers[0]).toMatchObject({ id: 'srv9', text: 'queued elsewhere', confirmed: true });
  expect(steers[1]).toEqual({ id: 'c-local1', text: 'just typed' });
});

test('handleWsInit drops a confirmed local chip whose ID the server already dropped', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, pendingSteers: [{ id: 'c-gone', text: 'delivered already', confirmed: true }] } } });

  // The chip was confirmed (POST returned) but the snapshot no longer lists it,
  // so the server delivered/cancelled it — the stale local chip must not linger.
  handleWsInit('s1', { messages: [], pending_steers: [] });

  expect(store.get().sessions.s1.pendingSteers).toBeNull();
});

test('handleWsInit keeps an unconfirmed in-flight chip absent from the snapshot', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, pendingSteers: [{ id: 'c-inflight', text: 'just sent' }] } } });

  // The POST hasn't returned (confirmed !== true) and the snapshot predates it,
  // so the chip must survive the reconnect.
  handleWsInit('s1', { messages: [], pending_steers: [] });

  const steers = store.get().sessions.s1.pendingSteers;
  expect(steers).toHaveLength(1);
  expect(steers[0].id).toBe('c-inflight');
});

test('handleWsSteer removes the queued chip by ID, not by text', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [], pendingSteers: [
    { id: 'a', text: 'same text' },
    { id: 'b', text: 'same text' },
  ] } } });

  handleWsSteer('s1', { id: 'b', text: 'same text' });

  const steers = store.get().sessions.s1.pendingSteers;
  expect(steers).toHaveLength(1);
  expect(steers[0].id).toBe('a');
});

test('handleWsSteer dedups the injected user message by MsgID', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [
    { role: 'user', _msg_id: 'm1', content: [{ type: 'text', text: 'already here' }] },
  ], pendingSteers: [{ id: 'z', text: 'already here' }] } } });

  // The reconnect snapshot already contained the message; the Steered event
  // (seq > cut) must not add it a second time, but must still clear the chip.
  handleWsSteer('s1', { id: 'z', msg_id: 'm1', timestamp: 1789000006, text: 'already here' });

  const sess = store.get().sessions.s1;
  expect(sess.messages).toHaveLength(1);
  expect(sess.messages[0].timestamp).toBe(1789000006);
  expect(sess.pendingSteers).toBeNull();
});

test('handleWsSteer keeps the content blocks of a queued send with attachments', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [], pendingSteers: [{ id: 'q1', text: 'mira esto' }] } } });

  const content = [
    { type: 'image', attachment_id: 'a1', mime_type: 'image/png' },
    { type: 'text', text: 'mira esto' },
  ];
  handleWsSteer('s1', { id: 'q1', msg_id: 'm9', timestamp: 1789000007, text: 'mira esto', content });

  const sess = store.get().sessions.s1;
  expect(sess.messages).toHaveLength(1);
  expect(sess.messages[0].timestamp).toBe(1789000007);
  expect(sess.messages[0].content).toEqual(content);
  expect(sess.messages[0]._steer_id).toBe('q1');
  expect(sess.pendingSteers).toBeNull();
});

test('handleWsUserMessage appends a prompt sent from another client', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [] } } });

  handleWsUserMessage('s1', { msg_id: 'm1', timestamp: 1789000008, text: 'dictado desde el móvil' });

  const messages = store.get().sessions.s1.messages;
  expect(messages).toHaveLength(1);
  expect(messages[0].role).toBe('user');
  expect(messages[0]._msg_id).toBe('m1');
  expect(messages[0].timestamp).toBe(1789000008);
  expect(messages[0].content).toEqual([{ type: 'text', text: 'dictado desde el móvil' }]);
});

test('handleWsMessageEnd keeps the server timestamp on a live assistant turn', () => {
  seedSession('s1');
  handleWsMessageEnd('s1', 'terminado', 'a1', 1789000010);

  const message = store.get().sessions.s1.messages[0];
  expect(message).toMatchObject({ role: 'assistant', _msg_id: 'a1', timestamp: 1789000010 });
  expect(projectStream(store.get().sessions.s1)[0].time).toBe(1789000010);
});

test('a message_end without text (stream=2) keeps what was streamed', () => {
  const original = globalThis.requestAnimationFrame;
  globalThis.requestAnimationFrame = () => 1;
  try {
    seedSession('s1');
    handleWsMessageStart('s1');
    handleWsTextDelta('s1', 'Looking at ');
    handleWsTextDelta('s1', 'the file.');
    handleWsToolCallStart('s1', { tool_call_id: 't1', tool_name: 'read' });
    handleWsTextDelta('s1', 'Done: it ');
    handleWsTextDelta('s1', 'works.');
    handleWsMessageEnd('s1', '', 'a1', 1789000012);
    const texts = store.get().sessions.s1.messages
      .filter(m => m.role === 'assistant')
      .map(m => m.content[0].text);
    expect(texts).toEqual(['Looking at the file.', 'Done: it works.']);
    expect(store.get().sessions.s1.streamingText).toBeNull();
  } finally {
    globalThis.requestAnimationFrame = original;
  }
});

test('an interrupted partial stays visible through run_end and a repeated message_end', () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, streamingText: 'partial from A' } } });
  const text = 'partial from A\n(stopped: the model was changed)';
  handleWsMessageEnd('s1', text, 'partial-a', 1789000011);
  handleWsRunEnd('s1', { has_error: true }, 10);
  handleWsMessageEnd('s1', text, 'partial-a', 1789000011);
  const sess = store.get().sessions.s1;
  expect(sess.streamingText).toBeNull();
  expect(sess.messages).toHaveLength(1);
  expect(sess.messages[0]).toMatchObject({ role: 'assistant', _msg_id: 'partial-a', content: [{ type: 'text', text }] });
});

test('secret batch delivery uses trusted metadata and never renders the backend note text', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [] } } });
  const text = 'A secret batch is available in /tmp/moa-secrets-42/batch-a (aliases: db-produccion, api-key). Install each secret where its relevant client expects it, then delete these files. Never print a value or copy one into the repository or into a command that would echo it.';

  handleWsUserMessage('s1', { msg_id: 'secret-1', text, custom: {
    source: 'secret_batch', secret_aliases: ['db-produccion', 'api-key'],
  } });

  expect(store.get().sessions.s1.messages).toEqual([{
    _type: 'secret_batch', _msg_id: 'secret-1', aliases: ['db-produccion', 'api-key'],
  }]);
  expect(JSON.stringify(store.get().sessions.s1.messages)).not.toContain('/tmp/moa-secrets');
});

test('ordinary text that resembles a secret note stays a user message', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [] } } });
  const text = 'A secret batch is available in /tmp with space (aliases: db). Install each secret where its relevant client expects it, then delete these files. Never print a value or copy one into the repository or into a command that would echo it.';

  handleWsUserMessage('s1', { msg_id: 'ordinary', text });

  expect(store.get().sessions.s1.messages[0]).toMatchObject({ role: 'user', _msg_id: 'ordinary' });
});

test('handleWsUserMessage dedups against the optimistic echo by MsgID', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [
    { role: 'user', _msg_id: 'm1', content: [{ type: 'text', text: 'ya pintado' }] },
  ] } } });

  handleWsUserMessage('s1', { msg_id: 'm1', timestamp: 1789000009, text: 'ya pintado' });

  expect(store.get().sessions.s1.messages).toHaveLength(1);
  expect(store.get().sessions.s1.messages[0].timestamp).toBe(1789000009);
});

test('handleWsUserMessage keeps the content blocks of a send with attachments', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [] } } });

  const content = [
    { type: 'image', attachment_id: 'a1', mime_type: 'image/png' },
    { type: 'text', text: 'mira esto' },
  ];
  handleWsUserMessage('s1', { msg_id: 'm2', content });

  expect(store.get().sessions.s1.messages[0].content).toEqual(content);
});

test('model-facing subagent completion user/steer notifications are hidden while structured lifecycle owns presentation', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [] } } });
  handleWsSubagentStart('s1', { job_id: 'live', task: 'inspect', model: 'm', async: true });
  const text = '[subagent completed] Job live finished.\nTask: inspect\n\nResult:\nmodel notification';

  handleWsSteer('s1', { id: 'notification', msg_id: 'steer-notification', text });
  expect(store.get().sessions.s1.messages).toHaveLength(0);
  expect(store.get().sessions.s1.pendingSteers).toBeNull();

  handleWsUserMessage('s1', { msg_id: 'user-notification', text });
  expect(store.get().sessions.s1.messages).toHaveLength(0);

  handleWsSubagentEnd('s1', { job_id: 'live', status: 'completed', result: 'structured result', finished_at_ms: 20 });
  expect(store.get().sessions.s1.messages).toHaveLength(1);
  expect(store.get().sessions.s1.messages[0]).toMatchObject({ tool_call_id: 'subagent-live', result: 'structured result' });
});

test('persisted terminal outcomes restore chronologically by finished_at_ms', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [], subagents: [],
    // Deliberately newest-first, matching SubagentStore.List.
    subagent_outcomes: [
      { job_id: 'late', task: 'late', status: 'completed', result: 'late', finished_at_ms: 30 },
      { job_id: 'early', task: 'early', status: 'completed', result: 'early', finished_at_ms: 10 },
    ],
  });
  expect(store.get().sessions.s1.messages.map(m => m.tool_call_id)).toEqual(['subagent-early', 'subagent-late']);
});

test('persisted terminal outcomes insert before parent messages written after completion', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [
      { role: 'user', msg_id: 'before', timestamp: 10, content: [{ type: 'text', text: 'before child' }] },
      { role: 'assistant', msg_id: 'after', timestamp: 30, content: [{ type: 'text', text: 'after child' }] },
    ],
    subagents: [],
    subagent_outcomes: [{ job_id: 'waited', task: 'waited', status: 'completed', result: 'child result', finished_at_ms: 20_000 }],
  });
  const messages = store.get().sessions.s1.messages;
  expect(messages.map(m => m.tool_call_id || m._msg_id)).toEqual(['before', 'subagent-waited', 'after']);
});

test('async notification outcome uses the same completion position live and after reload', async () => {
  const rawHistory = [
    { role: 'user', msg_id: 'before', timestamp: 10, content: [{ type: 'text', text: 'before' }] },
    { role: 'user', msg_id: 'notification', timestamp: 30, custom: {
      source: 'subagent', subagent_job_id: 'async', subagent_task: 'async work',
      subagent_status: 'completed', subagent_result: 'notification result',
    }, content: [{ type: 'text', text: 'model delivery' }] },
    { role: 'assistant', msg_id: 'after', timestamp: 40, content: [{ type: 'text', text: 'after' }] },
  ];
  const outcome = { job_id: 'async', task: 'async work', status: 'completed', result: 'structured result', finished_at_ms: 20_000 };

  seedSession('live');
  setState({ sessions: { ...store.get().sessions, live: { id: 'live', messages: normalizeHistory(rawHistory), subagents: {} } } });
  handleWsSubagentStart('live', { job_id: 'async', task: 'async work', model: 'm', async: true });
  handleWsSubagentEnd('live', outcome);
  const liveOrder = store.get().sessions.live.messages.map(m => m.tool_call_id || m._msg_id);

  seedSession('reload');
  handleWsInit('reload', { messages: rawHistory, subagents: [], subagent_outcomes: [outcome] });
  const reloadOrder = store.get().sessions.reload.messages.map(m => m.tool_call_id || m._msg_id);

  expect(liveOrder).toEqual(['before', 'subagent-async', 'after']);
  expect(reloadOrder).toEqual(liveOrder);
});

test('handleWsSteersCanceled clears the shared queue on every client', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, pendingSteers: [
    { id: 'srv', text: 'queued' },
    { id: 'c-local', text: 'just typed' },
  ] } } });

  handleWsSteersCanceled('s1');

	expect(store.get().sessions.s1.pendingSteers).toBeNull();
});

test('handleWsSteersCanceled preserves steers admitted after the cancellation cut', async () => {
	seedSession('s1');
	setState({ sessions: { s1: { ...store.get().sessions.s1, pendingSteers: [
		{ id: 'discarded', text: 'old queue' },
		{ id: 'newer', text: 'arrived after cancel' },
	] } } });

	handleWsSteersCanceled('s1', ['discarded']);

	expect(store.get().sessions.s1.pendingSteers).toEqual([{ id: 'newer', text: 'arrived after cancel' }]);
});

test('handleWsCommandQueued appends a command chip and confirms an optimistic one by ID', async () => {
  seedSession('s1');
  // From another device: no local chip yet — append it.
  handleWsCommandQueued('s1', { id: 'cmd-1', raw: '/compact' });
  let steers = store.get().sessions.s1.pendingSteers;
  expect(steers).toHaveLength(1);
  expect(steers[0]).toMatchObject({ id: 'cmd-1', text: '/compact', command: true, confirmed: true });

  // Same device that already showed an optimistic (unconfirmed) chip: confirm,
  // don't duplicate.
  setState({ sessions: { s1: { ...store.get().sessions.s1, pendingSteers: [
    { id: 'cmd-2', text: '/model sonnet', command: true },
  ] } } });
  handleWsCommandQueued('s1', { id: 'cmd-2', raw: '/model sonnet' });
  steers = store.get().sessions.s1.pendingSteers;
  expect(steers).toHaveLength(1);
  expect(steers[0].confirmed).toBe(true);
});

test('handleWsCommandDequeued removes the command chip; a failure surfaces a toast', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, pendingSteers: [
    { id: 'cmd-1', text: '/compact', command: true, confirmed: true },
    { id: 'q2', text: 'keep me' },
  ] } } });

  // Executed at idle: chip gone, others kept, no toast.
  const before = getToasts().length;
  handleWsCommandDequeued('s1', { id: 'cmd-1', raw: '/compact', executed: true });
  let steers = store.get().sessions.s1.pendingSteers;
  expect(steers).toHaveLength(1);
  expect(steers[0].id).toBe('q2');
  expect(getToasts().length).toBe(before);

  // Failed permanently: chip gone AND an error toast is raised.
  handleWsCommandDequeued('s1', { id: 'q2', raw: '/bogus', executed: false, err: 'boom' });
  expect(store.get().sessions.s1.pendingSteers).toBeNull();
  expect(getToasts().length).toBe(before + 1);
});

test('mergeSteers carries command/images through a reconnect snapshot', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    state: 'running',
    pending_steers: [
      { id: 'cmd-1', text: '/compact', command: true },
      { id: 'm1', text: 'look at this', images: 2 },
    ],
  });
  const steers = store.get().sessions.s1.pendingSteers;
  expect(steers).toHaveLength(2);
  expect(steers[0]).toMatchObject({ id: 'cmd-1', command: true, confirmed: true });
  expect(steers[1]).toMatchObject({ id: 'm1', images: 2, command: false, confirmed: true });
});

test('mergeSteers keeps a task notice marked non-recallable', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    state: 'running',
    pending_steers: [{ id: 'n1', text: 'Task #1 done', non_recallable: true }, { id: 'm1', text: 'mine' }],
  });
  const [notice, mine] = store.get().sessions.s1.pendingSteers;
  expect(notice.non_recallable).toBe(true);
  expect(mine.non_recallable).toBe(false);
});

test('handleWsRunEnd keeps genuinely queued steers (mostrar la verdad)', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [], state: 'running', pendingSteers: [{ id: 'q1', text: 'do this next' }] } } });

  handleWsRunEnd('s1');

  const steers = store.get().sessions.s1.pendingSteers;
  expect(steers).toHaveLength(1);
  expect(steers[0].id).toBe('q1');
});




test('handleWsInit clears a stale compacting spinner from the snapshot', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, compacting: true } } });

  // Reconnect: the server's snapshot says no compaction is in progress.
  handleWsInit('s1', { messages: [] });

  expect(store.get().sessions.s1.compacting).toBe(false);
});

// Regression: a compaction still running at reconnect must restore
// the spinner from the snapshot.
test('handleWsInit restores an in-progress compacting spinner from the snapshot', async () => {
  seedSession('s1');
  handleWsInit('s1', { messages: [], compacting: true });

  expect(store.get().sessions.s1.compacting).toBe(true);
});

test('handleWsInit clears a stale auto-verify indicator from the snapshot', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, autoVerifying: true } } });

  // Reconnect: the verify ended while the client had no socket.
  handleWsInit('s1', { messages: [] });

  expect(store.get().sessions.s1.autoVerifying).toBe(false);
});

test('handleWsInit restores an auto-verify still in progress from the snapshot', async () => {
  seedSession('s1');

  handleWsInit('s1', { messages: [], auto_verifying: true });

  expect(store.get().sessions.s1.autoVerifying).toBe(true);
});

// Regression: a reconnect during generation must restore the whole
// streamed-so-far reply from the snapshot, not start from the next delta.
test('handleWsInit restores the in-flight streamed reply from the snapshot', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    streaming_text: 'partial reply',
    streaming_thinking: 'partial thought',
  });

  expect(store.get().sessions.s1.streamingText).toBe('partial reply');
  expect(store.get().sessions.s1.thinkingText).toBe('partial thought');
});

// A reconnect when nothing is streaming must leave the buffers empty (null),
// not carry stale streaming text over from a previous connection.
test('handleWsInit clears streaming buffers when nothing is in flight', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, streamingText: 'stale', thinkingText: 'stale' } } });

  handleWsInit('s1', { messages: [] });

  expect(store.get().sessions.s1.streamingText).toBe(null);
  expect(store.get().sessions.s1.thinkingText).toBe(null);
});

// Regression: persisted goal-lifecycle markers (role "goal") must
// rebuild as system lines so a reopened conversation shows the goal record.
test('normalizeHistory renders role "goal" markers as system lines', async () => {
  const out = normalizeHistory([
    { role: 'goal', custom: { goal: true, phase: 'start' }, content: [{ type: 'text', text: '🎯 Goal started: ship it' }] },
    { role: 'assistant', msg_id: 'a1', content: [{ type: 'text', text: 'working' }] },
    { role: 'goal', custom: { goal: true, phase: 'iteration' }, content: [{ type: 'text', text: '🎯 Goal iteration 1 — not done yet\nkeep going' }] },
    { role: 'goal', custom: { goal: true, phase: 'end' }, content: [{ type: 'text', text: '🎯 Goal ended: objective met' }] },
  ]);
  const systems = out.filter(m => m._type === 'system');
  expect(systems).toHaveLength(3);
  expect(systems[0].text).toContain('Goal started');
  expect(systems[1].text).toContain('iteration 1');
  expect(systems[2].text).toContain('Goal ended');
});

test('normalizeHistory preserves the durable compaction marker contract', () => {
  const [marker] = normalizeHistory([{
    role: 'session_event', msg_id: 'compact-entry',
    content: [{ type: 'text', text: '✂ Context compacted (24K tokens summarized)' }],
    custom: {
      type: 'compaction_marker', summary: 'Keep the plan.', tokens_before: 24236,
      read_files: ['a.go'], modified_files: ['b.go'],
    },
  }]);
  expect(marker).toEqual({
    _type: 'compaction_marker', _msg_id: 'compact-entry', timestamp: undefined,
    summary: 'Keep the plan.', tokensBefore: 24236, readFiles: ['a.go'], modifiedFiles: ['b.go'],
  });
});

test('live compact command appends the same durable marker shape as persisted history', () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [] } } });
  const raw = {
    role: 'session_event', msg_id: 'compact-entry', content: [{ type: 'text', text: '✂ Context compacted' }],
    custom: { type: 'compaction_marker', summary: 'Keep the plan.', tokens_before: 24000, read_files: ['a.go'], modified_files: ['b.go'] },
  };
  handleWsCommand('s1', { command: 'compact', messages: [raw] });
  expect(store.get().sessions.s1.messages).toEqual(normalizeHistory([raw]));
});

test('live compact command without a durable marker waits for history instead of inventing a transient system line', () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [] } } });
  handleWsCommand('s1', { command: 'compact', messages: [] });
  expect(store.get().sessions.s1.messages).toEqual([]);
});

test('live compaction end appends the durable marker normalized like init history', () => {
  seedSession('s1');
  const raw = {
    role: 'session_event', msg_id: 'compact-entry', content: [{ type: 'text', text: '✂ Context compacted' }],
    custom: { type: 'compaction_marker', summary: 'Keep the plan.', tokens_before: 24000, read_files: ['a.go'], modified_files: ['b.go'] },
  };
  handleWsCompactionEnd('s1', { marker: raw });
  expect(store.get().sessions.s1.messages).toEqual(normalizeHistory([raw]));
  expect(projectStream(store.get().sessions.s1).find(block => block.kind === 'compaction')).toMatchObject({ id: 'compaction-compact-entry-0', summary: 'Keep the plan.' });
});

test('init after a live compaction marker keeps exactly one durable card', () => {
  seedSession('s1');
  const raw = {
    role: 'session_event', msg_id: 'compact-entry', content: [{ type: 'text', text: '✂ Context compacted' }],
    custom: { type: 'compaction_marker', summary: 'Keep the plan.', tokens_before: 24000 },
  };
  handleWsCompactionEnd('s1', { marker: raw });
  handleWsInit('s1', { messages: [raw], subagents: [] });
  const cards = projectStream(store.get().sessions.s1).filter(block => block.kind === 'compaction');
  expect(cards).toHaveLength(1);
  expect(cards[0].id).toBe('compaction-compact-entry-0');
});

test('a compaction end without marker remains safe until init supplies the durable card', () => {
  seedSession('s1');
  const raw = {
    role: 'session_event', msg_id: 'compact-entry', content: [{ type: 'text', text: '✂ Context compacted' }],
    custom: { type: 'compaction_marker', summary: 'Keep the plan.', tokens_before: 24000 },
  };
  handleWsCompactionEnd('s1', {});
  expect(store.get().sessions.s1.messages).toEqual([]);
  handleWsInit('s1', { messages: [raw], subagents: [] });
  expect(projectStream(store.get().sessions.s1).filter(block => block.kind === 'compaction')).toHaveLength(1);
});

const bgState = (job_id, revision, active, waiting = false) => ({ job_id, revision, active, waiting });

test('background compaction state applies only newer revisions', () => {
  seedSession('s1');
  handleWsBackgroundCompactionState('s1', bgState(2, 5, true));
  handleWsBackgroundCompactionState('s1', bgState(1, 4, false));
  expect(store.get().sessions.s1.backgroundCompaction).toEqual({ jobId: 2, revision: 5, active: true, waiting: false });
  handleWsBackgroundCompactionState('s1', bgState(2, 6, false));
  expect(store.get().sessions.s1.backgroundCompaction.active).toBe(false);
});

test('a snapshot replaces the background state, and its absence clears a cached one', () => {
  seedSession('s1');
  handleWsBackgroundCompactionState('s1', bgState(2, 9, true, true));
  handleWsInit('s1', { messages: [], subagents: [], background_compaction: bgState(1, 1, true) });
  expect(store.get().sessions.s1.backgroundCompaction).toEqual({ jobId: 1, revision: 1, active: true, waiting: false });
  handleWsInit('s1', { messages: [], subagents: [] });
  expect(store.get().sessions.s1.backgroundCompaction).toBe(null);
});

test('a background compaction end keeps the foreground flag but still adds its marker', () => {
  seedSession('s1');
  const raw = {
    role: 'session_event', msg_id: 'compact-entry', content: [{ type: 'text', text: '✂ Context compacted' }],
    custom: { type: 'compaction_marker', summary: 'Keep the plan.', tokens_before: 24000 },
  };
  setState({ sessions: { s1: { ...store.get().sessions.s1, compacting: true } } });
  handleWsCompactionEnd('s1', { background: true, marker: raw });
  expect(store.get().sessions.s1.compacting).toBe(true);
  expect(store.get().sessions.s1.messages).toEqual(normalizeHistory([raw]));
  handleWsCompactionEnd('s1', {});
  expect(store.get().sessions.s1.compacting).toBe(false);
});

test('a run end keeps the background summary indicator', () => {
  seedSession('s1');
  handleWsBackgroundCompactionState('s1', bgState(1, 1, true));
  handleWsRunEnd('s1', {}, 0);
  expect(store.get().sessions.s1.backgroundCompaction.active).toBe(true);
});

// Bug #7 parity: a fresh goal activation shows a live "start" line (matching the
// persisted marker rendered on reopen); a re-announcement must not duplicate it.
test('handleWsGoalChange adds a live start line once on fresh activation', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, messages: [] } } });

  handleWsGoalChange('s1', { active: true, objective: 'ship it', iteration: 0 });
  let msgs = store.get().sessions.s1.messages;
  expect(msgs).toHaveLength(1);
  expect(msgs[0]._type).toBe('system');
  expect(msgs[0].text).toContain('Goal started');

  // A later goal_change echo (already active, or iteration > 0) must not re-add.
  handleWsGoalChange('s1', { active: true, objective: 'ship it', iteration: 1 });
  msgs = store.get().sessions.s1.messages;
  expect(msgs).toHaveLength(1);
});

// Parity with the TUI "verifying…" status: goal_verify toggles a flag the
// TaskBar pill reads, and it's cleared when the goal ends.
test('handleWsGoalVerify toggles goalVerifying', async () => {
  seedSession('s1');
  setState({ sessions: { s1: { ...store.get().sessions.s1, goalActive: true } } });

  handleWsGoalVerify('s1', { active: true, iteration: 2 });
  expect(store.get().sessions.s1.goalVerifying).toBe(true);

  handleWsGoalVerify('s1', { active: false, iteration: 2 });
  expect(store.get().sessions.s1.goalVerifying).toBe(false);
});

import { getToasts } from './notifications.js';

// Bug: an OpenAI usage-limit (429) ends the run in the "error" state. The web
// must surface the reason (parity with the TUI's run-end error block), not stay
// silent. The session is kept visible so the focused-tile path runs (no
// navigator-dependent attention notification).
test('handleWsStateChange surfaces a quota error as a toast', async () => {
  setState({ sessions: { s1: { id: 's1', state: 'running', subagents: {} } }, isMobile: true, activeSession: 's1' });
  const before = getToasts().length;

  handleWsStateChange('s1', { state: 'error', error: 'openai quota exceeded: The usage limit has been reached (resets in 2h 36m)' });

  const toasts = getToasts();
  expect(toasts.length).toBe(before + 1);
  const t = toasts[toasts.length - 1];
  expect(t.title).toBe('Usage limit reached');
  expect(t.detail).toContain('resets in 2h 36m');
});

// A clean idle end must NOT produce an error toast.
test('handleWsStateChange does not toast on a normal idle end', async () => {
  setState({ sessions: { s1: { id: 's1', state: 'running', subagents: {} } }, isMobile: true, activeSession: 's1' });
  const before = getToasts().length;
  handleWsStateChange('s1', { state: 'idle' });
  expect(getToasts().length).toBe(before);
});

// A failed /compact settles through the state machine (the bus transitions to
// error before publishing its terminal event), so it reaches the client as a
// plain error state_change. Blaming "Run failed" hid what actually broke: the
// previous compacting flag names it, and it stays a SINGLE toast.
test('handleWsStateChange names a failed compaction in its toast', async () => {
  setState({
    sessions: { s1: { id: 's1', state: 'running', compacting: true, subagents: {} } },
    isMobile: true,
    activeSession: 's1',
  });
  const before = getToasts().length;

  handleWsStateChange('s1', { state: 'error', error: 'summarizer unavailable' });

  const toasts = getToasts();
  expect(toasts.length).toBe(before + 1);
  const t = toasts[toasts.length - 1];
  expect(t.title).toBe('Compaction failed');
  expect(t.detail).toBe('summarizer unavailable');
});

// A background summary that fails ends with compaction_end{background,error}
// and no separate error event, so this is the only place the owner can learn
// of it. It must not touch the manual compaction flag or the background state.
test('a failed background compaction toasts for its own session and changes no state', async () => {
  const bg = { jobId: 3, revision: 7, active: true, waiting: false };
  setState({
    sessions: { s1: { id: 's1', state: 'idle', compacting: true, backgroundCompaction: bg, messages: [], subagents: {} } },
    isMobile: true,
    activeSession: 's1',
  });
  const before = getToasts().length;

  handleWsCompactionEnd('s1', { background: true, error: 'storage unavailable', marker: null });

  const toasts = getToasts();
  expect(toasts.length).toBe(before + 1);
  const t = toasts[toasts.length - 1];
  expect(t.title).toBe('Compaction failed');
  expect(t.detail).toBe('storage unavailable');
  expect(t.sessionId).toBe('s1');
  const sess = store.get().sessions.s1;
  expect(sess.compacting).toBe(true);
  expect(sess.backgroundCompaction).toEqual(bg);
  expect(sess.messages).toEqual([]);
});

// Without a compaction in flight the generic run wording is unchanged.
test('handleWsStateChange keeps the generic run failure title outside a compaction', async () => {
  setState({
    sessions: { s1: { id: 's1', state: 'running', compacting: false, subagents: {} } },
    isMobile: true,
    activeSession: 's1',
  });
  handleWsStateChange('s1', { state: 'error', error: 'tool exploded' });
  const toasts = getToasts();
  expect(toasts[toasts.length - 1].title).toBe('Run failed');
});

test('handleWsBashComplete adds a bash card to the chat', async () => {
  setState({ sessions: { s1: { id: 's1', subagents: {}, messages: [] } } });
  handleWsBashComplete('s1', { job_id: 'bash-1', command: 'sleep 5; echo done', status: 'completed', text: '[bash job completed] Job bash-1 finished.\nCommand: sleep 5; echo done\n\nOutput:\ndone' });
  const msgs = store.get().sessions.s1.messages;
  const card = msgs[msgs.length - 1];
  expect(card._type).toBe('tool_start');
  expect(card.tool_name).toBe('bash');
  expect(card.status).toBe('done');
  expect(card.args.command).toBe('sleep 5; echo done');
});

test('owned async bash stays in its subagent transcript, not the root dock or ledger', async () => {
  seedSession('s1');
  handleWsSubagentStart('s1', { job_id: 'child-1', task: 'Inspect', model: 'm', async: true });
  handleWsBashJobStart('s1', {
    job_id: 'bash-1', owner_agent_id: 'child-1', command: 'go test ./...', cwd: '/work', status: 'running',
  });
  handleWsBashJobEnd('s1', {
    job_id: 'bash-1', owner_agent_id: 'child-1', status: 'completed', output: 'ok\n',
  });
  handleWsBashComplete('s1', {
    job_id: 'bash-1', owner_agent_id: 'child-1', command: 'go test ./...', status: 'completed', text: 'Bash completed',
  });

  const session = store.get().sessions.s1;
  expect(session.subagents['bash-1']).toBeUndefined();
  expect(session.subagents['child-1'].messages).toContainEqual(expect.objectContaining({
    tool_call_id: 'bash-1', tool_name: 'bash', status: 'done', result: 'ok\n',
  }));
  expect(session.messages || []).toEqual([]);
  expect(liveTrayAgents(session).filter(chip => chip.kind === 'bash')).toEqual([]);
});

test('root async bash remains a root dock job and completion ledger card', async () => {
  seedSession('s1');
  handleWsBashJobStart('s1', { job_id: 'bash-1', command: 'go test ./...', cwd: '/work', status: 'running' });
  let session = store.get().sessions.s1;
  expect(liveTrayAgents(session)).toContainEqual(expect.objectContaining({ id: 'bash-1', kind: 'bash' }));

  handleWsBashJobEnd('s1', { job_id: 'bash-1', status: 'completed', output: 'ok\n' });
  handleWsBashComplete('s1', { job_id: 'bash-1', command: 'go test ./...', status: 'completed', text: 'Bash completed' });
  session = store.get().sessions.s1;
  expect(session.messages).toContainEqual(expect.objectContaining({ tool_call_id: 'bash-complete-bash-1', tool_name: 'bash' }));
});

test('init routes an owned bash snapshot into its subagent transcript', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    subagents: [{ job_id: 'child-1', task: 'Inspect', model: 'm', status: 'running', async: true }],
    bash_jobs: [{ job_id: 'bash-1', owner_agent_id: 'child-1', command: 'go test ./...', cwd: '/work', status: 'running', output: 'live\n' }],
  });
  const session = store.get().sessions.s1;
  expect(session.subagents['bash-1']).toBeUndefined();
  expect(session.subagents['child-1'].messages).toContainEqual(expect.objectContaining({
    tool_call_id: 'bash-1', tool_name: 'bash', streamingResult: 'live\n',
  }));
  expect(liveTrayAgents(session).filter(chip => chip.kind === 'bash')).toEqual([]);
});

test('init retains a terminal bash owner so its result stays under that child', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    subagents: [{
      job_id: 'child-1', task: 'Inspect', model: 'm', status: 'completed', async: true,
      messages: [{ role: 'assistant', content: [{ type: 'text', text: 'Inspection complete.' }] }],
    }],
    bash_jobs: [{ job_id: 'bash-1', owner_agent_id: 'child-1', command: 'go test ./...', cwd: '/work', status: 'running', output: 'live\n' }],
  });

  let session = store.get().sessions.s1;
  expect(session.subagents['child-1']).toMatchObject({ task: 'Inspect', model: 'm', status: 'completed' });
  expect(session.subagents['child-1'].messages).toContainEqual(expect.objectContaining({
    tool_call_id: 'bash-1', tool_name: 'bash', streamingResult: 'live\n',
  }));
  expect(session.messages).toEqual([]);
  expect(liveTrayAgents(session)).toEqual([]);

  handleWsBashJobEnd('s1', {
    job_id: 'bash-1', owner_agent_id: 'child-1', status: 'completed', output: 'ok\n',
  });
  session = store.get().sessions.s1;
  expect(session.subagents['child-1'].status).toBe('completed');
  expect(session.subagents['child-1'].messages).toContainEqual(expect.objectContaining({
    tool_call_id: 'bash-1', status: 'done', result: 'ok\n',
  }));
  expect(liveTrayAgents(session)).toEqual([]);
});

test('a start-before-subagent placeholder becomes terminal when its bash ends', async () => {
  seedSession('s1');
  handleWsBashJobStart('s1', {
    job_id: 'bash-1', owner_agent_id: 'child-1', command: 'go test ./...', status: 'running',
  });
  expect(store.get().sessions.s1.subagents['child-1']).toMatchObject({
    status: 'running', syntheticOwnedBashOwner: true,
  });

  handleWsBashJobEnd('s1', {
    job_id: 'bash-1', owner_agent_id: 'child-1', status: 'completed', output: 'ok\n',
  });
  const owner = store.get().sessions.s1.subagents['child-1'];
  expect(owner.status).toBe('completed');
  expect(owner.messages).toContainEqual(expect.objectContaining({ tool_call_id: 'bash-1', status: 'done', result: 'ok\n' }));
  expect(liveTrayAgents(store.get().sessions.s1)).toEqual([]);
});

test('normalizeHistory carries the job ID the subagent tool recorded on its result', async () => {
  const raw = [
    { role: 'assistant', msg_id: 'a1', content: [{ type: 'tool_call', tool_call_id: 'toolu_1', tool_name: 'subagent', arguments: { task: 'work' } }] },
    { role: 'tool_result', tool_call_id: 'toolu_1', custom: { subagent_job_id: 'sa-1' }, content: [{ type: 'text', text: 'done' }] },
  ];
  const out = normalizeHistory(raw);
  expect(out[0]).toEqual(expect.objectContaining({ tool_name: 'subagent', subagentJobId: 'sa-1' }));
});

test('normalizeHistory recovers a completed subagent job ID from its notification', async () => {
  const raw = [{
    role: 'user',
    content: [{ type: 'text', text: '[subagent completed] Job sa-9 finished.\nTask: review\nwith reproduction steps\n\nResult (truncated — use subagent_status for full output):\nlast line' }],
  }];
  const out = normalizeHistory(raw);
  expect(out[0]).toEqual(expect.objectContaining({
    tool_name: 'subagent', tool_call_id: 'subagent-sa-9', subagentJobId: 'sa-9',
    args: { task: 'review\nwith reproduction steps' }, result: 'last line',
  }));
});

test('normalizeHistory reloads a bash_job custom notification as a bash card', async () => {
  const raw = [{
    role: 'user',
    custom: { source: 'bash_job', bash_command: 'make build', bash_status: 'completed' },
    content: [{ type: 'text', text: '[bash job completed] Job bash-9 finished.\nCommand: make build\n\nOutput:\nok' }],
  }];
  const out = normalizeHistory(raw);
  expect(out.length).toBe(1);
  expect(out[0]._type).toBe('tool_start');
  expect(out[0].tool_name).toBe('bash');
  expect(out[0].args.command).toBe('make build');
  expect(out[0].status).toBe('done');
});

test('normalizeHistory reloads a prefix-based bash notification (no custom)', async () => {
  const raw = [{
    role: 'user',
    content: [{ type: 'text', text: '[bash job failed] Job bash-2 failed.\nCommand: false\nOutput:\nboom' }],
  }];
  const out = normalizeHistory(raw);
  expect(out[0]._type).toBe('tool_start');
  expect(out[0].tool_name).toBe('bash');
  expect(out[0].args.command).toBe('false');
  expect(out[0].status).toBe('error');
});

import { handleWsRateLimit } from './ws-handlers.js';

test('handleWsRateLimit stores OpenAI usage globally without touching Anthropic', async () => {
  setState({
    sessions: { s1: { id: 's1', provider: 'openai', subagents: {} } },
    usage: { available: true, five_hour: { utilization: 10 }, seven_day: { utilization: 20 } },
  });

  handleWsRateLimit('s1', { five_hour_pct: 40, seven_day_pct: 51, on_overage: false });

  const sess = store.get().sessions.s1;
  expect(sess.rlFiveHourPct).toBe(40);
  expect(sess.rlSevenDayPct).toBe(51);
  expect(store.get().usage.providers.openai.five_hour.utilization).toBe(40);
  expect(store.get().usage.providers.openai.seven_day.utilization).toBe(51);
  // Anthropic's legacy global snapshot must be untouched by an OpenAI session.
  expect(store.get().usage.five_hour.utilization).toBe(10);
  expect(store.get().usage.seven_day.utilization).toBe(20);
});

test('handleWsRateLimit patches the global snapshot for Anthropic sessions', async () => {
  setState({
    sessions: { s1: { id: 's1', provider: 'anthropic', subagents: {} } },
    usage: { available: true, five_hour: { utilization: 10 }, seven_day: { utilization: 20 } },
  });

  handleWsRateLimit('s1', { five_hour_pct: 40, seven_day_pct: 51, on_overage: false });

  expect(store.get().usage.five_hour.utilization).toBe(40);
  expect(store.get().usage.seven_day.utilization).toBe(51);
  expect(store.get().sessions.s1.rlFiveHourPct).toBe(40);
});

test('handleWsRateLimit ignores unknown windows (pct < 0)', async () => {
  setState({
    sessions: { s1: { id: 's1', provider: 'openai', subagents: {} } },
    usage: null,
  });

  handleWsRateLimit('s1', { five_hour_pct: 40, seven_day_pct: -1, on_overage: false });

  const sess = store.get().sessions.s1;
  expect(sess.rlFiveHourPct).toBe(40);
  expect(sess.rlSevenDayPct).toBeUndefined();
  expect(store.get().usage.providers.openai.five_hour.utilization).toBe(40);
  expect(store.get().usage.providers.openai.seven_day).toBeUndefined();
});

test('handleWsRateLimit isolates providers in a mixed layout', async () => {
  setState({
    sessions: {
      a: { id: 'a', provider: 'anthropic', subagents: {} },
      o: { id: 'o', provider: 'openai', subagents: {} },
    },
    usage: { available: true, five_hour: { utilization: 5 }, seven_day: { utilization: 6 } },
  });

  // OpenAI updates its provider-qualified global snapshot, not Anthropic's.
  handleWsRateLimit('o', { five_hour_pct: 80, seven_day_pct: 90, on_overage: false });
  expect(store.get().sessions.o.rlFiveHourPct).toBe(80);
  expect(store.get().usage.five_hour.utilization).toBe(5);
  expect(store.get().usage.providers.openai.five_hour.utilization).toBe(80);

  // Anthropic patches its global snapshot; OpenAI's provider data stays put.
  handleWsRateLimit('a', { five_hour_pct: 30, seven_day_pct: 40, on_overage: false });
  expect(store.get().usage.five_hour.utilization).toBe(30);
  expect(store.get().usage.providers.openai.five_hour.utilization).toBe(80);
  expect(store.get().sessions.o.rlFiveHourPct).toBe(80);
  expect(store.get().sessions.a.rlFiveHourPct).toBe(30);
});

// A model switch (config-while-running) applies at the next request boundary,
// not instantly: a header from the request still in flight under the OLD
// provider can arrive after the session has already moved to the new one.
// data.provider names who actually answered. The PER-SESSION meter must gate
// on the session's current provider (a stale header must not paint this
// session's own widget with the wrong provider's numbers), but the GLOBAL
// account-wide snapshot is not session-scoped: it is still a legitimate
// reading for the provider that sent it and must be routed there regardless
// of what this session is showing right now.
test('handleWsRateLimit routes a stale openai header to the global snapshot but not this session\'s meter (post openai->anthropic switch)', async () => {
  setState({
    sessions: { s1: { id: 's1', provider: 'anthropic', subagents: {} } },
    usage: { available: true, five_hour: { utilization: 10 }, seven_day: { utilization: 20 } },
  });

  // Session already switched to anthropic; this header is from the openai
  // request that was in flight before the switch.
  handleWsRateLimit('s1', { provider: 'openai', five_hour_pct: 99, seven_day_pct: 98, on_overage: false });

  const sess = store.get().sessions.s1;
  // This session's own meter (now anthropic) is untouched by the stale openai header.
  expect(sess.rlFiveHourPct).toBeUndefined();
  expect(sess.rlSevenDayPct).toBeUndefined();
  expect(store.get().usage.five_hour.utilization).toBe(10);
  // The global openai snapshot still legitimately receives it.
  expect(store.get().usage.providers.openai.five_hour.utilization).toBe(99);
  expect(store.get().usage.providers.openai.seven_day.utilization).toBe(98);
});

test('handleWsRateLimit routes a stale anthropic header to the global snapshot but not this session\'s meter (post anthropic->openai switch)', async () => {
  setState({
    sessions: { s1: { id: 's1', provider: 'openai', subagents: {} } },
    usage: { available: true, five_hour: { utilization: 10 }, seven_day: { utilization: 20 } },
  });

  // Session already switched to openai; this header is from the anthropic
  // request that was in flight before the switch.
  handleWsRateLimit('s1', { provider: 'anthropic', five_hour_pct: 1, seven_day_pct: 2, on_overage: false });

  const sess = store.get().sessions.s1;
  // This session's own meter (now openai) is untouched by the stale anthropic header.
  expect(sess.rlFiveHourPct).toBeUndefined();
  expect(sess.rlSevenDayPct).toBeUndefined();
  // The (still anthropic-shaped) global snapshot legitimately receives it.
  expect(store.get().usage.five_hour.utilization).toBe(1);
  expect(store.get().usage.seven_day.utilization).toBe(2);
});


test('handleWsRateLimit still applies a header delayed past a second switch back', async () => {
  setState({
    sessions: { s1: { id: 's1', provider: 'openai', subagents: {} } },
    usage: { available: true, five_hour: { utilization: 10 }, seven_day: { utilization: 20 } },
  });

  // openai -> anthropic -> openai: a header for the FIRST openai request,
  // delayed until after both switches, matches the session's current
  // provider again and must be applied like any other current-provider header.
  handleWsRateLimit('s1', { provider: 'openai', five_hour_pct: 55, seven_day_pct: 66, on_overage: false });

  const sess = store.get().sessions.s1;
  expect(sess.rlFiveHourPct).toBe(55);
  expect(sess.rlSevenDayPct).toBe(66);
  expect(store.get().usage.providers.openai.five_hour.utilization).toBe(55);
});

test('handleWsRateLimit applies a provider-tagged header matching the current provider', async () => {
  setState({
    sessions: { s1: { id: 's1', provider: 'anthropic', subagents: {} } },
    usage: { available: true, five_hour: { utilization: 10 }, seven_day: { utilization: 20 } },
  });

  handleWsRateLimit('s1', { provider: 'anthropic', five_hour_pct: 40, seven_day_pct: 51, on_overage: false });

  expect(store.get().usage.five_hour.utilization).toBe(40);
  expect(store.get().sessions.s1.rlFiveHourPct).toBe(40);
});

test('handleWsRateLimit trusts a providerless event as before (legacy server)', async () => {
  setState({
    sessions: { s1: { id: 's1', provider: 'openai', subagents: {} } },
    usage: { available: true, five_hour: { utilization: 10 }, seven_day: { utilization: 20 } },
  });

  handleWsRateLimit('s1', { five_hour_pct: 40, seven_day_pct: 51, on_overage: false });

  expect(store.get().sessions.s1.rlFiveHourPct).toBe(40);
  expect(store.get().usage.providers.openai.five_hour.utilization).toBe(40);
});

// --- Per-run logical token tally ---
test('handleWsRunTokens sets authoritative logical traffic totals', async () => {
  setState({ sessions: { s1: { id: 's1', subagents: {}, messages: [] } } });
  handleWsRunTokens('s1', { up: 1200, down: 300 });
  expect(store.get().sessions.s1.runTokensUp).toBe(1200);
  expect(store.get().sessions.s1.runTokensDown).toBe(300);
});

test('handleWsInit rehydrates run token totals', async () => {
  setState({ sessions: { s1: { id: 's1', subagents: {}, messages: [], runTokensUp: 99, runTokensDown: 88 } } });
  handleWsInit('s1', { messages: [], run_tokens_up: 1200, run_tokens_down: 300 });
  expect(store.get().sessions.s1.runTokensUp).toBe(1200);
  expect(store.get().sessions.s1.runTokensDown).toBe(300);
});

// --- Live MCP summary + panel re-fetch tick ---
import { handleWsMcpChange } from './ws-handlers.js';

test('handleWsMcpChange updates the summary and bumps mcpTick', async () => {
  setState({ sessions: { s1: { id: 's1', subagents: {}, messages: [] } } });
  handleWsMcpChange('s1', { total: 4, ready: 1, disabled: 1, unhealthy: 1, pending: 1, auth_required: 1 });
  const s = store.get().sessions.s1;
  expect(s.mcp).toEqual({ total: 4, ready: 1, disabled: 1, unhealthy: 1, pending: 1, auth_required: 1 });
  expect(s.mcpTick).toBe(1);
  // A second event increments the tick so an open panel re-fetches again.
  handleWsMcpChange('s1', { total: 3, ready: 2, disabled: 1, unhealthy: 0, pending: 0 });
  expect(store.get().sessions.s1.mcpTick).toBe(2);
  expect(store.get().sessions.s1.mcp.unhealthy).toBe(0);
  expect(store.get().sessions.s1.mcp.auth_required).toBe(0);
});

test('handleWsInit keeps the finished subagent being viewed', async () => {
  // The init snapshot lists live jobs only. Reconnecting (screen sleep, network
  // change) must not delete a finished transcript the reader has open, or the
  // subagent view bounces back to the parent mid-read.
  setState({ sessions: { s1: { id: 's1', messages: [], viewingSubagent: 'sa-done',
    subagents: { 'sa-done': { jobId: 'sa-done', status: 'completed', messages: [] } } } } });

  handleWsInit('s1', { messages: [], subagents: [{ job_id: 'sa-live', status: 'running' }] });

  const subs = store.get().sessions.s1.subagents;
  expect(subs['sa-done']).toBeTruthy();
  expect(subs['sa-live']).toBeTruthy();
});

test('handleWsInit does not resurrect finished subagents nobody is viewing', async () => {
  setState({ sessions: { s1: { id: 's1', messages: [], viewingSubagent: null,
    subagents: { 'sa-old': { jobId: 'sa-old', status: 'completed', messages: [] } } } } });

  handleWsInit('s1', { messages: [], subagents: [] });

  expect(store.get().sessions.s1.subagents['sa-old']).toBeUndefined();
});

test('handleWsInit prefers the server copy when the viewed job is still live', async () => {
  setState({ sessions: { s1: { id: 's1', messages: [], viewingSubagent: 'sa-1',
    subagents: { 'sa-1': { jobId: 'sa-1', status: 'running', task: 'stale' } } } } });

  handleWsInit('s1', { messages: [], subagents: [{ job_id: 'sa-1', status: 'running', task: 'fresh' }] });

  expect(store.get().sessions.s1.subagents['sa-1'].task).toBe('fresh');
});

test('handleWsInit keeps the finished bash job being read in its detail view', async () => {
  // A reconnect (mobile screen sleep) happens constantly while watching a long
  // job. Once the job ends the server stops listing it, and dropping its entry
  // would eject the reader back to the conversation mid-read.
  setState({ sessions: { s1: { id: 's1', messages: [], viewingBashJob: 'bash-1',
    subagents: { 'bash-1': { jobId: 'bash-1', kind: 'bash', status: 'completed', task: 'go test ./...', messages: [] } } } } });

  handleWsInit('s1', { messages: [], subagents: [], bash_jobs: [] });

  expect(store.get().sessions.s1.subagents['bash-1']).toBeTruthy();
});

test('handleWsInit rebuilds a live bash job being read from the snapshot output', async () => {
  // The accumulated output travels in the snapshot, so the detail view repaints
  // itself after a reconnect without any special casing in the component.
  setState({ sessions: { s1: { id: 's1', messages: [], viewingBashJob: 'bash-1',
    subagents: { 'bash-1': { jobId: 'bash-1', kind: 'bash', status: 'running', task: 'go test ./...', messages: [] } } } } });

  handleWsInit('s1', {
    messages: [],
    bash_jobs: [{ job_id: 'bash-1', command: 'go test ./...', cwd: '/work', status: 'running', output: 'compiling\n' }],
  });

  const view = bashJobView(store.get().sessions.s1, 'bash-1');
  expect(view.command).toBe('go test ./...');
  expect(view.lines).toEqual(['compiling']);
  expect(view.canCancel).toBe(true);
});

test('a bash job ending while it is being read settles terminal instead of vanishing', async () => {
  seedSession('s1');
  handleWsBashJobStart('s1', { job_id: 'bash-1', command: 'go test ./...', cwd: '/work', status: 'running' });
  setState({ sessions: { ...store.get().sessions, s1: { ...store.get().sessions.s1, viewingBashJob: 'bash-1' } } });

  handleWsBashJobEnd('s1', { job_id: 'bash-1', status: 'failed', output: 'FAIL\n' });

  const view = bashJobView(store.get().sessions.s1, 'bash-1');
  expect(view.terminal).toBe(true);
  expect(view.outcome).toBe('failed');
  expect(view.canCancel).toBe(false);
  expect(view.lines).toEqual(['FAIL']);
});

// ── live tool calls in the init snapshot ──────────────────────────────────
// Regression for "switch conversation and come back → the live row degrades to
// a generic 'Calling'": a tool call still generating args or still executing is
// in no message history, so the snapshot carries it separately.

test('handleWsInit rebuilds a live row for a tool that is still executing', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    live_tools: [{
      tool_call_id: 'tc1', tool_name: 'bash', args: { command: 'go test ./...' },
      status: 'running', started_at_ms: 1_700_000_000_000,
    }],
  });
  const rows = store.get().sessions.s1.messages.filter(m => m._type === 'tool_start');
  expect(rows).toHaveLength(1);
  // The real tool name is what keeps liveVerb off its 'Calling' fallback.
  expect(rows[0]).toMatchObject({
    tool_call_id: 'tc1', tool_name: 'bash', status: 'running',
    args: { command: 'go test ./...' }, startedAt: 1_700_000_000_000,
  });
  expect(liveVerb(rows[0].tool_name)).toBe('Running');
});

test('handleWsInit restores a tool call whose arguments are still streaming', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    live_tools: [{ tool_call_id: 'tc1', tool_name: 'edit', args: { path: 'pkg/serve/ws.go' }, status: 'generating' }],
  });
  const [row] = store.get().sessions.s1.messages.filter(m => m._type === 'tool_start');
  expect(row).toMatchObject({ tool_name: 'edit', status: 'generating', args: { path: 'pkg/serve/ws.go' } });
  expect(liveVerb(row.tool_name)).toBe('Editing');
});

test('handleWsInit does not duplicate a live tool already present in history', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [{
      role: 'assistant',
      content: [{ type: 'tool_call', tool_call_id: 'tc1', tool_name: 'bash', arguments: { command: 'sleep 120' } }],
    }],
    live_tools: [{ tool_call_id: 'tc1', tool_name: 'bash', args: { command: 'sleep 120' }, status: 'running', started_at_ms: 42 }],
  });
  const rows = store.get().sessions.s1.messages.filter(m => m._type === 'tool_start');
  expect(rows).toHaveLength(1);
  // The registry is authoritative for the live phase and the start anchor.
  expect(rows[0]).toMatchObject({ tool_call_id: 'tc1', status: 'running', startedAt: 42 });
});

// A quick call batched with a long wait ends first, but its result reaches
// history only when the batch is collected: the snapshot must restore it as
// finished, not as a running row with a ticking timer.
test('handleWsInit restores a call that ended ahead of its batch as finished', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [{
      role: 'assistant',
      content: [
        { type: 'tool_call', tool_call_id: 'tc1', tool_name: 'ls', arguments: { path: '.' } },
        { type: 'tool_call', tool_call_id: 'tc2', tool_name: 'subagent_wait', arguments: { job_id: 'sa-1' } },
      ],
    }],
    live_tools: [
      { tool_call_id: 'tc1', tool_name: 'ls', args: { path: '.' }, status: 'done', started_at_ms: 42 },
      { tool_call_id: 'tc2', tool_name: 'subagent_wait', args: { job_id: 'sa-1' }, status: 'running', started_at_ms: 43 },
    ],
  });
  const rows = store.get().sessions.s1.messages.filter(m => m._type === 'tool_start');
  expect(rows.map(r => r.status)).toEqual(['done', 'running']);
  const ledger = projectStream(store.get().sessions.s1)
    .flatMap(b => b.blocks || []).find(b => b.type === 'ledger');
  expect(ledger.rows).toHaveLength(1);
  expect(ledger.rows[0].live).toBeUndefined();
});

// Its result reaches history only with the whole batch, so a reconnect in
// between restores it from the registry: without it a send_file lost its
// download card and a sessions send stopped saying it was queued.
test('handleWsInit restores the result of a call that ended ahead of its batch', async () => {
  seedSession('s1');
  const sent = ['Sent a.md', JSON.stringify({ file_id: 'f1', name: 'a.md', size: 3, mime: 'text/markdown', url: '/api/sessions/s1/files/f1' })].join('\n');
  handleWsInit('s1', {
    messages: [{
      role: 'assistant',
      content: [
        { type: 'tool_call', tool_call_id: 'tc1', tool_name: 'send_file', arguments: { path: 'a.md' } },
        { type: 'tool_call', tool_call_id: 'tc2', tool_name: 'sessions', arguments: { action: 'send', session_id: 's2', text: 'go' } },
        { type: 'tool_call', tool_call_id: 'tc3', tool_name: 'subagent_wait', arguments: { job_id: 'sa-1' } },
      ],
    }],
    live_tools: [
      { tool_call_id: 'tc1', tool_name: 'send_file', status: 'done', result: sent },
      { tool_call_id: 'tc2', tool_name: 'sessions', status: 'done', result: 'Queued for s2 (it is working; it will read this at its next step).' },
      { tool_call_id: 'tc3', tool_name: 'subagent_wait', status: 'running' },
    ],
  });
  const blocks = projectStream(store.get().sessions.s1).flatMap(b => b.blocks || []);
  expect(blocks.find(b => b.type === 'file')).toBeTruthy();
  expect(blocks.find(b => b.type === 'session_message')).toMatchObject({ note: 'Queued' });
});

test('a terminal registry entry never overwrites a result already in history', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [
      { role: 'assistant', content: [{ type: 'tool_call', tool_call_id: 'tc1', tool_name: 'ls', arguments: { path: '.' } }] },
      { role: 'tool_result', tool_call_id: 'tc1', tool_name: 'ls', content: [{ type: 'text', text: 'a.go' }], is_error: true },
    ],
    live_tools: [{ tool_call_id: 'tc1', tool_name: 'ls', args: { path: '.' }, status: 'error', started_at_ms: 42 }],
  });
  const [row] = store.get().sessions.s1.messages.filter(m => m._type === 'tool_start');
  expect(row).toMatchObject({ status: 'error', result: 'a.go' });
});

// The same batch inside a subagent: opening the session mid-batch restored the
// child's quick calls as running, so their rows could not be opened.
test('handleWsInit restores a subagent call that ended ahead of its batch as finished, with its result', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    subagents: [{
      job_id: 'sa-1', task: 'inventory', model: 'luna', status: 'running', async: true,
      messages: [{
        role: 'assistant',
        content: [
          { type: 'tool_call', tool_call_id: 'tc1', tool_name: 'ls', arguments: { path: '.' } },
          { type: 'tool_call', tool_call_id: 'tc2', tool_name: 'bash', arguments: { command: 'sleep 90' } },
        ],
      }],
      live_tools: [{ tool_call_id: 'tc1', tool_name: 'ls', status: 'done', result: 'a.go\nb.go' }],
    }],
  });
  const rows = store.get().sessions.s1.subagents['sa-1'].messages.filter(m => m._type === 'tool_start');
  expect(rows.map(r => [r.tool_call_id, r.status, r.result])).toEqual([
    ['tc1', 'done', 'a.go\nb.go'],
    ['tc2', 'running', null],
  ]);
});

test('a live event arriving after the snapshot updates the restored row instead of duplicating it', async () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    live_tools: [{ tool_call_id: 'tc1', tool_name: 'edit', args: { path: 'a.go' }, status: 'generating', started_at_ms: 7 }],
  });
  handleWsToolStart('s1', { tool_call_id: 'tc1', tool_name: 'edit', args: { path: 'a.go', oldText: 'x' } });
  const rows = store.get().sessions.s1.messages.filter(m => m._type === 'tool_start');
  expect(rows).toHaveLength(1);
  expect(rows[0]).toMatchObject({ status: 'running', args: { path: 'a.go', oldText: 'x' }, startedAt: 7 });

  handleWsToolEnd('s1', { tool_call_id: 'tc1', tool_name: 'edit', result: 'ok', is_error: false });
  const after = store.get().sessions.s1.messages.filter(m => m._type === 'tool_start');
  expect(after).toHaveLength(1);
  expect(after[0].status).toBe('done');
});

// The live socket carries a stored-image reference, never bytes: the row keeps it
// so its detail can show what the tool returned without waiting for a reload.
test('tool_end keeps the stored image reference of the tool that returned a picture', () => {
  setState({ sessions: { s1: { id: 's1', subagents: {}, messages: [
    { _type: 'tool_start', tool_call_id: 'tc1', tool_name: 'read', status: 'running', result: null },
  ] } } });
  handleWsToolEnd('s1', {
    tool_call_id: 'tc1', tool_name: 'read', result: '',
    images: [{ type: 'image', attachment_id: 'att1', mime_type: 'image/png', attachment_size: 42 }],
  });
  expect(store.get().sessions.s1.messages[0].images).toEqual([{ attachment_id: 'att1', mime_type: 'image/png', attachment_size: 42 }]);
});

test('tool_end only completes the first matching tool call', () => {
  setState({ sessions: { s1: { id: 's1', subagents: {}, messages: [
    { _type: 'tool_start', tool_call_id: 'reused', tool_name: 'read', status: 'running', result: null },
    { _type: 'tool_start', tool_call_id: 'reused', tool_name: 'read', status: 'running', result: null },
  ] } } });
  handleWsToolEnd('s1', { tool_call_id: 'reused', result: 'first result', is_error: false });
  const rows = store.get().sessions.s1.messages;
  expect(rows[0]).toMatchObject({ status: 'done', result: 'first result' });
  expect(rows[1]).toMatchObject({ status: 'running', result: null });
});

test('handleWsInit without live tools leaves history untouched', async () => {
  seedSession('s1');
  handleWsInit('s1', { messages: [], subagents: [] });
  expect(store.get().sessions.s1.messages).toHaveLength(0);
});

// ── Reload duplication: the launch row and its child are ONE card ───────────
// The provider owns the tool_call_id, so custom.subagent_job_id is the only
// bridge from a launch row to the child it spawned. When the init projection
// dropped that key, every reload drew the launch acknowledgement as a second,
// orphan card next to the real outcome — the duplicate the owner sees always,
// whose Conversation button pointed at a job the server never knew.
function reloadedSubagentAgents(payload) {
  seedSession('s1');
  handleWsInit('s1', payload);
  return projectStream(store.get().sessions.s1)
    .flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
}

test('a reloaded async launch and its outcome are one card, not two', () => {
  const agents = reloadedSubagentAgents({
    messages: [
      { role: 'user', msg_id: 'u1', content: [{ type: 'text', text: 'go' }] },
      { role: 'assistant', msg_id: 'a1', content: [{ type: 'tool_call', tool_call_id: 'call_provider_1', tool_name: 'subagent', arguments: { task: 'Review ws.go', async: true } }] },
      {
        role: 'tool_result', msg_id: 'r1', tool_call_id: 'call_provider_1',
        custom: { subagent_job_id: 'sa-1' },
        content: [{ type: 'text', text: 'Subagent started in background.\nJob ID: sa-1\n' }],
      },
    ],
    subagents: [],
    subagent_outcomes: [{ job_id: 'sa-1', task: 'Review ws.go', status: 'completed', result: 'Looks good', async: true, finished_at_ms: 5000 }],
  });

  expect(agents).toEqual([expect.objectContaining({ id: 'sa-1', state: 'done', chip: 'Looks good', openable: true })]);
});

test('a reloaded sync launch and its outcome are one card, not two', () => {
  const agents = reloadedSubagentAgents({
    messages: [
      { role: 'user', msg_id: 'u1', content: [{ type: 'text', text: 'go' }] },
      { role: 'assistant', msg_id: 'a1', content: [{ type: 'tool_call', tool_call_id: 'call_provider_2', tool_name: 'subagent', arguments: { task: 'Analyze auth' } }] },
      {
        role: 'tool_result', msg_id: 'r2', tool_call_id: 'call_provider_2',
        custom: { subagent_job_id: 'sa-2' },
        content: [{ type: 'text', text: 'Status: completed\n\nResult:\nFound three issues' }],
      },
    ],
    subagents: [],
    subagent_outcomes: [{ job_id: 'sa-2', task: 'Analyze auth', status: 'completed', result: 'Found three issues', async: false, finished_at_ms: 5000 }],
  });

  expect(agents).toEqual([expect.objectContaining({ id: 'sa-2', state: 'done', openable: true })]);
});

// Non-regression: the ordinary live path must keep showing one card that
// UPDATES IN PLACE from running to its outcome. Breaking this to fix the
// duplicate would be worse than the duplicate.
test('a live async subagent stays one card that updates in place when it ends', () => {
  seedSession('s1');
  handleWsToolStart('s1', { tool_call_id: 'call_live_1', tool_name: 'subagent', args: { task: 'Review ws.go', async: true } });
  handleWsSubagentStart('s1', { job_id: 'sa-live', origin_tool_call_id: 'call_live_1', task: 'Review ws.go', model: 'm', async: true });
  handleWsToolEnd('s1', { tool_call_id: 'call_live_1', result: 'Subagent started in background.\nJob ID: sa-live\n' });

  // Running async work lives in the dock, so nothing is drawn inline yet.
  const running = store.get().sessions.s1;
  expect(projectStream(running).flatMap(b => (b.blocks || []).flatMap(i => i.agents || []))).toHaveLength(0);
  expect(liveTrayAgents(running)).toEqual([expect.objectContaining({ id: 'sa-live' })]);

  handleWsSubagentEnd('s1', { job_id: 'sa-live', status: 'completed', task: 'Review ws.go', result: 'Looks good', finished_at_ms: 9000 });

  const ended = store.get().sessions.s1;
  expect(projectStream(ended).flatMap(b => (b.blocks || []).flatMap(i => i.agents || [])))
    .toEqual([expect.objectContaining({ id: 'sa-live', state: 'done', chip: 'Looks good', openable: true })]);
  expect(liveTrayAgents(ended)).toHaveLength(0);
});

test('a live sync subagent card mutates from running to its outcome', () => {
  seedSession('s1');
  handleWsToolStart('s1', { tool_call_id: 'call_live_2', tool_name: 'subagent', args: { task: 'Analyze auth' } });
  handleWsSubagentStart('s1', { job_id: 'sa-sync', origin_tool_call_id: 'call_live_2', task: 'Analyze auth', model: 'm', async: false });

  expect(projectStream(store.get().sessions.s1).flatMap(b => (b.blocks || []).flatMap(i => i.agents || [])))
    .toEqual([expect.objectContaining({ id: 'sa-sync', state: 'running', openable: true })]);

  handleWsSubagentEnd('s1', { job_id: 'sa-sync', status: 'completed', task: 'Analyze auth', result: 'Found three issues', async: false, finished_at_ms: 9000 });
  handleWsToolEnd('s1', { tool_call_id: 'call_live_2', result: 'Status: completed\n\nResult:\nFound three issues' });

  expect(projectStream(store.get().sessions.s1).flatMap(b => (b.blocks || []).flatMap(i => i.agents || [])))
    .toEqual([expect.objectContaining({ id: 'sa-sync', state: 'done', openable: true })]);
});

// Invoking a skill appends an ordinary message. Without handling the event the
// row only appears on the next reload, so it looks like nothing happened.
test('handleWsCommand appends the message of a loaded skill', () => {
  seedSession('s1');
  handleWsCommand('s1', {
    command: 'skill',
    messages: [{ msg_id: 'm-skill-1', role: 'user', content: [{ type: 'text', text: '# Deploy' }] }],
  });
  const msgs = store.get().sessions.s1.messages;
  expect(msgs.some((m) => m._msg_id === 'm-skill-1')).toBe(true);
});

test('handleWsCommand does not duplicate a skill message already present', () => {
  seedSession('s1');
  const payload = {
    command: 'skill',
    messages: [{ msg_id: 'm-skill-2', role: 'user', content: [{ type: 'text', text: '# Deploy' }] }],
  };
  handleWsCommand('s1', payload);
  handleWsCommand('s1', payload);
  const hits = store.get().sessions.s1.messages.filter((m) => m._msg_id === 'm-skill-2');
  expect(hits).toHaveLength(1);
});

test('handleWsCommand appends only the new event notice, keeping history and deduping by MsgID', () => {
  seedSession('s1');
  handleWsCommand('s1', { command: 'skill', messages: [{ msg_id: 'm-old-1', role: 'user', content: [{ type: 'text', text: 'hi' }] }] });
  const payload = {
    command: 'event',
    // The event carries the whole agent context, older rows included.
    messages: [
      { msg_id: 'm-old-1', role: 'user', content: [{ type: 'text', text: 'hi' }] },
      { msg_id: 'm-old-2', role: 'assistant', content: [{ type: 'text', text: 'hello' }] },
      { msg_id: 'm-notice', role: 'user', custom: { source: 'event', id: 'tn_1', autorun: false }, content: [{ type: 'text', text: 'task queued' }] },
    ],
  };
  handleWsCommand('s1', payload);
  let ids = store.get().sessions.s1.messages.map((m) => m._msg_id);
  expect(ids).toEqual(['m-old-1', 'm-notice']);
  handleWsCommand('s1', payload);
  ids = store.get().sessions.s1.messages.map((m) => m._msg_id);
  expect(ids).toEqual(['m-old-1', 'm-notice']);
});

test('a compacted child projects its summary as a compaction card', () => {
  // Without this the summary reached the stream as a plain message: the child's
  // own words rendered as if somebody had written them, and the parent's card
  // was nowhere.
  const out = normalizeConversationProjection([
    { id: 'm1', role: 'user', text: 'investigate the parser' },
    { id: 'm2', role: 'compaction_summary', text: 'previously: mapped the parser' },
  ]);
  const card = out.find(m => m._type === 'compaction_marker');
  expect(card).toBeTruthy();
  expect(card.summary).toBe('previously: mapped the parser');
  expect(out.some(m => m.role === 'compaction_summary')).toBe(false);
});

// ── subagent title survives reconnect and a late start echo ────────────────
test('an init snapshot restores the generated title so the label survives a reconnect', () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    subagents: [{
      job_id: 'j1', task: '\n# Delivery review\n\nVerify.', title: 'Review Promised Delivery Work',
      model: 'openai/gpt-6-astra', status: 'running', async: true, messages: [],
    }],
  });
  expect(store.get().sessions.s1.subagents.j1.title).toBe('Review Promised Delivery Work');
  expect(liveTrayAgents(store.get().sessions.s1)[0].name).toBe('Review Promised Delivery Work');
});

test('a later subagent_start without a title does not erase the one already received', () => {
  seedSession('s1');
  handleWsSubagentStart('s1', { job_id: 'j1', task: '\n# Delivery review\n\nVerify.', model: 'openai/gpt-6-astra', async: false });
  handleWsSubagentTitle('s1', { job_id: 'j1', title: 'Review Promised Delivery Work' });
  handleWsSubagentStart('s1', { job_id: 'j1', async: true });
  expect(store.get().sessions.s1.subagents.j1.title).toBe('Review Promised Delivery Work');
});

// After the parent reloads, a finished SYNC child has no live entry left: the
// init outcome is the only carrier of its title, so the restored card must keep
// the label its live row had instead of falling back to the task heading.
test('an init with only outcomes keeps the title on the restored terminal card', () => {
  seedSession('s1');
  handleWsInit('s1', {
    messages: [],
    subagents: [],
    subagent_outcomes: [{
      job_id: 'sa-617bc98ea8ba',
      task: '\n# Delivery review QA\n\nVerify the promised work.',
      title: 'Review delivered files',
      status: 'completed',
      result: 'looks good',
      finished_at_ms: 1788000000000,
    }],
  });
  const agents = projectStream(store.get().sessions.s1)
    .flatMap(b => (b.blocks || []).flatMap(i => i.agents || []));
  expect(agents).toEqual([expect.objectContaining({
    id: 'sa-617bc98ea8ba', state: 'done', name: 'Review delivered files',
  })]);
});

test('OpenAI rate-limit event applies UNIX resets and keeps only future prior ones', () => {
  const future = new Date(Date.now() + 3600e3).toISOString();
  setState({
    sessions: { s1: { id: 's1', provider: 'openai', subagents: {} } },
    usage: { available: true, providers: { openai: {
      five_hour: { utilization: 10, resets_at: future },
      seven_day: { utilization: 20, resets_at: '2020-01-01T00:00:00Z' } } } },
  });
  // Absent resets: future survives, past is dropped.
  handleWsRateLimit('s1', { five_hour_pct: 40, seven_day_pct: 51 });
  let o = store.get().usage.providers.openai;
  expect(o.five_hour).toEqual({ utilization: 40, resets_at: future });
  expect(o.seven_day).toEqual({ utilization: 51 });
  // Present resets (UNIX seconds) become ISO, on the global and session meter.
  handleWsRateLimit('s1', { five_hour_pct: 41, seven_day_pct: 52, five_hour_reset_at: 1797200000, seven_day_reset_at: 1797800000 });
  o = store.get().usage.providers.openai;
  expect(o.five_hour.resets_at).toBe(new Date(1797200000e3).toISOString());
  expect(o.seven_day.resets_at).toBe(new Date(1797800000e3).toISOString());
  expect(store.get().sessions.s1.rlFiveHourResetAt).toBeUndefined();
});

test('first OpenAI rate-limit message with no prior usage carries resets', () => {
  setState({ sessions: { s1: { id: 's1', provider: 'openai', subagents: {} } }, usage: null });
  handleWsRateLimit('s1', { five_hour_pct: 5, seven_day_pct: 6, five_hour_reset_at: 1797200000 });
  const o = store.get().usage.providers.openai;
  expect(o.five_hour.resets_at).toBe(new Date(1797200000e3).toISOString());
  expect(o.seven_day).toEqual({ utilization: 6 });
});
