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

const { store } = await import('./store.js');
const { ownersSlice } = await import('./owners.js');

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

// ── The draft of the project summary ───────────────────────────────────────

// A server holding one page, as the real one answers it: a save that names a
// revision the page no longer has is refused.
function pageServer(text) {
  const srv = { text, puts: [] };
  const rev = () => `rev:${srv.text}`;
  globalThis.fetch = (url, init = {}) => {
    if (init.method === 'PUT') {
      const body = JSON.parse(init.body);
      srv.puts.push(body);
      if (srv.fail) return Promise.resolve(new Response('boom', { status: 500 }));
      if (body.revision && body.revision !== rev()) return Promise.resolve(new Response('changed', { status: 409 }));
      srv.text = body.content;
      return Promise.resolve(new Response(JSON.stringify({ revision: rev() })));
    }
    if (url.endsWith('/book')) return Promise.resolve(new Response('{"files":[]}'));
    return Promise.resolve(new Response(JSON.stringify({ content: srv.text, editable: true, revision: rev() })));
  };
  return srv;
}
const { draftBehind, draftDirty, dropBookDraft, openBookFile, saveBookDraft, startBookDraft, typeBookDraft } = await import('./owners.js');
const slice = () => ownersSlice(store.get());
const draft = () => slice().bookDrafts.own_a;

test('what is typed survives leaving the page, and saving it clears the draft', async () => {
  const srv = pageServer('one');
  await openBookFile('own_a', 'PROJECT.md');
  startBookDraft('own_a');
  expect(draftDirty(draft())).toBe(false);
  typeBookDraft('own_a', 'two');
  await openBookFile('own_a', 'decisions/x.md');
  await openBookFile('own_a', 'PROJECT.md');
  expect(draft().text).toBe('two');
  expect(await saveBookDraft('own_a', 'PROJECT.md')).toBe('saved');
  expect(srv.text).toBe('two');
  expect(draft()).toBeUndefined();
  expect(slice().openBody).toBe('two');
});

test('a page the owner wrote meanwhile is not replaced, and neither text is lost', async () => {
  const srv = pageServer('one');
  await openBookFile('own_a', 'PROJECT.md');
  startBookDraft('own_a');
  typeBookDraft('own_a', 'mine');
  srv.text = 'the owner\'s';
  expect(await saveBookDraft('own_a', 'PROJECT.md')).toBe('changed');
  expect(srv.text).toBe('the owner\'s');
  expect(draft().text).toBe('mine');
  expect(slice().openBody).toBe('the owner\'s');
  expect(draftBehind(draft(), slice().openRevision)).toBe(true);
  // Replacing it is the user's own decision, over the text they were shown.
  expect(await saveBookDraft('own_a', 'PROJECT.md', { over: true })).toBe('saved');
  expect(srv.text).toBe('mine');
});

test('replacing is refused again when the owner wrote once more', async () => {
  const srv = pageServer('one');
  await openBookFile('own_a', 'PROJECT.md');
  startBookDraft('own_a');
  typeBookDraft('own_a', 'mine');
  srv.text = 'second';
  await saveBookDraft('own_a', 'PROJECT.md');
  srv.text = 'third';
  expect(await saveBookDraft('own_a', 'PROJECT.md', { over: true })).toBe('changed');
  expect([srv.text, draft().text, slice().openBody]).toEqual(['third', 'mine', 'third']);
  dropBookDraft('own_a');
});

test('a save that fails keeps the text', async () => {
  const srv = pageServer('one');
  await openBookFile('own_a', 'PROJECT.md');
  startBookDraft('own_a');
  typeBookDraft('own_a', 'two');
  srv.fail = true;
  await expect(saveBookDraft('own_a', 'PROJECT.md')).rejects.toThrow();
  expect(draft().text).toBe('two');
  dropBookDraft('own_a');
});
