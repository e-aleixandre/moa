import { describe, expect, test } from 'bun:test';
import { ackOf, taskTitleIn, toolPhrase } from './tool-phrase.js';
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
    call('tasks', { action: 'comment', id: 41, body: 'It **works**.' }, 'Commented on task #41. The other side hears it; you will hear their answer.', 'done', 'b'),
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
    call('sessions', { action: 'close', session_id: 'a1b2c3d4e5f6' }, 'Closed session a1b2c3d4e5f6. It stays saved; the user can reopen it.', 'done', 'a'),
    call('sessions', { action: 'list' }, 'Showing 2 of 9 sessions, most recently updated:\n- one\n- two', 'done', 'b'),
    call('book', { action: 'search', query: 'sms' }, '3 files match (showing 3):\n\na.md', 'done', 'c'),
    call('tasks', { action: 'list', search: 'x' }, 'No tasks match.', 'done', 'd'),
  );
  expect(close.body).toBeUndefined();
  expect(list.body).toContain('- one');
  expect([list.out, search.out, none.out]).toEqual(['9 sessions', '3 files', 'none']);
});

test('a finished call that did not do it is no success, and says why', () => {
  const ANSWERED = 'Question q_1 is already answered; its answer arrives as a question_answer event.';
  const [reply, withdraw, comment] = rows(
    call('ask_user', { action: 'reply', question_id: 'q_1', text: 'It is cheaper.' }, 'Question q_1 is already answered, so the reply was not posted.', 'done', 'a'),
    call('ask_user', { action: 'withdraw', question_id: 'q_1', reason: 'Not needed.' }, ANSWERED, 'done', 'b'),
    call('tasks', { action: 'comment', id: 4, body: 'x' }, 'An answer of tomorrow.', 'done', 'c'),
  );
  expect(reply).toMatchObject({ toolLabel: 'Reply', status: 'unknown', noteLine: 'Question q_1 is already answered, so the reply was not posted.' });
  expect(reply.echo).toBeUndefined();
  expect(withdraw).toMatchObject({ toolLabel: 'Withdraw question', status: 'unknown', noteLine: ANSWERED });
  expect(comment).toMatchObject({ toolLabel: 'Comment on', status: 'unknown', note: 'An answer of tomorrow.' });
  const [ok] = rows(call('ask_user', { action: 'reply', question_id: 'q_1', text: 'x' }, 'Replied on question q_1. It is still open: your reply answers nothing and authorizes nothing.'));
  expect(ok).toMatchObject({ toolLabel: 'Replied', status: 'ok' });
  expect(ok.note).toBeUndefined();
});

test('what a result says beyond its act stays on the row', () => {
  const LEFT = 'Task #7 was its work and nobody is working on it now: send it to another session with task=7.';
  const [close, write, plan] = rows(
    call('sessions', { action: 'close', session_id: 'a1b2c3d4e5f6' }, `Closed session a1b2c3d4e5f6. It stays saved; the user can reopen it. ${LEFT}`, 'done', 'a'),
    call('book', { action: 'write', path: 'x.md', content: '# x' }, 'Wrote x.md in the book.\n\nWarning: x.md is now 90000 bytes.', 'done', 'b'),
    call('tasks', { action: 'create', title: 'Check', when: 'in 20m' }, 'Scheduled task #8: Check\nSchedule: once.\nNext run: 12:00.', 'done', 'c'),
  );
  expect(close).toMatchObject({ toolLabel: 'Closed session', status: 'ok', note: LEFT, noteLine: LEFT });
  expect(write).toMatchObject({ toolLabel: 'Updated book', note: 'Warning: x.md is now 90000 bytes.' });
  // Its schedule opens with it, without competing with the title.
  expect(plan).toMatchObject({ toolLabel: 'Scheduled task', note: 'Schedule: once.\nNext run: 12:00.', noteLine: '' });
});

test('a message to a session says it was queued or skipped a question', () => {
  const block = (result) => projectStream({ id: 'o', messages: [call('sessions', { action: 'send', session_id: 'a1b2c3d4', text: 'Go on.' }, result)] })[0].blocks[0];
  expect(block('Sent to a1b2c3d4 (m1).')).toMatchObject({ type: 'session_message' });
  expect(block('Sent to a1b2c3d4 (m1). It works on task #3.').note).toBeUndefined();
  expect(block('Queued for a1b2c3d4 (it is working; it will read this after its current step).').note).toBe('Queued');
  expect(block('Skipped the pending question (ask_id q_1) and queued your message for a1b2c3d4.').note).toBe('Question skipped · Queued');
  expect(block('Sent to a1b2c3d4 (m1). Something new.').extra).toBe('Something new.');
  // Not known to be delivered: a row that names the act and what came back.
  expect(block('Kept for later.').rows[0]).toMatchObject({ toolLabel: 'Write to', status: 'unknown', note: 'Kept for later.' });
});

