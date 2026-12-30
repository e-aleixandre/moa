import { afterEach, beforeEach, expect, test } from 'bun:test';
import { REQUEST_HEADERS } from './api.js';
import { containChatErrors, reportChatError } from './chat-error.js';

const session = '0123456789abcdef01234567';
const build = '012345abcdef';
const fetchBefore = globalThis.fetch;
let sent;

beforeEach(() => {
  globalThis.__MOA_BUILD_ID__ = build;
  globalThis.__MOA_TEST_CHAT_ERRORS__ = true;
  sent = [];
  globalThis.fetch = async (path, opts) => { sent.push({ path, ...opts }); };
});
afterEach(() => {
  globalThis.fetch = fetchBefore;
  delete globalThis.__MOA_BUILD_ID__;
  delete globalThis.__MOA_TEST_CHAT_ERRORS__;
});

test('test bundles fail loudly unless a recovery test opts in explicitly', () => {
  for (const flag of [undefined, false, 1, 'true', true]) {
    globalThis.__MOA_TEST_CHAT_ERRORS__ = flag;
    expect(containChatErrors()).toBe(flag === true);
  }
});

test('only parent id, enums and app.js coordinates reach the protected POST', () => {
  const error = {
    name: 'TypeError', message: 'private', args: 'private', result: 'private',
    stack: `TypeError: private app.js:1:2
    at private (https://private.example/build/${build}/app.js:12:345)
    at https://private.example/otherapp.js:23:34
    at https://private.example/other.js?private=app.js:3:4
private@https://private.example/build/${build}/app.js:1:98765`,
  };
  reportChatError(error, `${session}:private-job`, 'mcp__private__tool');
  expect(sent).toHaveLength(1);
  expect(sent[0]).toMatchObject({ path: '/api/chat-error', method: 'POST', redirect: 'error', referrerPolicy: 'no-referrer' });
  expect(sent[0].headers).toBe(REQUEST_HEADERS);
  expect(JSON.parse(sent[0].body)).toEqual({
    build_id: build, session_id: session, kind: 'mcp', name: 'TypeError', trace: [[12, 345], [1, 98765]],
  });
});

test('recognized row families retain their kind; arbitrary names never get through', async () => {
  const { reportChatError } = await import('./chat-error.js?kinds');
  const kinds = [
    'user', 'assistant', 'ledger', 'delegation', 'event', 'file', 'skill', 'document',
    'streaming', 'conversation', 'antigravity', 'antigravity_approval', 'acp', 'acp_approval', 'bash', 'recall', 'read_session', 'tool_search',
  ];
  for (const kind of [...kinds, 'private', '__proto__', null]) {
    reportChatError({ name: 'PrivateError' }, session, kind);
  }
  expect(sent.map(r => JSON.parse(r.body).kind)).toEqual([...kinds, 'unknown']);
  expect(JSON.parse(sent.at(-1).body)).toEqual({
    name: 'Error', kind: 'unknown', build_id: build, session_id: session, trace: [],
  });
});

test('current app.js frames only, at most five bounded positive integer pairs', () => {
  const stack = [
    'Error: private app.js:1:2',
    '    at https://private.example/build/000000000000/app.js:1:2',
    '    at https://private.example/build/012345abcdef/app.js?token=secret:1:2',
    '    at https://private.example/app.js:0:20',
    '    at https://private.example/app.js:1:10000000',
    ...[1, 2, 3, 4, 5, 6].map(n => `    at http://localhost:7300/build/${build}/app.js:1:${n}`),
  ].join('\n');
  reportChatError({ name: 'SyntaxError', stack }, session, 'document');
  expect(JSON.parse(sent[0].body).trace).toEqual([[1, 1], [1, 2], [1, 3], [1, 4], [1, 5]]);
});

test('missing or malformed IDs, non-string ids and throwing properties are safe', () => {
  for (const id of ['', 'private', session.slice(1), session + '0', session + ':', [session]]) {
    reportChatError({}, id, 'conversation');
  }
  reportChatError({ get name() { throw new Error('private'); } }, session, 'conversation');
  reportChatError({ get stack() { throw new Error('private'); } }, session, 'conversation');
  for (const id of ['', 'secret', build + '0', null, 123456789012]) {
    globalThis.__MOA_BUILD_ID__ = id;
    reportChatError({}, session, 'conversation');
  }
  expect(sent).toHaveLength(0);
});

test('one attempt across sessions per sanitized signature and build, including failures', async () => {
  let attempts = 0;
  globalThis.fetch = () => {
    attempts++;
    if (attempts === 1) throw new Error('offline');
    if (attempts === 2) return Promise.reject(new Error('offline'));
    return Promise.resolve(new Response(null, { status: 401 }));
  };
  for (const id of [build, '112345abcdef', '212345abcdef', build]) {
    globalThis.__MOA_BUILD_ID__ = id;
    reportChatError(new RangeError('a'), session, 'ledger');
    reportChatError(new RangeError('b'), 'f'.repeat(24), 'ledger');
  }
  await Promise.resolve();
  expect(attempts).toBe(3);
});

test('a flood of distinct errors stops at a hard cap, without evicting and retrying', async () => {
  const { reportChatError } = await import('./chat-error.js?cap');
  for (let i = 1; i <= 50; i++) reportChatError({ stack: `    at app.js:1:${i}` }, session, 'read');
  reportChatError({ stack: '    at app.js:1:1' }, session, 'read');
  expect(sent).toHaveLength(20);
});
