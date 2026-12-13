import { expect, test } from 'bun:test';
import { projectStream } from '../stream-model.js';
import { normalizeHistory, appendNormalizedHistoryDelta } from './history.js';
import { store, setState } from '../store.js';
import { handleWsInit, withLiveTools } from './init.js';

const batch = {
  role: 'assistant', msg_id: 'a',
  content: ['included', 'cut', 'failed', 'blocked', 'missing', 'active'].map(id => ({
    type: 'tool_call', tool_name: 'read', tool_call_id: id, arguments: { path: id },
  })),
  custom: { omitted_tool_results: { cut: 'done', failed: 'error', blocked: 'rejected' } },
};
const result = id => ({ role: 'tool_result', msg_id: `r-${id}`, tool_call_id: id, content: [{ type: 'text', text: 'full output' }] });
const ledger = messages => projectStream({ messages })[0].blocks.find(b => b.type === 'ledger').rows;

test('a cut batch shows known outcomes without inventing output or activity', () => {
  const messages = withLiveTools(normalizeHistory([batch, result('included')]), [
    { tool_call_id: 'active', tool_name: 'read', status: 'running' },
    { tool_call_id: 'failed', tool_name: 'read', status: 'running' },
  ]);
  expect(messages.map(m => m.status)).toEqual(['done', 'done', 'error', 'rejected', 'unknown', 'running']);
  expect(messages[1].result).toBeNull();
  const rows = ledger(messages);
  expect(rows.map(r => r.status)).toEqual(['ok', 'ok', 'err', 'warn', 'unknown', 'ok']);
  expect(rows.filter(r => r.live).map(r => r.id)).toEqual(['active']);
  for (const row of rows.slice(1, 4)) expect(row.out).toBe('Output not loaded');
  expect(rows[4].out).toBe('Status unavailable');
});

test('a later result replaces an unloaded output, never the other way round', () => {
  const messages = normalizeHistory([batch, result('cut')]);
  expect(messages[1].result).toBe('full output');
  expect(ledger(messages)[1].out).not.toBe('Output not loaded');
  appendNormalizedHistoryDelta(messages, [result('blocked')]);
  expect(messages[3].result).toBe('full output');
  expect(ledger(messages)[3].out).not.toBe('Output not loaded');
});

test('a slow delta reconnect retires cached activity unless the snapshot confirms it', () => {
  const live = { tool_call_id: 'active', tool_name: 'read', status: 'running' };
  const session = () => store.get().sessions.s1;
  setState({ sessions: { s1: { id: 's1', messages: [], subagents: {} } } });
  handleWsInit('s1', { messages: [batch], live_tools: [live] });
  expect(session().messages.at(-1).status).toBe('running');
  handleWsInit('s1', { delta_base: 'a', messages: [], live_tools: [live] });
  expect(session().messages.at(-1).status).toBe('running');
  handleWsInit('s1', { delta_base: 'a', messages: [] });
  expect(session().messages.at(-1).status).toBe('unknown');
});

test('an omitted result cannot imply a delivered message or a completed child', () => {
  const messages = normalizeHistory([{
    ...batch, content: [
      { type: 'tool_call', tool_name: 'converse', arguments: { to: 'worker' }, tool_call_id: 'cut' },
      { type: 'tool_call', tool_name: 'subagent', tool_call_id: 'missing' },
    ],
  }]);
  expect(ledger(messages).map(row => row.out)).toEqual(['Output not loaded', 'Status unavailable']);
});

test('a notice before a reconnect result does not hide it, but a new batch owns its own results', () => {
  const messages = normalizeHistory([batch]);
  appendNormalizedHistoryDelta(messages, [
    { role: 'session_event', msg_id: 'marker', content: [] }, result('cut'),
    { ...batch, msg_id: 'next', content: [batch.content[2]] }, result('failed'),
  ]);
  expect(messages[1].result).toBe('full output');
  expect(messages[2].status).toBe('error');
  expect(messages[2].result).toBeNull();
});