// Whatever the server adds after a sentence this client knows is shown, also on
// the same line; the sentence alone leaves nothing.
describe('an acknowledgement is known whole or not at all', () => {
  const line = (name, args, result, titles) => ackOf(name, args, result, titles).line;
  const TRICKY = 'Menu v1.2: starters. Desserts: later';
  const S = 'a1b2c3d4e5f6';
  const cases = [
    ['tasks', { action: 'create', title: TRICKY }, `Created task #7: ${TRICKY}`],
    ['tasks', { action: 'create', title: TRICKY, place: 'backlog' }, `Wrote idea #7 to the backlog: ${TRICKY}. It is not work: claim it once the user decides it.`],
    ['tasks', { action: 'update', id: 7, title: TRICKY }, `Updated task #7: ${TRICKY}`],
    ['tasks', { action: 'ask', title: TRICKY }, `Asked the owner, request #7: ${TRICKY}. Keep working; the answer arrives later.`],
    ['tasks', { action: 'send', to: 'infra', title: TRICKY }, `Sent task #7 to Infra: ${TRICKY}. Its answer and its closing note arrive as notices; it is under Sent in list.`],
    ['tasks', { action: 'withdraw', id: 7 }, `Withdrew request #7: ${TRICKY}. It is in the user's Done with your note.`],
    ['tasks', { action: 'claim', id: 7 }, `Promoted idea #7 to your checklist: ${TRICKY}.`],
    ['tasks', { action: 'pause', id: 7 }, `Paused scheduled task #7: ${TRICKY}. It does not run until resumed.`],
    ['tasks', { action: 'delete', id: 7 }, 'Deleted scheduled task #7: it will not run again. Runs already on your checklist stay there.'],
    ['tasks', { action: 'done', id: 7 }, 'Marked task #7 as done (2/2 complete)\n\nAll tasks complete!'],
    ['sessions', { action: 'new', cwd: '/srv/my. app' }, `Started session ${S} in /srv/my. app. It works on task #3.\nQuotas: anthropic wk 40% (resets Mon 10:00) | openai 5h 3% · wk 12% (resets Sat 09:00)`],
    ['sessions', { action: 'send', session_id: S }, `Queued for ${S} (it is working; its pending steps are withdrawn and it reads this first). It works on task #3.`],
    ['book', { action: 'append', path: 'work/x.md' }, 'Appended to work/x.md in the book.'],
    ['memory', { action: 'write', name: 'sms' }, 'Saved memory "sms". Read it later with: read project/sms\nIndex: 10/99 bytes used by 2 facts.'],
    ['notify', { title: 'x' }, "Published in the user's For you as news_1. If they ask about it later, point to it instead of repeating it as new."],
    ['ask_user', { questions: [{ question: 'x' }] }, 'Question q_1 is open. Your answer will arrive later as a question_answer event.\nContinue only with work the pending-answer policy allows, or end the turn.\nDo not treat this acknowledgement as an answer; do not ask the same question again.'],
  ];
  test.each(cases)('%s %j', (name, args, result) => {
    const titles = ['Menu v1.2', TRICKY];
    expect(ackOf(name, args, result, titles)).toMatchObject({ known: true, line: '' });
    expect(line(name, args, `${result} Warning: look here.`, titles)).toBe('Warning: look here.');
    expect(line(name, args, `${result}\nWarning: look here.`, titles)).toBe('Warning: look here.');
  });

  test('a warning after a title that has no closing point of its own', () => {
    expect(line('tasks', { action: 'create', title: 'Menu' }, 'Created task #7: Menu. Warning: duplicate task #4.')).toBe('Warning: duplicate task #4.');
  });

  test('of two titles the task has had, the one that says it all', () => {
    expect(line('tasks', { action: 'update', id: 7 }, 'Updated task #7: Menu. Desserts', ['Menu', 'Menu. Desserts'])).toBe('');
  });

  test('a title or a folder that is not the one of the call shows the whole result', () => {
    for (const [args, result] of [
      [{ action: 'create', title: 'Menu' }, 'Created task #7: Menus of the week'],
      [{ action: 'create', title: 'Menu' }, 'Created task #7: Dinner'],
      [{ action: 'create', title: 'Menu' }, 'Created task #7: Wine'],
      [{ action: 'withdraw', id: 7 }, "Withdrew request #7: Dinner. It is in the user's Done with your note."],
    ]) expect(ackOf('tasks', args, result, ['Menu'])).toMatchObject({ known: true, line: result });
    const moved = `Started session ${S} in /srv/other.`;
    expect(line('sessions', { action: 'new', cwd: '/srv/app' }, moved)).toBe(moved);
  });
});

test('a resumed task says when it runs next, whoever knows its title', () => {
  const resumed = 'Resumed scheduled task #8: Check the oven. Next run: Mon 4 Jan 2027, 09:00 Europe/Madrid.';
  const [, known] = rows(
    call('tasks', { action: 'create', title: 'Check the oven', when: 'in 20m' }, 'Scheduled task #8: Check the oven\nSchedule: once.\nNext run: 12:00.', 'done', 'a'),
    call('tasks', { action: 'resume', id: 8 }, resumed, 'done', 'b'),
  );
  expect(known).toMatchObject({ toolLabel: 'Resumed task', status: 'ok', noteLine: 'Next run: Mon 4 Jan 2027, 09:00 Europe/Madrid.' });
  const [alone] = rows(call('tasks', { action: 'resume', id: 8 }, resumed));
  expect(alone).toMatchObject({ noteLine: resumed, ackBy: { id: 8 } });
});

test('an acknowledgement never vouches for its own title', () => {
  const [row] = rows(call('tasks', { action: 'update', id: 7, status: 'in_progress' }, 'Updated task #7: Menu. Warning: it is late.'));
  expect(row.noteLine).toBe('Updated task #7: Menu. Warning: it is late.');
});

test('a started session keeps on its card what follows its folder', () => {
  const doc = projectStream({ id: 'o', messages: [call('sessions', { action: 'new', title: 'x', cwd: '/srv/app', text: 'Go.' }, 'Started session a1b2c3d4 in /srv/app. Warning: the branch is behind.')] });
  expect(doc[0].blocks[0]).toMatchObject({ type: 'session_message', sessionId: 'a1b2c3d4', extra: 'Warning: the branch is behind.' });
});
