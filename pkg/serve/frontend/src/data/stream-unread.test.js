import { afterAll, afterEach, beforeEach, expect, mock, test } from 'bun:test';
import { h, render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../testing/mini-dom.js';
import { store, setState } from './store.js';
import { loadSessions } from './session-actions.js';
import { setActiveSession } from './tile-actions.js';
import { handleWsInit } from './ws/init.js';
import { projectStream } from './stream-model.js';
import { __resetReadCursorForTests } from './read-cursor.js';

// Other render tests replace preact/hooks process-wide. Exercise the real visit.
const originalHooks = { ...(await import('preact/hooks')) };
const hooks = { ...(await import('../../node_modules/preact/hooks/dist/hooks.module.js')) };
mock.module('preact/hooks', () => hooks);
afterAll(() => { mock.module('preact/hooks', () => originalHooks); });
const { useUnreadVisit, __resetVisitsForTests } = await import('./stream-unread.js?real-hooks');

const reply = (id) => ({ role: 'assistant', msg_id: id, content: [{ type: 'text', text: id }] });
const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
let restore, root, scroller, visit, frame, cursor, progress;

// A long reply: landing on its divider is not yet reading its last line.
function Transcript({ session }) {
  visit = useUnreadVisit({
    session, blocks: projectStream(session), containerRef: { current: scroller },
    contentRef: { current: { querySelectorAll: () => [] } },
    placeReadAnchor: () => { scroller.scrollTop = 0; }, stickToBottom: { current: false },
  });
  return null;
}

function show(id) {
  setActiveSession(id);
  act(() => render(h(Transcript, { key: id, session: store.get().sessions[id] }), root));
}

beforeEach(async () => {
  const saved = store.get();
  const { fetch, requestAnimationFrame, cancelAnimationFrame } = globalThis;
  const restoreDOM = installMiniDom();
  restore = () => {
    restoreDOM();
    Object.assign(globalThis, { fetch, requestAnimationFrame, cancelAnimationFrame });
    setState(saved);
  };
  root = document.createElement('div');
  scroller = {
    scrollTop: 0, scrollHeight: 1200, clientHeight: 400,
    getBoundingClientRect: () => ({ bottom: 400 }), querySelector: () => ({}),
  };
  globalThis.requestAnimationFrame = (fn) => { frame = fn; return 1; };
  globalThis.cancelAnimationFrame = () => { frame = null; };
  cursor = 'a0';
  progress = 'working';
  globalThis.fetch = async (path, opts) => {
    if (path === '/api/sessions?include=owners') return Response.json([
      { id: 'owner', state: 'idle', kind: 'owner', brief_progress: progress },
      { id: 'other', state: 'idle' },
    ]);
    if (path === '/api/sessions/owner/read-cursor' && opts.method === 'POST') {
      cursor = JSON.parse(opts.body).msg_id;
      return Response.json({ read_through_msg_id: cursor });
    }
    throw new Error(`Unexpected request: ${path}`);
  };
  setState({ sessions: {}, sessionsLoaded: true, activeSession: null, isMobile: true, tileTree: null, view: null, inboxOpen: false });
  await loadSessions();
  handleWsInit('owner', { messages: [reply('a0'), reply('a1')], read_through_msg_id: cursor });
  show('owner');
  frame();
  expect(visit.divider).toMatchObject({ count: 1, beforeProseMsgId: 'a1' });
});

afterEach(() => {
  act(() => render(null, root));
  __resetVisitsForTests();
  __resetReadCursorForTests();
  restore();
});

function readToBottom() {
  scroller.scrollTop = scroller.scrollHeight - scroller.clientHeight;
  visit.onScroll();
  frame();
}

function returnWithTwoReplies() {
  handleWsInit('owner', {
    delta_base: 'a1', messages: [reply('a2'), reply('a3')], read_through_msg_id: cursor,
  });
  show('owner');
  expect(visit.divider).toMatchObject({ count: 2, beforeProseMsgId: 'a2', afterMsgId: 'a1' });
  expect(scroller.scrollTop).toBe(0);
}

test('a roster refresh while reading must not strand the divider on the reply just read', async () => {
  progress = 'done'; // a changed roster row, not a no-op poll
  await loadSessions();
  show('owner');
  expect(store.get().sessions.owner.briefProgress).toBe('done');
  readToBottom();
  show('other');
  await wait(1600); // beyond both the cursor POST and the layout remount grace
  returnWithTwoReplies();
  expect(cursor).toBe('a1');
});

test('a quick session switch is a new visit even within the layout remount grace', async () => {
  readToBottom();
  await wait(500);
  expect(cursor).toBe('a1');
  show('other');
  returnWithTwoReplies();
});

test('remounting the same visible conversation keeps its divider as the cursor moves', () => {
  readToBottom();
  expect(store.get().sessions.owner.readThroughMsgId).toBe('a1');
  act(() => render(null, root));
  show('owner');
  expect(visit.divider).toMatchObject({ count: 1, beforeProseMsgId: 'a1' });
});
