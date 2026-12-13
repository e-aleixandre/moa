import { beforeEach, expect, test } from 'bun:test';
import {
  closeHistoryWindow, joinLive, loadNewerHistory, newSinceWindow, openHistoryWindow, streamSession,
} from './history-window.js';
import { loadOlderHistory } from './history-paging.js';
import { setState, store } from './store.js';
import { advanceReadCursor, __resetReadCursorForTests } from './read-cursor.js';
import { readingPaused } from './stream-unread.js';
import { projectStream } from './stream-model.js';
import { handleWsCommand } from './ws-handlers.js';
import { branchTo, rewindToMessage } from './session-actions.js';

const raw = (id, role = 'user', text = id) => ({ role, msg_id: id, content: [{ type: 'text', text }] });
const ids = (messages) => messages.map((m) => m._msg_id);

let requests;
function serve(handler) {
  requests = [];
  globalThis.fetch = async (path) => {
    requests.push(path);
    const { status = 200, body = {} } = handler(path);
    return { ok: status < 400, status, text: async () => JSON.stringify(body) };
  };
}

function live(messages = ['l1', 'l2']) {
  return {
    id: 's1', subagents: {}, streamingText: 'typing…', pendingSteers: [{ text: 'queued' }],
    messages: messages.map((id) => ({ role: 'user', _msg_id: id, content: [{ type: 'text', text: id }] })),
    olderHistory: { before: 'l1', hasMore: true, loading: false, epoch: 3, prependVersion: 7 },
  };
}

beforeEach(() => {
  setState({ sessions: { s1: live() }, activeSession: 's1' });
});

test('a jump far back loads one window around the message and the stream draws it, not the live tail', async () => {
  serve(() => ({ body: { messages: [raw('p1'), raw('p2', 'assistant'), raw('p3')], next_before: 'p1', has_more: true, next_after: 'p3', has_newer: true } }));
  expect(await openHistoryWindow('s1', 'p2')).toBe('ok');
  expect(requests).toEqual(['/api/sessions/s1/history?around=p2&limit=150']);
  const session = store.get().sessions.s1;
  expect(ids(session.messages)).toEqual(['l1', 'l2']);
  const view = streamSession(session);
  expect(ids(view.messages)).toEqual(['p1', 'p2', 'p3']);
  expect(view.streamingText).toBe('');
  expect(view.pendingSteers).toEqual([]);
  expect(view.olderHistory).toMatchObject({ before: 'p1', hasMore: true, prependVersion: 7 });
  expect(streamSession(session)).toBe(view);
});

test('live messages arriving while in the past stay out of the window and are counted', async () => {
  serve(() => ({ body: { messages: [raw('p1')], has_more: false, next_after: 'p1', has_newer: true } }));
  await openHistoryWindow('s1', 'p1');
  const s = store.get().sessions.s1;
  setState({ sessions: { s1: { ...s, messages: [...s.messages,
    { role: 'user', _msg_id: 'l3', content: [{ type: 'text', text: 'new' }] },
    { role: 'assistant', _msg_id: 'l4', content: [{ type: 'text', text: 'reply' }] },
    { _type: 'tool_start', _msg_id: 'l5', tool_name: 'bash' },
  ] } } });
  const view = streamSession(store.get().sessions.s1);
  expect(ids(view.messages)).toEqual(['p1']);
  expect(newSinceWindow(view)).toBe(2);
});

test('scrolling down pages newer history until the tail, then joins the live conversation', async () => {
  serve((path) => {
    if (path.includes('around=')) return { body: { messages: [raw('p1'), raw('p2')], next_before: 'p1', has_more: true, next_after: 'p2', has_newer: true } };
    if (path.includes('after=p2')) return { body: { messages: [raw('p3'), raw('p4')], next_before: 'p3', has_more: true, next_after: 'p4', has_newer: true } };
    return { body: { messages: [raw('l1'), raw('l2')], next_before: 'l1', has_more: true, has_newer: false } };
  });
  await openHistoryWindow('s1', 'p1');
  expect(await loadNewerHistory('s1')).toBe(true);
  expect(ids(store.get().sessions.s1.historyWindow.messages)).toEqual(['p1', 'p2', 'p3', 'p4']);
  expect(await loadNewerHistory('s1')).toBe(true);
  expect(requests.slice(1)).toEqual(['/api/sessions/s1/history?after=p2&limit=100', '/api/sessions/s1/history?after=p4&limit=100']);
  const session = store.get().sessions.s1;
  expect(session.historyWindow).toBe(null);
  expect(ids(session.messages)).toEqual(['p1', 'p2', 'p3', 'p4', 'l1', 'l2']);
  expect(session.olderHistory).toMatchObject({ before: 'p1', hasMore: true, epoch: 4 });
  expect(streamSession(session)).toBe(session);
});

