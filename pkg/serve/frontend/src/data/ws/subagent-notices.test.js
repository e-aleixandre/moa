// subagent-notices.test.js — moa's reminders inside a subagent's live view are
// the same thin system line the session shows, never a user bubble holding the
// raw <system-reminder>.
import { test, expect, beforeEach, afterEach } from 'bun:test';
import { handleWsInit } from './init.js';
import { handleWsSubagentEvent, flushSubagentEvents } from './subagents.js';
import { BUDGET_NOTICE_TEXT, COMPACTION_NOTICE_TEXT } from './history.js';
import { store, setState } from '../store.js';

let oldRAF;
beforeEach(() => {
  oldRAF = globalThis.requestAnimationFrame;
  globalThis.requestAnimationFrame = () => 1;
  setState({ sessions: { s1: { id: 's1', state: 'running', messages: [], subagents: {} } }, activeSession: null });
  handleWsInit('s1', { state: 'running', messages: [], subagents: [{ job_id: 'J1', status: 'running', async: true, model: 'sonnet', messages: [] }] });
});
afterEach(() => {
  if (oldRAF) globalThis.requestAnimationFrame = oldRAF;
  else delete globalThis.requestAnimationFrame;
});

for (const [source, text] of [['budget_notice', BUDGET_NOTICE_TEXT], ['compaction_notice', COMPACTION_NOTICE_TEXT]]) {
  test(`a live ${source} in a subagent view is a system line`, () => {
    handleWsSubagentEvent('s1', { job_id: 'J1', event: { type: 'user_message', data: {
      msg_id: `${source}-1`,
      custom: { source, internal: true },
      content: [{ type: 'text', text: '<system-reminder>\nraw reminder\n</system-reminder>' }],
    } } });
    flushSubagentEvents();
    const msgs = store.get().sessions.s1.subagents.J1.messages;
    expect(msgs).toHaveLength(1);
    expect(msgs[0]._type).toBe('system');
    expect(msgs[0].role).toBeUndefined();
    expect(msgs[0].text).toBe(text);
    expect(JSON.stringify(msgs[0])).not.toContain('system-reminder');
  });
}

test('the delegated task still shows as the user turn', () => {
  handleWsSubagentEvent('s1', { job_id: 'J1', event: { type: 'user_message', data: {
    msg_id: 'task-1', custom: { source: 'subagent_parent' }, content: [{ type: 'text', text: 'do the thing' }],
  } } });
  flushSubagentEvents();
  const msgs = store.get().sessions.s1.subagents.J1.messages;
  expect(msgs).toHaveLength(1);
  expect(msgs[0].role).toBe('user');
});
