import { afterEach, beforeEach, describe, expect, test } from 'bun:test';

const { store, setState } = await import('./store.js');
const SA = await import('./session-actions.js');

const realFetch = globalThis.fetch;
const realConsoleError = console.error;

const row = (id, overrides = {}) => ({
  id,
  title: id,
  state: 'idle',
  cwd: '/p',
  model: 'm',
  updated: '2026-12-28T12:00:00Z',
  created: '2026-01-01T00:00:00Z',
  server_instance: 'i',
  ...overrides,
});
const revHeader = (n) => ({ headers: { 'X-Moa-Sessions-Rev': `i:owners:${n}` } });
const liteResponse = (n, ...sessions) => Response.json({
  sessions,
  revision: `i:owners:${n}`,
  saved_counts: { total: 0, all_ordinary: 0, by_project: {}, by_owner: {} },
}, revHeader(n));
const deltaResponse = (n, upserted = [], deleted = []) => Response.json({
  delta: true,
  revision: `i:owners:${n}`,
  upserted,
  deleted,
}, revHeader(n));
const sinceSeq = (opts) => +(opts?.headers?.['X-Moa-Sessions-Since'] || '').split(':').pop() || 0;
const settle = () => new Promise((r) => setTimeout(r, 2));

describe('session roster ordering and central revision rule', () => {
  let held;
  const reply = async (i, res) => {
    held[i].ok(res);
    await settle();
  };

  beforeEach(() => {
    held = [];
    globalThis.fetch = (url, opts) => new Promise((ok, ko) => held.push({ url: String(url), opts, ok, ko }));
    SA.__resetSessionsForTests();
    setState({ sessions: {}, activeSession: null, isMobile: true });
    console.error = () => {};
  });

  afterEach(() => {
    globalThis.fetch = realFetch;
    console.error = realConsoleError;
  });

  test('second short roster after an initial failure gap-fills without advancing revision past a deletion', async () => {
    SA.loadSessions({ lite: true });
    held[0].ko(new TypeError('lost'));
    await settle();

    SA.loadSessions({ lite: true, includeIds: ['a'] });
    SA.loadSessions({ lite: true, includeIds: ['b'] });
    await reply(1, liteResponse(1, row('gone'), row('a')));
    await reply(2, liteResponse(2, row('a'), row('b'))); // 'gone' deleted at rev 2

    SA.loadFullSessions();
    await reply(3, Response.json([row('a'), row('b')], revHeader(2)));

    SA.loadSessions();
    await reply(4, sinceSeq(held[4].opts) < 2 ? deltaResponse(2, [], ['gone']) : deltaResponse(2));
    expect(Object.keys(store.get().sessions).sort()).toEqual(['a', 'b']);
  });

  test('full roster requested before the short roster landed cannot resurrect a session deleted in between', async () => {
    SA.loadSessions({ lite: true });
    SA.loadSessions(); // concurrent poll or invalidation while the short roster is in flight
    await reply(0, liteResponse(2, row('a')));
    await reply(1, Response.json([row('a'), row('gone', { state: 'saved' })], revHeader(1)));

    for (let i = 2; i < 5; i++) {
      SA.loadSessions();
      await settle();
      for (const h of held) {
        h.ok(sinceSeq(h.opts) ? deltaResponse(2) : Response.json([row('a')], revHeader(2)));
      }
      await settle();
    }
    expect(store.get().sessionsIncomplete).toBe(false);
    expect(Object.keys(store.get().sessions)).toEqual(['a']);
  });

  test('late owner-detach response does not overwrite a newer delta state in lastInfos', async () => {
    SA.loadSessions();
    await reply(0, Response.json([row('a', { state: 'running', owner_id: 'o' })], revHeader(1)));

    SA.setOwnerDetached('a', true);
    SA.loadSessions();
    await reply(2, deltaResponse(2, [row('a', { state: 'idle' })])); // run ended first
    await reply(1, Response.json(row('a', { state: 'running' })));

    for (let i = 3; i < 5; i++) {
      SA.loadSessions();
      await reply(i, deltaResponse(2));
    }
    expect(store.get().sessions.a.state).toBe('idle');
  });

  test('pre-short full roster built on an older server instance before a restart cannot overwrite a post-restart short roster', async () => {
    SA.loadSessions({ lite: true });
    SA.loadSessions(); // starts loadFullSessions while short roster is in flight
    // Short roster hit i2 (after restart, session is saved) and landed first:
    await reply(0, Response.json({
      sessions: [row('a', { state: 'saved', server_instance: 'i2' })],
      revision: 'i2:owners:1',
      saved_counts: { total: 1, all_ordinary: 1, by_project: { '/p': 1 }, by_owner: {} },
    }, { headers: { 'X-Moa-Sessions-Rev': 'i2:owners:1' } }));
    // Pre-short full roster hit i1 (before restart, session was idle) and arrived late:
    await reply(1, Response.json([row('a', { state: 'idle', server_instance: 'i1' })], { headers: { 'X-Moa-Sessions-Rev': 'i1:owners:1' } }));

    SA.loadFullSessions();
    await reply(2, Response.json([row('a', { state: 'saved', server_instance: 'i2' })], { headers: { 'X-Moa-Sessions-Rev': 'i2:owners:1' } }));
    SA.loadSessions();
    await reply(3, Response.json({ delta: true, revision: 'i2:owners:1', upserted: [], deleted: [] }, { headers: { 'X-Moa-Sessions-Rev': 'i2:owners:1' } }));

    expect(store.get().sessionsIncomplete).toBe(false);
    expect(store.get().sessions.a.state).toBe('saved');
  });
});