test('scrolling up from a window pages before the window, not before the live tail', async () => {
  serve((path) => {
    if (path.includes('around=')) return { body: { messages: [raw('p5')], next_before: 'p5', has_more: true, next_after: 'p5', has_newer: true } };
    return { body: { messages: [raw('p3'), raw('p4')], next_before: 'p3', has_more: true } };
  });
  await openHistoryWindow('s1', 'p5');
  let captured = false;
  expect(await loadOlderHistory('s1', () => { captured = true; })).toBe(true);
  expect(captured).toBe(true);
  expect(requests[1]).toBe('/api/sessions/s1/history?before=p5&limit=100');
  const session = store.get().sessions.s1;
  expect(ids(session.historyWindow.messages)).toEqual(['p3', 'p4', 'p5']);
  expect(session.historyWindow.prependVersion).toBe(8);
  expect(ids(session.messages)).toEqual(['l1', 'l2']);
});

test('a target near the tail lands in the live conversation directly', async () => {
  serve(() => ({ body: { messages: [raw('l0'), raw('l1'), raw('l2')], has_more: false, has_newer: false } }));
  await openHistoryWindow('s1', 'l0');
  const session = store.get().sessions.s1;
  expect(session.historyWindow).toBe(null);
  expect(ids(session.messages)).toEqual(['l0', 'l1', 'l2']);
  expect(session.olderHistory.hasMore).toBe(false);
});

test('a message off the branch is reported, not opened', async () => {
  serve(() => ({ status: 410, body: {} }));
  expect(await openHistoryWindow('s1', 'gone')).toBe('gone');
  expect(store.get().sessions.s1.historyWindow).toBeUndefined();
});

test('Latest drops the window and the live tail is what is drawn again', async () => {
  serve(() => ({ body: { messages: [raw('p1')], next_after: 'p1', has_newer: true } }));
  await openHistoryWindow('s1', 'p1');
  closeHistoryWindow('s1');
  const session = store.get().sessions.s1;
  expect(session.historyWindow).toBe(null);
  expect(ids(streamSession(session).messages)).toEqual(['l1', 'l2']);
});

test('joinLive continues a window with the live messages after the newest one they share', () => {
  const w = [{ _msg_id: 'a' }, { _msg_id: 'b' }, { _msg_id: 'c' }];
  const l = [{ _msg_id: 'b' }, { _msg_id: 'c' }, { _msg_id: 'd' }, { _type: 'tool_start' }];
  expect(joinLive(w, l).map((m) => m._msg_id)).toEqual(['a', 'b', 'c', 'd', undefined]);
  expect(joinLive(w, [{ _msg_id: 'x' }])).toBe(w);
});

test('a roster poll keeps the window the reader is in', async () => {
  const { loadSessions } = await import('./session-actions.js');
  serve((path) => {
    if (path.startsWith('/api/sessions?') || path === '/api/sessions') return { body: [{ id: 's1', title: 'T', state: 'idle', cwd: '/w' }] };
    return { body: { messages: [raw('p1')], next_after: 'p1', has_newer: true } };
  });
  await openHistoryWindow('s1', 'p1');
  const w = store.get().sessions.s1.historyWindow;
  await loadSessions();
  expect(store.get().sessions.s1.historyWindow).toBe(w);
});

const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const pastBody = { body: { messages: [raw('p1'), raw('p2', 'assistant')], next_before: 'p1', has_more: true, next_after: 'p2', has_newer: true } };

