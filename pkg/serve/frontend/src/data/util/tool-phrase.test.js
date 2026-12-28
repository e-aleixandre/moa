import { expect, test } from 'bun:test';
import { taskTitleIn, toolPhrase } from './tool-phrase.js';
import { projectStream } from '../stream-model.js';

const call = (tool_name, args, result = '', status = 'done', id = 'c1') => ({ _type: 'tool_start', tool_call_id: id, tool_name, args, result, status });
const rows = (...messages) => projectStream({ id: 'o', messages }).flatMap((b) => b.blocks || []).filter((b) => b.type === 'ledger').flatMap((b) => b.rows);

test('a phrase says the act and what it touched', () => {
  const say = (name, args, result) => { const p = toolPhrase(name, args, 'done', result); return `${p.label} · ${p.text}`; };
  expect(say('tasks', { action: 'create', title: 'Waiting list' })).toBe('Created task · Waiting list');
  expect(say('tasks', { action: 'create', title: 'Check', when: 'in 20m' })).toBe('Scheduled task · Check');
  expect(say('sessions', { action: 'close', session_id: 'a1b2c3d4e5f6' })).toBe('Closed session · a1b2c3d4');
  expect(say('book', { action: 'append', path: 'work/x.md' })).toBe('Added to book · work/x.md');
  expect(say('notify', { title: 'Ready' }, "Updated in the user's For you as n1.")).toBe('Updated in For you · Ready');
  expect(say('memory', { action: 'write', name: 'sms' })).toBe('Saved to memory · sms');
  expect(say('ask_user', { questions: [{ question: 'Mail?' }, { question: 'SMS?' }] })).toBe('Asked · Mail? · and 1 more');
  expect(say('tasks', { action: 'send', to: 'Infra', title: 'Disk' }, 'You have no permission to send tasks to Infra, so…')).toBe('Task for Infra waits for you · Disk');
});

test('a call under way or failed never claims to be done', () => {
  const args = { action: 'create', title: 'Waiting list' };
  expect(toolPhrase('tasks', args, 'running').label).toBe('Creating task');
  for (const status of ['error', 'rejected', 'unknown']) expect(toolPhrase('tasks', args, status).label).toBe('Create task');
});

test('anything else keeps the generic row', () => {
  expect(toolPhrase('bash', { command: 'ls' }, 'done')).toBeNull();
  expect(toolPhrase('tasks', { action: 'something_new' }, 'done')).toBeNull();
  expect(toolPhrase('tasks', null, 'done')).toBeNull();
});

test('a task is named by the title this conversation knows', () => {
  expect(taskTitleIn('Wrote idea #3 to the backlog: Gift cards. It is not work: claim it once the user decides it.')).toEqual([3, 'Gift cards']);
  expect(taskTitleIn('Commented on task #3. The other side hears it; you will hear their answer.')).toBeNull();
  const [, comment] = rows(
    call('tasks', { action: 'create', title: 'Waiting list' }, 'Created task #41: Waiting list', 'done', 'a'),
    call('tasks', { action: 'comment', id: 41, body: 'It **works**.' }, 'Commented on task #41. The other side hears it.', 'done', 'b'),
  );
  expect(comment.arg).toMatchObject({ text: 'Waiting list', said: 'It works.', ref: { kind: 'task', id: 41 } });
  expect(comment.echo).toBeUndefined();
});

test('a failed call keeps its reason on the row and in its detail', () => {
  const [row] = rows(call('tasks', { action: 'done', id: 93, note: 'Done.' }, 'Error: task #93: not available', 'error'));
  expect(row).toMatchObject({ toolLabel: 'Close task', status: 'err', echo: 'task #93: not available' });
  expect(row.message.result).toContain('not available');
  const [bare] = rows(call('sessions', { action: 'close', session_id: 'a1b2c3d4e5f6' }, 'Error: session a1b2 is working', 'error'));
  expect(bare).toMatchObject({ toolLabel: 'Close session', echo: 'session a1b2 is working' });
});

test('a call whose output is not loaded says so and does not claim it worked', () => {
  const [row] = rows({ ...call('tasks', { action: 'create', title: 'Waiting list' }), outputNotLoaded: true });
  expect(row).toMatchObject({ toolLabel: 'Create task', out: 'Output not loaded' });
});

test('an acknowledgement does not open, an answer does, and a search says how much it found', () => {
  const [close, list, search, none] = rows(
    call('sessions', { action: 'close', session_id: 'a1b2c3d4e5f6' }, 'Closed session a1b2c3d4e5f6.', 'done', 'a'),
    call('sessions', { action: 'list' }, 'Showing 2 of 9 sessions, most recently updated:\n- one\n- two', 'done', 'b'),
    call('book', { action: 'search', query: 'sms' }, '3 files match (showing 3):\n\na.md', 'done', 'c'),
    call('tasks', { action: 'list', search: 'x' }, 'No tasks match.', 'done', 'd'),
  );
  expect(close.body).toBeUndefined();
  expect(list.body).toContain('- one');
  expect([list.out, search.out, none.out]).toEqual(['9 sessions', '3 files', 'none']);
});
