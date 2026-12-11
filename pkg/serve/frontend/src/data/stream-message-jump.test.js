import { expect, test } from 'bun:test';
import { jumpRecordIndex, jumpStep } from './stream-message-jump.js';

test('a rendered message is landed on', () => {
  expect(jumpStep({ found: true, fetching: false, fetched: false })).toBe('land');
  expect(jumpStep({ found: true, fetching: false, fetched: true })).toBe('land');
});

test('a message the stream does not draw is fetched once, in one request', () => {
  expect(jumpStep({ found: false, fetching: false, fetched: false })).toBe('fetch');
  expect(jumpStep({ found: false, fetching: true, fetched: false })).toBe('wait');
});

test('a message still not drawn after its window arrived says so instead of looping', () => {
  expect(jumpStep({ found: false, fetching: false, fetched: true })).toBe('missing');
});

test('an ask_user answer is found through the row that folds its result', () => {
  const messages = [
    { role: 'user', _msg_id: 'u1' },
    { _type: 'tool_start', _msg_id: 'a1', tool_name: 'ask_user', _result_msg_id: 'r1' },
    { role: 'assistant', _msg_id: 'a2' },
  ];
  expect(jumpRecordIndex(messages, 'a2')).toBe(2);
  expect(jumpRecordIndex(messages, 'r1')).toBe(1);
  expect(jumpRecordIndex(messages, 'nope')).toBe(-1);
});

test('a jump waits for the init before treating cached history as missing', () => {
  expect(jumpStep({ found: false, hydrated: false, fetching: false, fetched: false })).toBe('wait');
  expect(jumpStep({ found: true, hydrated: false, fetching: false, fetched: false })).toBe('land');
  expect(jumpStep({ found: false, hydrated: true, fetching: false, fetched: false })).toBe('fetch');
});
