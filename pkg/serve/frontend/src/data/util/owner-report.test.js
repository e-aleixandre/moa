import { describe, expect, test } from 'bun:test';
import { leadLine, parseReports } from './owner-report.js';
import { A, B, FOOTER, IDLE, batch, entry } from '../../testing/owner-reports.js';

const WAITING = 'now: waiting for the answer above — nothing else is running';
const one = (options) => parseReports(batch(entry(A, 'Waiting list', options)), [{ id: A, title: 'Waiting list', status: options.status || 'done' }])[0];

describe('what a report says', () => {
  test('a finished one: the session, the state and the first sentence', () => {
    const r = one({ said: '**The list works.** Marta has to read the mail.\n\n- one\n\n- two' });
    expect(r).toMatchObject({ id: A, title: 'Waiting list', word: 'Finished', lead: 'The list works. Marta has to read the mail.' });
    // The indentation the server adds is gone, and nothing of the agent's is in it.
    expect(r.said).toEqual(['**The list works.** Marta has to read the mail.\n\n- one\n\n- two']);
    expect(r.raw).toContain('book delta: missing');
  });

  test('the first reports: no origin, no now, no footer, only the end of the message', () => {
    const text = `Report from a session of your project:\n\n- ${A} — Waiting list\n  status: done\n  directory: /srv/bistro\n  said: …ing the tests. The list works on phones.\n  git: unavailable (position unknown — ask this session where its work is)\n`;
    const [r] = parseReports(text, []);
    expect(r).toMatchObject({ word: 'Finished', lead: 'The list works on phones.' });
    expect(r.said[0]).not.toContain('git:');
  });

  test('several in one message stay apart, in order', () => {
    const text = batch(entry(A, 'Waiting list', { said: 'Done.' }), entry(B, 'Wine list', { status: 'failed', said: 'Overloaded.' }), entry(A, 'Waiting list', { said: 'Done twice.' }));
    const got = parseReports(text, [{ id: A, status: 'done' }, { id: B, status: 'failed' }]);
    expect(got.map((r) => [r.id, r.word, r.lead])).toEqual([[A, 'Finished', 'Done.'], [B, 'Stopped with an error', 'Overloaded.'], [A, 'Finished', 'Done twice.']]);
  });

  test('what the session was doing when it reported', () => {
    expect(one({ said: 'x', now: 'now: 2 background jobs still running — it will report again when they finish' }).word).toBe('Still working');
    expect(one({ said: 'x', now: '3 background jobs still running' }).word).toBe('Still working');
    expect(one({ said: 'x', now: `${IDLE}; next scheduled run 12:00 (#4)` }).word).toBe('Continues later');
    expect(one({ said: 'x', now: 'now: interrupted by a moa restart — it will not continue on its own' }).word).toBe('Cut by a restart');
    expect(one({ said: 'nothing — the turn ended without a final message, so it may have stopped mid-work.' })).toMatchObject({ word: 'Stopped without a message', lead: '', said: [] });
  });

  test('a message that talks about background jobs is not one that has them', () => {
    expect(one({ said: 'Fixed the line «2 background jobs still running».\n2 background jobs still running', now: '' }).word).toBe('Finished');
  });

  test('a question carries its own text, however many lines it has', () => {
    const r = one({ status: 'needs_input', now: WAITING, before: ['  asking (ask_id q_1): Mail or SMS?\nThe SMS costs 6 cents.', '  yours to handle: answer it'], said: 'Ready.' });
    expect(r).toMatchObject({ word: 'Asked a question', waits: 'permission', lead: 'Mail or SMS?', asking: 'Mail or SMS?\nThe SMS costs 6 cents.', said: ['Ready.'] });
  });

  test('a question already answered when it arrived does not ask for anybody', () => {
    const r = one({ status: 'needs_input', after: ['  answered (ask_id q_1) by you at 2026-12-28T09:00:00Z: Mail — already delivered to the session; do not relay it'] });
    expect(r.word).toBe('Question answered');
    expect(r.waits).toBeUndefined();
  });

  test('the user speaking in the session', () => {
    const wrote = parseReports(batch(`- ${A} — Waiting list\n  origin: owner\n  status: user_said\n  directory: /srv\n  the user wrote: Add the phone.\n    And the address.\n`), [{ id: A }])[0];
    expect(wrote).toMatchObject({ word: 'You wrote', lead: 'Add the phone.', user: 'Add the phone.\nAnd the address.' });
    const answered = parseReports(batch(`- ${A} — Waiting list\n  status: user_said\n  the user answered ask_id q_1 (Mail or SMS?): SMS\n  queued for the session, which it wakes; do not relay it\n`), [{ id: A }])[0];
    expect(answered).toMatchObject({ word: 'You answered', question: 'Mail or SMS?', user: 'SMS' });
  });

  test("a provider's error is its sentence, not its JSON", () => {
    expect(one({ status: 'failed', said: 'provider: HTTP 529: {"error": {"message": "The model is overloaded.", "type": "x"}}' }))
      .toMatchObject({ waits: 'error', lead: 'The model is overloaded.' });
  });

  test('the notice after a restart names the sessions it cut', () => {
    const text = `Report from a session of your project:\n\n- moa restarted at 09:12 UTC and cut these sessions of your project. None of them continues on its own.\n  - ${A} — Waiting list\n    was doing: tests\n${FOOTER}`;
    expect(parseReports(text, [{ id: A, title: 'Waiting list', status: 'restart' }])[0]).toMatchObject({ restart: true, word: 'Cut 1 session', lead: 'Waiting list' });
    const tasks = `Report from a session of your project:\n\n- After the restart, these linked tasks have a session that was working and is not anymore:\n  - #7 «Wine list» — session ${B} (stopped mid-turn). Continue it.\n${FOOTER}`;
    expect(parseReports(tasks, [])[0]).toMatchObject({ word: 'Stopped 1 task', lead: '#7 «Wine list»' });
  });
});

