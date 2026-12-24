// ColdReturnDivider.test.jsx — the divider on the shared mini-dom with real
// hooks: it appears only for an expired cache with something to clear, and
// Keep it / Undo save the choice.

import { afterEach, beforeEach, expect, jest, mock, test } from 'bun:test';
import { h, render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../../testing/mini-dom.js';
import { store, setState, updateSession } from '../../data/store.js';

const realHooks = { ...(await import('../../../node_modules/preact/hooks/dist/hooks.module.js')) };
mock.module('preact/hooks', () => realHooks);
const { ColdReturnDivider } = await import('./ColdReturnDivider.jsx');

const savedFetch = globalThis.fetch;
let restoreDom, root, requests, respond;

const text = () => root.textContent || '';
const flush = async () => { for (let i = 0; i < 20; i++) await Promise.resolve(); };
// Effects run as an act ends, so what they ask for is answered in the next.
const settle = () => act(flush);
const draw = async () => {
  act(() => render(h(ColdReturnDivider, { session: store.get().sessions.s1 }), root));
  await settle();
};
const patch = async (p) => { updateSession('s1', p); await draw(); };
const tap = async () => {
  await act(async () => { root.querySelector('.ud-action').dispatch('click'); await flush(); });
  await draw();
};

beforeEach(async () => {
  jest.useFakeTimers();
  restoreDom = installMiniDom();
  root = document.createElement('div');
  requests = [];
  respond = (method, body) => ({ can_drop: true, keep: !!body?.keep });
  globalThis.fetch = async (path, opts) => {
    const body = opts.body ? JSON.parse(opts.body) : undefined;
    requests.push([opts.method, path, body]);
    const answer = JSON.stringify(respond(opts.method, body));
    // A real Response needs the event loop, which the fake clock holds.
    return { ok: true, status: 200, text: async () => answer };
  };
  setState({ sessions: { s1: {
    id: 's1', state: 'idle', model: 'm', messages: [{ _msg_id: 'a1' }], cacheExpiresAt: Date.now() - 1000,
  } } });
});

afterEach(() => {
  act(() => render(null, root));
  restoreDom();
  jest.useRealTimers();
  globalThis.fetch = savedFetch;
  setState({ sessions: {} });
});

test('says what sending clears, and Keep it and Undo save the choice', async () => {
  await draw();
  expect(text()).toBe('Old tool output clears when you sendKeep itEvery message stays');
  await tap();
  expect(requests.at(-1)).toEqual(['POST', '/api/sessions/s1/cold-return', { keep: true }]);
  expect(text()).toBe('Keeping old tool outputUndo');
  await tap();
  expect(requests.at(-1)).toEqual(['POST', '/api/sessions/s1/cold-return', { keep: false }]);
  expect(text()).toContain('Old tool output clears when you send');
});

test('a warm cache is not asked about until it expires', async () => {
  updateSession('s1', { cacheExpiresAt: Date.now() + 20000 });
  await draw();
  expect(requests).toHaveLength(0);
  act(() => { jest.advanceTimersByTime(30000); });
  await settle();
  expect(requests).toHaveLength(1);
  expect(text()).toContain('Keep it');
});

test('nothing to clear draws nothing', async () => {
  respond = () => ({ can_drop: false, keep: false });
  await draw();
  expect(requests).toHaveLength(1);
  expect(text()).toBe('');
});

test('sending hides it, and the old answer is not reused for the next message', async () => {
  await draw();
  await patch({ state: 'running', messages: [{ _msg_id: 'a1' }, { _msg_id: 'u2' }] });
  expect(text()).toBe('');
  respond = () => ({ can_drop: false, keep: false });
  await patch({ state: 'idle' });
  expect(requests).toHaveLength(2);
  expect(text()).toBe('');
});

test('a failed question is asked again', async () => {
  const ok = respond;
  respond = () => { throw new Error('offline'); };
  await draw();
  expect(text()).toBe('');
  respond = ok;
  act(() => { jest.advanceTimersByTime(15000); });
  await settle();
  expect(text()).toContain('Keep it');
});
