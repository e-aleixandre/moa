import { expect, test } from 'bun:test';
import { silenceAge, silentMinutes, silentSessions } from './silence.js';

const now = 10_000_000_000;
const min = (n) => now - n * 60000;

test('a running session quiet since the server said so is silent for that long', () => {
  expect(silentMinutes({ state: 'running', silentSince: min(42) }, now)).toBe(42);
});

test('a session that is not running, or runs jobs, or has no stamp, is not silent', () => {
  expect(silentMinutes({ state: 'idle', silentSince: min(42) }, now)).toBe(0);
  expect(silentMinutes({ state: 'permission', silentSince: min(42) }, now)).toBe(0);
  expect(silentMinutes({ state: 'running', silentSince: min(42), backgroundJobs: 1 }, now)).toBe(0);
  expect(silentMinutes({ state: 'running', silentSince: 0 }, now)).toBe(0);
  expect(silentMinutes({ state: 'running' }, now)).toBe(0);
});

test('the quietest session comes first', () => {
  const list = silentSessions({
    a: { id: 'a', state: 'running', silentSince: min(40) },
    b: { id: 'b', state: 'running', silentSince: min(90) },
    c: { id: 'c', state: 'running' },
  }, now);
  expect(list.map((s) => s.id)).toEqual(['b', 'a']);
});

test('ages read in minutes, hours, days', () => {
  expect(silenceAge(31)).toBe('31 min');
  expect(silenceAge(130)).toBe('2 h');
  expect(silenceAge(3000)).toBe('2 d');
});

test('a quiet run says so on its session row, in the warning tone', async () => {
  const { sessionRowReason } = await import('../layout/Sidebar/sessions.js');
  const quiet = { id: 's', state: 'running', silentSince: min(47), runStartedAtMs: min(120) };
  expect(sessionRowReason(quiet, now)).toEqual({ text: 'No activity · 47 min', tone: 'yellow' });
  expect(sessionRowReason({ ...quiet, silentSince: 0 }, now).text).toBe('Running · 2h');
});
