import { afterEach, beforeEach, expect, test } from 'bun:test';
import { store, setState } from './store.js';
import {
  advanceReadCursor, laterCursor, readableIdAt, recordIndex, unreadAfter, __resetReadCursorForTests,
} from './read-cursor.js';
import { blockForRecord, decideVisitAnchor, dividerFor } from './stream-unread.js';
import { projectStream } from './stream-model.js';

const user = (id, text = 'hi', extra = {}) => ({ role: 'user', _msg_id: id, content: [{ type: 'text', text }], ...extra });
const reply = (id, text = 'done') => ({ role: 'assistant', _msg_id: id, content: [{ type: 'text', text }] });
const tool = (id, callId) => ({ _type: 'tool_start', _msg_id: id, tool_call_id: callId, tool_name: 'read', args: { path: 'a' }, status: 'done' });

const transcript = [
  user('u1'), reply('a1', 'first'),
  user('u2'), reply('a2', 'second'), tool('a2', 't1'), reply('a3', 'third'),
  reply('a4', 'fourth'),
];

function session(extra = {}) {
  return { id: 's1', messages: transcript, readThroughMsgId: 'a1', historyHydrated: true, ...extra };
}

let posts;
const realFetch = globalThis.fetch;
beforeEach(() => {
  posts = [];
  globalThis.fetch = async (path, opts) => {
    posts.push({ path, body: JSON.parse(opts.body) });
    return new Response(JSON.stringify({ read_through_msg_id: JSON.parse(opts.body).msg_id }), { status: 200 });
  };
  setState({ sessions: { s1: session() } });
});
afterEach(() => {
  globalThis.fetch = realFetch;
  __resetReadCursorForTests();
});

test('new messages are the assistant replies after the cursor, never the user\'s own', () => {
  expect(unreadAfter(session())).toEqual({ afterIndex: 1, firstIndex: 3, count: 3, partial: false });
  expect(unreadAfter(session({ readThroughMsgId: 'a4' }))).toBeNull();
  // Nothing read yet: every reply is new.
  expect(unreadAfter(session({ readThroughMsgId: '' }))?.count).toBe(4);
  // An unknown cursor (old server) shows nothing.
  expect(unreadAfter(session({ readThroughMsgId: undefined }))).toBeNull();
});

test('a cursor older than the loaded history counts what is held and says there is more', () => {
  const truncated = session({ readThroughMsgId: 'gone', historyTruncated: true });
  expect(unreadAfter(truncated)).toEqual({ afterIndex: -1, firstIndex: 1, count: 4, partial: true });
  // Fully loaded and not there: a branch the user left, nothing is news.
  expect(unreadAfter(session({ readThroughMsgId: 'gone' }))).toBeNull();
});

test('reading a message reads every record it became', () => {
  expect(recordIndex(transcript, 'a2')).toBe(4);
  expect(readableIdAt(transcript, 4)).toEqual({ id: 'a2', index: 4 });
  const optimistic = [...transcript, { ...user('local'), _optimistic: true }];
  expect(readableIdAt(optimistic, 7)).toEqual({ id: 'a4', index: 6 });
});

test('the later of two cursors wins, whichever arrives last', () => {
  expect(laterCursor(transcript, 'a3', 'a1')).toBe('a3');
  expect(laterCursor(transcript, 'a1', 'a3')).toBe('a3');
  expect(laterCursor(transcript, undefined, '')).toBe('');
  // The server's word on a message this client does not hold is taken.
  expect(laterCursor(transcript, 'a3', 'elsewhere')).toBe('elsewhere');
});

test('advancing moves the store at once and posts the furthest point once', async () => {
  advanceReadCursor('s1', 3);
  advanceReadCursor('s1', 5);
  advanceReadCursor('s1', 2); // behind: ignored
  expect(store.get().sessions.s1.readThroughMsgId).toBe('a3');
  await new Promise((r) => setTimeout(r, 500));
  expect(posts).toEqual([{ path: '/api/sessions/s1/read-cursor', body: { msg_id: 'a3' } }]);
});

test('a hidden page marks nothing read', async () => {
  const hidden = Object.getOwnPropertyDescriptor(globalThis, 'document');
  globalThis.document = { hidden: true };
  try {
    advanceReadCursor('s1', 6);
  } finally {
    if (hidden) Object.defineProperty(globalThis, 'document', hidden);
    else delete globalThis.document;
  }
  expect(store.get().sessions.s1.readThroughMsgId).toBe('a1');
  await new Promise((r) => setTimeout(r, 500));
  expect(posts).toEqual([]);
});

test('the divider sits above the block of the first new reply and counts what follows', () => {
  const s = session();
  const blocks = projectStream(s);
  const anchor = decideVisitAnchor(s);
  expect(anchor).toEqual({ firstMsgId: 'a2', afterMsgId: 'a1', partial: false });
  const divider = dividerFor(anchor, s, blocks);
  expect(divider.beforeBlockId).toBe(blockForRecord(blocks, 3).id);
  expect(blocks.find((b) => b.id === divider.beforeBlockId).kind).toBe('document');
  expect(divider.count).toBe(3);
  // It stays while the cursor moves under it during the visit…
  expect(dividerFor(anchor, { ...s, readThroughMsgId: 'a4' }, blocks)?.beforeBlockId).toBe(divider.beforeBlockId);
  // …and is retired once the reader replies below it.
  const replied = { ...s, messages: [...transcript, user('u3', 'ok')] };
  expect(dividerFor(anchor, replied, projectStream(replied))).toBeNull();
  // An owner's message is not the reader replying.
  const owner = { ...s, messages: [...transcript, user('o1', 'task', { custom: { source: 'owner', owner_name: 'Ops' } })] };
  expect(dividerFor(anchor, owner, projectStream(owner))).not.toBeNull();
});
