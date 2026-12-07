// owners-book-save.test.js — run with `bun test`
//
// A Save with no content must never reach the server: it would be written as
// an empty PROJECT.md.
import { test, expect } from 'bun:test';

const { saveBookFile } = await import('./owners.js');

test('saveBookFile refuses a missing content without calling the server', async () => {
  let calls = 0;
  globalThis.fetch = () => { calls++; return Promise.resolve(new Response('{}')); };
  await expect(saveBookFile('own_a', 'PROJECT.md')).rejects.toThrow(/content/);
  expect(calls).toBe(0);
});

test('saveBookFile sends the content, including an empty string', async () => {
  const bodies = [];
  globalThis.fetch = (url, init = {}) => {
    if (init.method === 'PUT') bodies.push(JSON.parse(init.body));
    return Promise.resolve(new Response('{"files":[],"content":"","editable":true}'));
  };
  await saveBookFile('own_a', 'PROJECT.md', '');
  expect(bodies).toEqual([{ path: 'PROJECT.md', content: '' }]);
});

const { backFromFile } = await import('./owners-model.js');
const { store } = await import('./store.js');
const { ownersSlice } = await import('./owners.js');

test('leaving an edited file asks first, a clean one just leaves', () => {
  expect(backFromFile(true, false)).toBe('ask');
  expect(backFromFile(true, true)).toBe('leave');
  expect(backFromFile(false, false)).toBe('leave');
});

test('a save that finishes after the user left the file does not reopen it', async () => {
  const { openBookFile } = await import('./owners.js');
  globalThis.fetch = (url, init = {}) => Promise.resolve(new Response(
    init.method === 'PUT' ? '{}' : '{"files":[{"path":"PROJECT.md","bytes":3}],"content":"x","editable":true}'));
  await openBookFile('own_a', 'PROJECT.md');
  const saving = saveBookFile('own_a', 'PROJECT.md', 'abc');
  await openBookFile('own_a', null);
  await saving;
  expect(ownersSlice(store.get()).openPath).toBe(null);
});
