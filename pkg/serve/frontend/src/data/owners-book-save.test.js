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
