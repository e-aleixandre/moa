import { beforeEach, expect, test } from 'bun:test';
import {
  closeHistoryWindow, joinLive, loadNewerHistory, newSinceWindow, openHistoryWindow, streamSession,
} from './history-window.js';
import { loadOlderHistory } from './history-paging.js';
import { setState, store } from './store.js';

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
