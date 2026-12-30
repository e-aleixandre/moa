// agent-tool-rows.test.js — run with `bun test`
//
// The rows of what an agent CLI ran (Gemini, or any over ACP). They have a
// label like the password tools do, and none of their states.
import { test, expect } from 'bun:test';
import { projectStream } from './stream-model.js';
import { normalizeHistory } from './ws/history.js';

const LABELS = { antigravity: 'Gemini', antigravity_approval: 'Gemini', acp: 'Agent', acp_approval: 'Agent' };
const rowOf = (messages) => projectStream({ messages }).flatMap((b) => b.blocks || []).flatMap((b) => b.rows || [])[0];

for (const [name, label] of Object.entries(LABELS)) {
  for (const status of ['generating', 'running', 'done', 'error', 'rejected']) {
    test(`${name} ${status}, live`, () => {
      const row = rowOf([{ _type: 'tool_start', tool_call_id: 't1', tool_name: name, args: { title: 'Read go.mod' }, status, result: ['generating', 'running'].includes(status) ? null : 'module example' }]);
      expect(row.toolLabel).toBe(label);
      expect(row.arg.text).toBe('Read go.mod');
      expect(!!row.live).toBe(status === 'generating' || status === 'running');
    });
  }

  // A call without its result takes the state the caller says it is in.
  for (const status of ['generating', 'running', 'done', 'error', 'rejected']) {
    test(`${name} ${status}, from the history`, () => {
      const raw = [{ role: 'assistant', msg_id: 'm1', content: [{ type: 'tool_call', tool_call_id: 't1', tool_name: name, arguments: { title: 'Read go.mod' } }] }];
      const ended = !['generating', 'running'].includes(status);
      if (ended) raw.push({ role: 'tool_result', msg_id: 'm2', tool_call_id: 't1', tool_name: name, is_error: status !== 'done', content: [{ type: 'text', text: 'module example' }], ...(status === 'rejected' ? { custom: { rejected: true } } : {}) });
      const messages = normalizeHistory(raw, [], ended ? undefined : status);
      expect(messages[0].status).toBe(status);
      const row = rowOf(messages);
      expect(row.toolLabel).toBe(label);
      expect(row.arg.text).toBe('Read go.mod');
    });
  }
}

test('a result that reads like a browser fill does not replace what the agent ran', () => {
  const row = rowOf([{ _type: 'tool_start', tool_call_id: 't1', tool_name: 'acp', args: { title: 'Run the form test' }, status: 'done', result: 'Filled Email on https://a.test.' }]);
  expect(row.arg.text).toBe('Run the form test');
});
