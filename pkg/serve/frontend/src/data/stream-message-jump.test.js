import { expect, test } from 'bun:test';
import { jumpStep, MAX_JUMP_PAGES } from './stream-message-jump.js';

test('a rendered message is landed on', () => {
  expect(jumpStep({ found: true, loaded: true, paging: { hasMore: true }, pagesTried: 0 })).toBe('land');
});

test('a message beyond the loaded window pages back, a page at a time', () => {
  expect(jumpStep({ found: false, loaded: false, paging: { hasMore: true, loading: false }, pagesTried: 0 })).toBe('page');
  expect(jumpStep({ found: false, loaded: false, paging: { hasMore: true, loading: true }, pagesTried: 1 })).toBe('wait');
});

test('past the page budget, or with nothing left to load, the context sheet shows it', () => {
  expect(jumpStep({ found: false, loaded: false, paging: { hasMore: true }, pagesTried: MAX_JUMP_PAGES })).toBe('context');
  expect(jumpStep({ found: false, loaded: false, paging: { hasMore: false }, pagesTried: 0 })).toBe('context');
});

test('a loaded record the stream draws nowhere still ends on the message', () => {
  expect(jumpStep({ found: false, loaded: true, paging: { hasMore: true }, pagesTried: 0 })).toBe('context');
});
