// cold-return.test.js — run with `bun test`
import { afterEach, beforeEach, expect, test } from 'bun:test';
import { store, setState, updateSession } from './store.js';
import { loadColdReturn, saveKeepToolWork } from './cold-return.js';
import { loadSessions } from './session-actions.js';
import { handleWsCommand, handleWsUserMessage } from './ws-handlers.js';

const savedFetch = globalThis.fetch;
const sess = () => store.get().sessions.s1;
const keepEvent = (keep) => handleWsCommand('s1', { command: keep ? 'cold-return-keep' : 'cold-return-undo' });
let answers;

// Every request waits for its answer, so a test decides what lands first.
beforeEach(() => {
  answers = [];
  globalThis.fetch = (path, opts) => new Promise((resolve) => {
    answers.push({ path, method: opts.method, body: opts.body, reply: (body) => resolve(new Response(JSON.stringify(body), { status: 200 })) });
  });
  setState({ sessions: { s1: { id: 's1', state: 'idle', messages: [] } }, tileTree: null, activeSession: null });
});
afterEach(() => {
  globalThis.fetch = savedFetch;
  setState({ sessions: {} });
});

test('the roster and the live events carry the choice', async () => {
  const poll = loadSessions();
  answers[0].reply([{ id: 's1', state: 'idle', keep_tool_work: true }]);
  await poll;
  expect(sess().keepToolWork).toBe(true);
  keepEvent(false);
  expect(sess().keepToolWork).toBe(false);
  keepEvent(true);
  expect(sess().keepToolWork).toBe(true);
});

test('a roster requested before a live change does not undo it', async () => {
  const poll = loadSessions();
  keepEvent(true);
  answers[0].reply([{ id: 's1', state: 'idle', keep_tool_work: false }]);
  await poll;
  expect(sess().keepToolWork).toBe(true);

  const next = loadSessions();
  answers[1].reply([{ id: 's1', state: 'idle', keep_tool_work: false }]);
  await next;
  expect(sess().keepToolWork).toBe(false);
});

test('a late GET or POST answer does not undo what another device chose since', async () => {
  const get = loadColdReturn('s1');
  keepEvent(true);
  answers[0].reply({ can_drop: true, keep: false });
  expect(await get).toBe(true);
  expect(sess().keepToolWork).toBe(true);

  const post = saveKeepToolWork('s1', true);
  expect(answers[1]).toMatchObject({ path: '/api/sessions/s1/cold-return', method: 'POST', body: '{"keep":true}' });
  keepEvent(true);
  keepEvent(false);
  answers[1].reply({ can_drop: true, keep: true });
  await post;
  expect(sess().keepToolWork).toBe(false);
});

test('a GET answered while a POST is in flight does not discard the POST', async () => {
  const get = loadColdReturn('s1');
  const post = saveKeepToolWork('s1', true);
  answers[0].reply({ can_drop: true, keep: false });
  await get;
  answers[1].reply({ can_drop: true, keep: true });
  await post;
  expect(sess().keepToolWork).toBe(true);
});

const marker = {
  role: 'session_event', msg_id: 'cut', timestamp: 200,
  custom: { type: 'trim_marker', kind: 'cold_return' },
  content: [{ type: 'text', text: 'Old tool output cleared' }],
};
const clear = () => handleWsCommand('s1', { command: 'cold-return', messages: [marker] });
const ids = () => sess().messages.map((m) => m._msg_id);
const old = { role: 'user', _msg_id: 'old', _optimistic: false, timestamp: 100, content: [] };

for (const _optimistic of [true, false]) {
  test(`the marker lands above the message this device just sent (optimistic: ${_optimistic})`, () => {
    updateSession('s1', { messages: [old, { role: 'user', _msg_id: 'new', _optimistic, content: [] }] });
    clear();
    clear();
    handleWsUserMessage('s1', { msg_id: 'new', timestamp: 200, text: 'hi' });
    expect(ids()).toEqual(['old', 'cut', 'new']);
    expect(sess().messages[1]).toMatchObject({ systemType: 'trim_marker', text: 'Old tool output cleared' });
  });
}

test('on another device the marker follows an unanswered message and precedes the new one', () => {
  updateSession('s1', { messages: [old] });
  clear();
  handleWsUserMessage('s1', { msg_id: 'new', timestamp: 200, text: 'hi' });
  expect(ids()).toEqual(['old', 'cut', 'new']);
});
