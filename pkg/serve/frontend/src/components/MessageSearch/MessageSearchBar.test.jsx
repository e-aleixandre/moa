// MessageSearchBar.test.jsx — the in-conversation search on the shared
// mini-dom with real hooks: it asks the server at a pause, lists the matches
// newest first, and every way of choosing one asks the stream for a jump.

import { afterEach, beforeEach, expect, mock, test } from 'bun:test';
import { h, render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../../testing/mini-dom.js';
import { store, setState } from '../../data/store.js';

const realHooks = { ...(await import('../../../node_modules/preact/hooks/dist/hooks.module.js')) };
mock.module('preact/hooks', () => realHooks);
const { MessageSearchBar, counterLabel, resultAuthor } = await import('./MessageSearchBar.jsx?real-hooks');

const wait = (ms) => new Promise((r) => setTimeout(r, ms));

function all(node, pred, out = []) {
  if (!node) return out;
  if (pred(node)) out.push(node);
  for (const child of node.childNodes || []) all(child, pred, out);
  return out;
}
const byClass = (root, cls) => all(root, (n) => String(n.className || n.getAttribute?.('class') || '').split(/\s+/).includes(cls));
const text = (node) => node?.textContent || '';
// fire calls a node's own listeners with the event a browser would build;
// mini-dom's dispatch carries no key.
function fire(node, type, props = {}) {
  const event = { type, target: node, currentTarget: node, preventDefault() {}, stopPropagation() {}, ...props };
  for (const [t, fns] of Object.entries(node.listeners)) {
    if (t.toLowerCase() === type) fns.forEach((fn) => fn.call(node, { ...event, type: t }));
  }
}

let restoreDom;
let savedFetch;
let root;
let requests;

beforeEach(() => {
  savedFetch = Object.getOwnPropertyDescriptor(globalThis, 'fetch');
  restoreDom = installMiniDom();
  root = document.createElement('div');
  requests = [];
  setState({ messageSearch: { sessionId: 's1', seq: 1 }, messageJump: null });
});

afterEach(() => {
  act(() => render(null, root));
  restoreDom();
  if (savedFetch) Object.defineProperty(globalThis, 'fetch', savedFetch);
  else delete globalThis.fetch;
  setState({ messageSearch: null, messageJump: null });
});

function answer(body) {
  globalThis.fetch = async (path) => {
    requests.push(path);
    return new Response(JSON.stringify(body), { status: 200 });
  };
}

const matches = [
  { id: 'm9', role: 'assistant', timestamp: 1765378620, snippet: 'Fixed formatAmount(cents, currency) now uses Intl' },
  { id: 'm2', role: 'user', timestamp: 1765100000, snippet: 'agreed to keep ISO 4217 Currency codes', before_compact: true },
];

async function type(value) {
  const input = byClass(root, 'msearch-input')[0];
  input.value = value;
  await act(async () => { fire(input, 'input'); });
  await act(async () => { await wait(260); });
}

test('the counter names the position and admits a list cut at the limit', () => {
  expect(counterLabel(1, matches, 2)).toBe('2 / 2');
  expect(counterLabel(0, matches, 80)).toBe('1 / 2+');
  expect(counterLabel(0, [], 0)).toBe('');
});

test('authors read as people, not roles', () => {
  expect(resultAuthor({ role: 'user' })).toBe('You');
  expect(resultAuthor({ role: 'user', author: 'Billing' })).toBe('Billing');
  expect(resultAuthor({ role: 'assistant' }, 'Acme')).toBe('Acme');
  expect(resultAuthor({ role: 'ask_user' })).toBe('Answer');
});

test('typing searches this session once, at a pause, and lists the matches', async () => {
  answer({ matches, total: 2, has_more: false });
  act(() => render(h(MessageSearchBar, { sessionId: 's1', agentName: 'Acme' }), root));
  await type('c');
  expect(requests).toHaveLength(0);
  await type('currency');
  expect(requests).toEqual(['/api/sessions/s1/search?q=currency&limit=50']);
  const rows = byClass(root, 'msearch-row');
  expect(rows).toHaveLength(2);
  expect(text(byClass(root, 'msearch-count')[0])).toBe('1 / 2');
  expect(byClass(rows[1], 'msearch-pill').map(text)).toEqual(['Before compaction']);
  expect(byClass(rows[0], 'msearch-hl').map(text)).toEqual(['currency']);
  expect(byClass(rows[1], 'msearch-hl').map(text)).toEqual(['Currency']);
});

test('a tap or ↵ asks the stream to jump to that message, with the words to light', async () => {
  answer({ matches, total: 2, has_more: false });
  act(() => render(h(MessageSearchBar, { sessionId: 's1' }), root));
  await type('currency');
  act(() => byClass(root, 'msearch-row')[1].dispatch('click'));
  expect(store.get().messageJump).toMatchObject({ sessionId: 's1', msgId: 'm2', terms: ['currency'] });
  expect(text(byClass(root, 'msearch-count')[0])).toBe('2 / 2');
  const input = byClass(root, 'msearch-input')[0];
  act(() => fire(input, 'keydown', { key: 'ArrowDown' }));
  act(() => fire(input, 'keydown', { key: 'Enter' }));
  expect(store.get().messageJump.msgId).toBe('m9');
});

test('Escape closes the search', async () => {
  answer({ matches: [], total: 0 });
  act(() => render(h(MessageSearchBar, { sessionId: 's1' }), root));
  const input = byClass(root, 'msearch-input')[0];
  act(() => fire(input, 'keydown', { key: 'Escape' }));
  expect(store.get().messageSearch).toBe(null);
});

test('no matches says so and suggests the next step', async () => {
  answer({ matches: [], total: 0, has_more: false });
  act(() => render(h(MessageSearchBar, { sessionId: 's1' }), root));
  await type('zzz');
  expect(text(byClass(root, 'msearch-note')[0])).toContain('Try other words');
  expect(text(byClass(root, 'msearch-count')[0])).toBe('No matches');
});

test('choosing a match folds the list to the bar; the input or the counter brings it back', async () => {
  answer({ matches, total: 2, has_more: false });
  act(() => render(h(MessageSearchBar, { sessionId: 's1' }), root));
  await type('currency');
  expect(byClass(root, 'msearch-row')).toHaveLength(2);
  act(() => byClass(root, 'msearch-row')[1].dispatch('click'));
  expect(byClass(root, 'msearch-row')).toHaveLength(0);
  expect(byClass(root, 'msearch-bar')).toHaveLength(1);
  act(() => fire(byClass(root, 'msearch-count')[0], 'click'));
  expect(byClass(root, 'msearch-row')).toHaveLength(2);
  act(() => fire(byClass(root, 'msearch-btn')[1], 'click'));
  expect(byClass(root, 'msearch-row')).toHaveLength(0);
  act(() => fire(byClass(root, 'msearch-input')[0], 'click'));
  expect(byClass(root, 'msearch-row')).toHaveLength(2);
});

test('on a phone the bar offers Cancel until a match is chosen, then Done', async () => {
  answer({ matches, total: 2, has_more: false });
  act(() => render(h(MessageSearchBar, { sessionId: 's1', phone: true }), root));
  await type('currency');
  expect(text(byClass(root, 'msearch-cancel')[0])).toBe('Cancel');
  act(() => byClass(root, 'msearch-row')[0].dispatch('click'));
  expect(text(byClass(root, 'msearch-cancel')[0])).toBe('Done');
});