// B1: the stream indexes the window, the cursor indexes session.messages.
test('reading a window of the past never moves the read cursor', async () => {
  __resetReadCursorForTests();
  setState({ sessions: { s1: { ...live(['l1', 'l2', 'l3']), readThroughMsgId: 'l1' } } });
  serve((path) => (path.includes('around=') ? pastBody : { body: { messages: [raw('p0')], next_before: '', has_more: false } }));
  await openHistoryWindow('s1', 'p2');
  const view = streamSession(store.get().sessions.s1);
  expect(readingPaused(view)).toBe(true);
  // Index 2 of the window is past its end; of the live array it is l3.
  advanceReadCursor('s1', 2);
  await loadOlderHistory('s1');
  advanceReadCursor('s1', 1);
  await wait(450);
  expect(store.get().sessions.s1.readThroughMsgId).toBe('l1');
  expect(requests.some((p) => p.includes('read-cursor') || p.includes('/read'))).toBe(false);
  closeHistoryWindow('s1');
  expect(readingPaused(streamSession(store.get().sessions.s1))).toBe(false);
});

// B2: a running subagent belongs to the live turn, not to the past.
test('a running subagent or bash job never streams into the window', async () => {
  const running = {
    j1: { jobId: 'j1', task: 'Analyze auth', model: 'anthropic/sonnet', status: 'running', messages: [] },
    b1: { jobId: 'b1', kind: 'bash', status: 'running', command: 'sleep 9' },
    done: { jobId: 'done', task: 'Old', status: 'completed', accentIndex: 3 },
  };
  setState({ sessions: { s1: { ...live(), subagents: running } } });
  const liveBlocks = projectStream(store.get().sessions.s1);
  expect(liveBlocks[liveBlocks.length - 1].kind).toBe('streaming');
  serve(() => pastBody);
  await openHistoryWindow('s1', 'p2');
  const view = streamSession(store.get().sessions.s1);
  expect(Object.keys(view.subagents)).toEqual(['done']);
  const blocks = projectStream(view);
  const last = blocks[blocks.length - 1];
  expect(last.kind).not.toBe('streaming');
  expect((last.blocks || []).some((b) => b.type === 'delegation')).toBe(false);
  expect(store.get().sessions.s1.subagents).toBe(running);
});

// B3: the window shows the old transcript; a new branch or a clear replaces it.
for (const [name, command] of [['branch', { command: 'branch', messages: [raw('n1')] }], ['clear', { command: 'clear' }]]) {
  test(`the WS ${name} command closes the window`, async () => {
    serve(() => pastBody);
    await openHistoryWindow('s1', 'p2');
    expect(store.get().sessions.s1.historyWindow).toBeTruthy();
    handleWsCommand('s1', command);
    expect(store.get().sessions.s1.historyWindow).toBe(null);
  });
}

test('rewinding from a message read in the past closes the window', async () => {
  serve((path) => (path.includes('/branch') ? { body: {} } : pastBody));
  await openHistoryWindow('s1', 'p2');
  await rewindToMessage('s1', 'p1');
  expect(requests.some((p) => p.includes('/branch'))).toBe(true);
  expect(store.get().sessions.s1.historyWindow).toBe(null);
  await openHistoryWindow('s1', 'p2');
  await branchTo('s1', 'p1');
  expect(store.get().sessions.s1.historyWindow).toBe(null);
});

// M1: a page requested by a window that was closed never lands in a later one.
test('a page of a closed window never lands in the next one', async () => {
  let release;
  requests = [];
  globalThis.fetch = async (path) => {
    requests.push(path);
    if (path.includes('after=')) {
      await new Promise((r) => { release = r; });
      return { ok: true, status: 200, text: async () => JSON.stringify({ messages: [raw('stale')], next_after: 'stale', has_newer: true }) };
    }
    return { ok: true, status: 200, text: async () => JSON.stringify(pastBody.body) };
  };
  await openHistoryWindow('s1', 'p2');
  const first = store.get().sessions.s1.historyWindow.epoch;
  const pending = loadNewerHistory('s1');
  closeHistoryWindow('s1');
  await openHistoryWindow('s1', 'p2');
  expect(store.get().sessions.s1.historyWindow.epoch).toBeGreaterThan(first);
  release();
  expect(await pending).toBe(false);
  expect(ids(store.get().sessions.s1.historyWindow.messages)).toEqual(['p1', 'p2']);
});

