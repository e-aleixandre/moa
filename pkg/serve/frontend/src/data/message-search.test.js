import { afterEach, expect, test } from 'bun:test';
import { store, setState } from './store.js';
import {
  cleanSnippet, foldWithMap, highlightParts, highlightRanges, isMessageSearchShortcut, openMessageSearch,
  closeMessageSearch, queryTerms, requestMessageJump, searchWhen, __resetMessageSearchForTests,
} from './message-search.js';

afterEach(() => {
  setState({ messageSearch: null, messageJump: null });
  __resetMessageSearchForTests();
});

test('folding drops case and accents and maps back to the original', () => {
  const { folded, map } = foldWithMap('Café ÑU');
  expect(folded).toBe('cafe nu');
  expect(map[3]).toBe(3);
  expect(map[folded.length]).toBe('Café ÑU'.length);
});

test('query terms keep quoted phrases whole and reduce operators to words', () => {
  expect(queryTerms('Invoice "Currency  code" deploy* -noise')).toEqual(['currency code', 'invoice', 'deploy']);
  expect(queryTerms('   ')).toEqual([]);
});

test('a folded query lights the accented original', () => {
  expect(highlightRanges('El CAFÉ y el café', ['cafe'])).toEqual([[3, 7], [13, 17]]);
  const parts = highlightParts('Fixed formatAmount(cents, currency)', queryTerms('CURRENCY'));
  expect(parts.filter((p) => p.hit).map((p) => p.text)).toEqual(['currency']);
  expect(parts.map((p) => p.text).join('')).toBe('Fixed formatAmount(cents, currency)');
});

test('overlapping terms merge into one mark', () => {
  expect(highlightRanges('invoices', ['invoice', 'voices'])).toEqual([[0, 8]]);
});

test('results are dated by the hour today and yesterday, by distance within a week', () => {
  const now = new Date(2026, 11, 10, 15, 0).getTime();
  expect(searchWhen(new Date(2026, 11, 10, 10, 35).getTime() / 1000, now)).toMatch(/^Today · 10:35$/);
  expect(searchWhen(new Date(2026, 11, 9, 9, 5).getTime() / 1000, now)).toMatch(/^Yesterday · 09:05$/);
  expect(searchWhen(new Date(2026, 11, 7, 9, 5).getTime() / 1000, now)).toBe('3 days ago');
  expect(searchWhen(0, now)).toBe('');
});

test('⌘F belongs to the desktop conversation with nothing over it', () => {
  const key = (extra = {}) => ({ key: 'f', metaKey: true, ...extra });
  const desk = { isMobile: false, view: null, paletteOpen: false };
  expect(isMessageSearchShortcut(key(), desk, false)).toBe(true);
  expect(isMessageSearchShortcut(key({ metaKey: false, ctrlKey: true }), desk, false)).toBe(true);
  expect(isMessageSearchShortcut(key({ shiftKey: true }), desk, false)).toBe(false);
  expect(isMessageSearchShortcut(key(), { ...desk, view: 'grid' }, false)).toBe(false);
  expect(isMessageSearchShortcut(key(), { ...desk, paletteOpen: true }, false)).toBe(false);
  expect(isMessageSearchShortcut(key(), { ...desk, isMobile: true }, false)).toBe(false);
  expect(isMessageSearchShortcut(key(), desk, true)).toBe(false);
});

test('the search is opened per conversation and every jump is a new request', () => {
  openMessageSearch('s1');
  expect(store.get().messageSearch.sessionId).toBe('s1');
  closeMessageSearch();
  expect(store.get().messageSearch).toBe(null);
  requestMessageJump('s1', 'm1', { terms: ['x'] });
  const first = store.get().messageJump;
  requestMessageJump('s1', 'm1');
  expect(store.get().messageJump.seq).toBeGreaterThan(first.seq);
  expect(first).toMatchObject({ sessionId: 's1', msgId: 'm1', terms: ['x'] });
});

test('snippets read as one line of words, without escaped breaks or markdown marks', () => {
  expect(cleanSnippet('**Fixed** the `formatAmount`\\n## Notes\\tdone')).toBe('Fixed the formatAmount Notes done');
  expect(cleanSnippet('unos segundos de \\"vacío\\"')).toBe('unos segundos de "vacío"');
});
