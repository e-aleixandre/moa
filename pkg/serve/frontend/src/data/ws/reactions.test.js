import { test, expect } from 'bun:test';
import { setState, store } from '../store.js';
import { handleWsInit, handleWsToolEnd, handleWsCommand, handleWsMessageEnd, handleWsRunEnd } from '../ws-handlers.js';
import { receiveReactions, cancelReactions, receiveReactionTurn } from './reactions.js';
import { loadSessions } from '../session-actions.js';
import { groupReactions } from '../bubble-gesture.js';
import { projectStream, turnFinalMessageId } from '../stream-model.js';

const id = 'react-test';
const session = () => store.get().sessions[id];
const r = { target_msg_id: 'a', from: 'user', emoji: '👍' };
const answer = { role: 'assistant', msg_id: 'a', content: [{ type: 'text', text: 'first' }] };

test('queued reactions reconcile with delivery, cancellation and reload without a waypoint', () => {
  setState({ sessions: { [id]: { id, messages: [] } } });
  handleWsInit(id, { messages: [answer], pending_reactions: [{ ...r, steer_id: 's' }] });
  expect(session().reactions).toHaveLength(1);
  cancelReactions(id, ['s']);
  expect(session().reactions).toEqual([]);
  receiveReactions(id, [{ ...r, steer_id: 's2' }]);
  receiveReactionTurn(id, { ...r, msg_id: 'r' });
  cancelReactions(id, ['s2']);
  expect(session().reactions).toHaveLength(1);
  expect(projectStream(session()).map(b => b.kind)).toEqual(['document']);
  handleWsInit(id, { messages: [answer, { role: 'session_event', msg_id: 'r', custom: { ...r, source: 'reaction' } },
    { ...answer, msg_id: 'b' }], reactions: [r] });
  expect(session().reactions).toEqual([r]);
  expect(projectStream(session()).map(b => b.kind)).toEqual(['document', 'document']);
  handleWsCommand(id, { command: 'branch', messages: [answer] });
  expect(session().reactions).toEqual([]);
});

test('the silent tool paints only the pill, live and on reload', () => {
  const reaction = { ...r, from: 'assistant' };
  const messages = [{ ...answer, role: 'user' }, { role: 'assistant', msg_id: 'b', content: [
    { type: 'tool_call', tool_name: 'react', tool_call_id: 'c' }] }];
  setState({ sessions: { [id]: { id, messages: [] } } });
  handleWsInit(id, { messages });
  handleWsToolEnd(id, { tool_call_id: 'c', tool_name: 'react', reaction });
  expect(session().reactions).toEqual([reaction]);
  expect(projectStream(session()).map(b => b.kind)).toEqual(['waypoint']);
  handleWsInit(id, { messages: [...messages, { role: 'tool_result', tool_call_id: 'c', content: [] }], reactions: [reaction] });
  expect(projectStream(session()).map(b => b.kind)).toEqual(['waypoint']);
});

test('a full reconnect keeps reactions in the open history window but replaces the live tail', () => {
  const older = { ...r, target_msg_id: 'older', from: 'assistant' };
  const current = { ...r, emoji: '✅' };
  const historyWindow = { messages: [{ role: 'user', _msg_id: 'older' }], hasNewer: true };
  setState({ sessions: { [id]: { id, historyWindow, messages: [], reactions: [older, r,
    { ...older, emoji: '👀', steer_id: 'stale' }] } } });
  handleWsInit(id, { messages: [answer], reactions: [current] });
  expect(session().historyWindow).toBe(historyWindow);
  expect(session().reactions).toEqual([older, current]);
});

test('eyes on an earlier assistant reply survive turn end, roster refresh and reconnect', async () => {
  const messages = [answer, { role: 'user', msg_id: 'u', content: [{ type: 'text', text: 'next' }] },
    { ...answer, msg_id: 'b' }];
  const eyes = { target_msg_id: 'a', from: 'user', emoji: '👀' };
  const pills = () => projectStream(session()).filter(b => b.kind === 'document').map(b => {
    const target = turnFinalMessageId(b.blocks);
    return [target, groupReactions(session().reactions, [target]).map(g => g.emoji)];
  });
  setState({ sessions: { [id]: { id, messages: [] } } });
  handleWsInit(id, { messages });
  receiveReactionTurn(id, { ...eyes, msg_id: 'r' });
  expect(pills()).toEqual([['a', ['👀']], ['b', []]]);
  handleWsMessageEnd(id, 'reply to eyes', 'c', 1700000000);
  handleWsRunEnd(id, { text: 'reply to eyes' }, 10);
  const expected = [['a', ['👀']], ['b', []], ['c', []]];
  expect(pills()).toEqual(expected);
  // The global roster_changed event fetches SessionInfo, not a transcript.
  const savedFetch = globalThis.fetch;
  try {
    globalThis.fetch = async () => Response.json([{ id, title: 'Updated', kind: 'owner', state: 'idle' }]);
    await loadSessions();
  } finally {
    globalThis.fetch = savedFetch;
  }
  expect(session().title).toBe('Updated');
  expect(pills()).toEqual(expected);
  handleWsInit(id, { messages: [...messages, { role: 'session_event', msg_id: 'r', custom: { ...eyes, source: 'reaction' } },
    { ...answer, msg_id: 'c' }], reactions: [eyes] });
  expect(pills()).toEqual(expected);
});