// M2: only the latest jump opens a window, and a conversation left behind
// gets none.
test('a slow ?around= answer overtaken by a later jump or by leaving is dropped', async () => {
  const gates = {};
  requests = [];
  globalThis.fetch = async (path) => {
    requests.push(path);
    const id = /around=([^&]+)/.exec(path)[1];
    await new Promise((r) => { gates[id] = r; });
    return { ok: true, status: 200, text: async () => JSON.stringify({ messages: [raw(id)], next_after: id, has_newer: true }) };
  };
  const a = openHistoryWindow('s1', 'a');
  const b = openHistoryWindow('s1', 'b');
  await wait(0);
  gates.b();
  expect(await b).toBe('ok');
  gates.a();
  expect(await a).toBe('stale');
  expect(ids(store.get().sessions.s1.historyWindow.messages)).toEqual(['b']);

  closeHistoryWindow('s1');
  const c = openHistoryWindow('s1', 'c');
  await wait(0);
  closeHistoryWindow('s1');
  gates.c();
  expect(await c).toBe('stale');
  expect(store.get().sessions.s1.historyWindow).toBe(null);
});

const parallel = {
  role: 'assistant', msg_id: 'batch',
  content: ['a', 'b'].map(id => ({ type: 'tool_call', tool_name: 'read', tool_call_id: id })),
  custom: { omitted_tool_results: { a: 'done', b: 'error' } },
};

test('paging through a split run fills the unloaded rows without another request', async () => {
  serve(path => ({ body: path.includes('around=')
    ? { messages: [parallel], next_after: 'batch', has_newer: true }
    : { messages: [
      { ...raw('ra', 'tool_result', 'loaded'), tool_call_id: 'a' },
      { ...raw('rb', 'tool_result', 'failed'), tool_call_id: 'b', is_error: true },
    ] } }));
  await openHistoryWindow('s1', 'batch');
  const rows = () => streamSession(store.get().sessions.s1).messages;
  expect(rows().map(m => m.status)).toEqual(['done', 'error']);
  expect(rows().every(m => m.outputNotLoaded)).toBe(true);
  await loadNewerHistory('s1');
  expect(rows().map(m => m.result)).toEqual(['loaded', 'failed']);
  expect(rows().some(m => m.outputNotLoaded)).toBe(false);
  expect(requests).toHaveLength(2);
});

test('returning to the tail keeps the live phase for the same assistant and call', () => {
  const call = { _type: 'tool_start', _msg_id: 'a', tool_call_id: 'b', status: 'unknown' };
  const active = { ...call, status: 'running' };
  expect(joinLive([call], [active])).toEqual([active]);
  expect(joinLive([call], [{ ...active, _msg_id: 'other' }])).toEqual([call]);
});

test('joining a parallel batch keeps both running and already-ended WebSocket siblings', () => {
  const page = ['a', 'b', 'c', 'd'].map(tool_call_id => ({
    _type: 'tool_start', _msg_id: 'batch', tool_call_id, status: 'unknown', result: null,
  }));
  const live = ['running', 'error', 'done', 'rejected'].map((status, i) => ({
    ...page[i], status, result: i ? `output ${i}` : null,
  }));
  expect(joinLive(page, live)).toEqual(live);
  const summaries = page.map(m => ({ ...m, status: 'error', outputNotLoaded: true }));
  const joined = joinLive(summaries, live);
  expect(joined[0]).toBe(summaries[0]);
  expect(joined[1]).toBe(live[1]);
  expect(joinLive(page, live.map(m => ({ ...m, _msg_id: 'other' })))).toEqual(page);
  const ended = { ...page[0], status: 'error', result: 'durable' };
  expect(joinLive([ended, ...page.slice(1)], live)[0]).toBe(ended);
});