describe('a shortened report', () => {
  const cut = (head, tail) => one({ said: `${head}\n\n[... 1840 of 4140 characters truncated — read the whole message with the sessions tool: action=read, session_id=${A}, message_id=last ...]\n\n${tail}` }).said;

  test('keeps both ends and drops the words sliced by the cut and the notice', () => {
    const said = cut('The list works.\n\n- first point\n- sec', 'ond half of it\n\n### Left\n\n1. The mail.');
    expect(said).toEqual(['The list works.\n\n- first point', '\n### Left\n\n1. The mail.']);
  });

  test('a cut inside a code block closes it on one side and opens it on the other', () => {
    const [head, tail] = cut('Run this:\n\n```sh\nmake build\nmake te', 'st\nmake deploy\n```\n\nThat is **all**.');
    expect(head).toContain('```sh');
    expect(tail).toBe('```\nmake deploy\n```\n\nThat is **all**.');
  });
});

describe('a text it does not know is left to the caller', () => {
  test.each([
    ['prose', 'Something else entirely.'],
    ['empty', ''],
    ['an entry without a status', `Report:\n\n- ${A} — Waiting list\n  said something new\n${FOOTER}`],
    ['a session it cannot find', batch(entry(A, 'Waiting list', { said: 'Done.' }))],
  ])('%s', (name, text) => {
    expect(parseReports(text, [{ id: A, status: 'done' }, { id: B, status: 'done' }])).toEqual([]);
  });
});

test('the lead joins a bare heading to what it opens, and never quotes the book delta', () => {
  expect(leadLine('## Verdict\n\nGo. Nothing blocks it.')).toBe('Verdict: Go. Nothing blocks it.');
  expect(leadLine('```\ncode\n```')).toBe('code');
  expect(leadLine('## Book delta\n- none')).toBe('');
});
