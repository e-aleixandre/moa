import { test, expect, beforeEach } from 'bun:test';
import { store, setState } from './store.js';
import { handleWsInit, handleWsPermissionRequest, handleWsPermissionResolved } from './ws-handlers.js';
import { addPermissionRule, loadSessions, resolvePermission } from './session-actions.js';
import { getToasts, removeToast } from './notifications.js';
import { __resetForYouForTests } from './for-you.js';

const ask = (id) => ({ id, tool_name: 'bash', args: { command: `run ${id}` }, allow_pattern: '' });
const session = () => store.get().sessions.s1;
const shown = () => session().pendingPerm?.id ?? null;
const waiting = () => session().pendingPerms.map((p) => p.id);
let answer;

beforeEach(() => {
  __resetForYouForTests();
  getToasts().forEach(({ id }) => removeToast(id));
  answer = () => new Response(null, { status: 204 });
  globalThis.fetch = async (path) => (/\/permission$/.test(path) ? answer() : Response.json({}));
  setState({ sessions: { s1: { id: 's1', state: 'running', messages: [], subagents: {} } }, isMobile: true, activeSession: 's1' });
});

test('a new permission waits its turn behind the one on screen', () => {
  handleWsPermissionRequest('s1', ask('a'));
  const first = session().pendingPerm;
  handleWsPermissionRequest('s1', ask('b'));
  handleWsPermissionRequest('s1', ask('b')); // told twice around a reconnect
  expect(session().pendingPerm).toBe(first);
  expect(waiting()).toEqual(['a', 'b']);
});

test('answering one shows the next at once', async () => {
  for (const id of ['a', 'b', 'c']) handleWsPermissionRequest('s1', ask(id));
  await resolvePermission('s1', 'a', true);
  expect(shown()).toBe('b');
  handleWsPermissionResolved('s1', { id: 'a' }); // the server's own word, later
  expect(shown()).toBe('b');
  await resolvePermission('s1', 'c', false); // from For you
  expect(waiting()).toEqual(['b']);
  await resolvePermission('s1', 'b', true);
  expect(shown()).toBe(null);
});

test('one cancelled or answered elsewhere gives way to the next', () => {
  for (const id of ['a', 'b', 'c']) handleWsPermissionRequest('s1', ask(id));
  handleWsPermissionResolved('s1', { id: 'b' });
  expect(waiting()).toEqual(['a', 'c']);
  handleWsPermissionResolved('s1', { id: 'a' });
  expect(shown()).toBe('c');
});

test('an answer that came too late drops that permission and says so', async () => {
  for (const id of ['a', 'b']) handleWsPermissionRequest('s1', ask(id));
  answer = () => new Response('no longer waiting', { status: 409 });
  await resolvePermission('s1', 'a', true);
  expect(shown()).toBe('b');
  await addPermissionRule('s1', 'b', 'Only reads');
  expect(shown()).toBe(null);
  expect(getToasts().map((t) => t.title)).toEqual(['Permission no longer waiting', 'Permission no longer waiting']);
});

test('an answer that failed keeps the permission', async () => {
  handleWsPermissionRequest('s1', ask('a'));
  answer = () => new Response('boom', { status: 500 });
  await expect(resolvePermission('s1', 'a', true)).rejects.toThrow('boom');
  expect(shown()).toBe('a');
});

test('a reconnect takes the whole line from the server, and the roster keeps it', async () => {
  handleWsPermissionRequest('s1', ask('gone'));
  handleWsInit('s1', { messages: [], state: 'permission', pending_permission: ask('a'), pending_permissions: [ask('a'), ask('b')] });
  expect(waiting()).toEqual(['a', 'b']);
  globalThis.fetch = async () => Response.json([{ id: 's1', title: 'S1', state: 'permission' }]);
  await loadSessions();
  expect(waiting()).toEqual(['a', 'b']);
  handleWsInit('s1', { messages: [], state: 'permission', pending_permission: ask('b') });
  expect(waiting()).toEqual(['b']);
  handleWsInit('s1', { messages: [], state: 'running' });
  expect(shown()).toBe(null);
});
