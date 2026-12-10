// UnreadDivider.test.jsx — the divider on the shared mini-dom with real hooks:
// Summarize is offered only when it saves reading, asks the server only when
// tapped, and every line of the answer jumps to its message.

import { afterEach, beforeEach, expect, mock, test } from 'bun:test';
import { h, render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../../testing/mini-dom.js';

const realHooks = { ...(await import('../../../node_modules/preact/hooks/dist/hooks.module.js')) };
mock.module('preact/hooks', () => realHooks);
const { UnreadDivider, newMessagesLabel } = await import('./UnreadDivider.jsx?real-hooks');

const flush = () => new Promise((r) => setTimeout(r, 0));

function all(node, pred, out = []) {
  if (!node) return out;
  if (pred(node)) out.push(node);
  for (const child of node.childNodes || []) all(child, pred, out);
  return out;
}
const byClass = (root, cls) => all(root, (n) => String(n.className || n.getAttribute?.('class') || '').split(/\s+/).includes(cls));
const text = (node) => node?.textContent || '';

let restoreDom;
let savedFetch;
let root;
let requests;

beforeEach(() => {
  savedFetch = Object.getOwnPropertyDescriptor(globalThis, 'fetch');
  restoreDom = installMiniDom();
  root = document.createElement('div');
  requests = [];
});

afterEach(() => {
  act(() => render(null, root));
  restoreDom();
  if (savedFetch) Object.defineProperty(globalThis, 'fetch', savedFetch);
  else delete globalThis.fetch;
});

function answer(status, body) {
  globalThis.fetch = async (path, opts) => {
    requests.push({ path, body: JSON.parse(opts.body) });
    return new Response(typeof body === 'string' ? body : JSON.stringify(body), { status });
  };
}

test('the label counts the new messages, with a plus when more came before', () => {
  expect(newMessagesLabel(1, false)).toBe('1 new message');
  expect(newMessagesLabel(8, false)).toBe('8 new messages');
  expect(newMessagesLabel(50, true)).toBe('50+ new messages');
});

test('two new messages are not worth a summary', () => {
  act(() => render(h(UnreadDivider, { sessionId: 's1', count: 2, afterMsgId: 'a1' }), root));
  expect(text(byClass(root, 'ud-label')[0])).toBe('2 new messages');
  expect(byClass(root, 'ud-action')).toHaveLength(0);
});

test('Summarize asks once, on tap, and each line jumps to its message', async () => {
  answer(200, { items: [{ text: 'Waiting on your approval', msg_id: 'm7' }, { text: 'Tests pass', msg_id: 'm9' }], messages: 8, model: 'Haiku' });
  const jumps = [];
  act(() => render(h(UnreadDivider, { sessionId: 's1', count: 8, afterMsgId: 'a1', onJump: (id) => jumps.push(id) }), root));
  expect(requests).toHaveLength(0);
  await act(async () => { byClass(root, 'ud-action')[0].dispatch('click'); await flush(); await flush(); });
  expect(requests).toEqual([{ path: '/api/sessions/s1/unread-summary', body: { after_msg_id: 'a1' } }]);
  const items = byClass(root, 'ud-item');
  expect(items.map(text)).toEqual(['Waiting on your approval', 'Tests pass']);
  act(() => items[1].dispatch('click'));
  expect(jumps).toEqual(['m9']);
  // Collapsing keeps the answer; closing brings the button back.
  act(() => byClass(root, 'ud-toggle')[0].dispatch('click'));
  expect(byClass(root, 'ud-item')).toHaveLength(0);
  act(() => byClass(root, 'ud-close')[0].dispatch('click'));
  expect(byClass(root, 'ud-card')).toHaveLength(0);
  expect(byClass(root, 'ud-action')).toHaveLength(1);
});

test('a missing Summaries model reads as the server worded it, with a retry', async () => {
  answer(503, 'The Summaries model is not available (no working account for gpt-x). Pick one with a working account in Settings → Providers & Models.');
  act(() => render(h(UnreadDivider, { sessionId: 's1', count: 4, afterMsgId: '' }), root));
  await act(async () => { byClass(root, 'ud-action')[0].dispatch('click'); await flush(); await flush(); });
  const error = byClass(root, 'ud-error')[0];
  expect(text(error)).toContain('The Summaries model is not available');
  expect(text(error)).not.toContain('503');
  expect(byClass(root, 'ud-retry')).toHaveLength(1);
});
