// A restart leaves every conversation saved. The ones on screen come back on
// their own, and sending to a saved one loads it and delivers.
import { test, expect, beforeEach, afterEach } from 'bun:test';

const { store, setState } = await import('./store.js');
const { syncConnections } = await import('./api.js');
const { closeSession, loadSessions, sendMessage, sendVoiceMessage, startPolling, stopPolling } = await import('./session-actions.js');
const { getToasts, removeToast } = await import('./notifications.js');

// A server in memory: which conversations it has loaded, and what it was asked.
let server;
let next = 0;
const reply = (body, status = 200) => new Response(typeof body === 'string' ? body : JSON.stringify(body), { status });

function fakeServer(ids) {
  return {
    instance: 'boot-0',
    ids,
    loaded: new Set(ids),
    calls: [],
    bodies: [],
    resume: null, // override: (id) => Response | Promise<Response> | null
    restart() { this.instance = `boot-${++next}`; this.loaded.clear(); },
    fetch(url, init = {}) {
      const [, , , id, action] = String(url).split('?')[0].split('/');
      if (!id) {
        return reply(this.ids.map((sid) => ({
          id: sid, state: this.loaded.has(sid) ? 'idle' : 'saved', server_instance: this.instance, cwd: '/work',
        })));
      }
      this.calls.push(`${action} ${id}`);
      if (action === 'resume') {
        const own = this.resume?.(id);
        if (own) return own;
        if (this.loaded.has(id)) return reply('session already active', 409);
        this.loaded.add(id);
        return reply({ id, state: 'idle' });
      }
      if (action === 'close') { this.loaded.delete(id); return reply(''); }
      if (action === 'send' || action === 'voice-send') {
        this.bodies.push(init.body);
        if (!this.loaded.has(id)) return reply('not found', 404);
        return reply({ action: 'send', attachments: [], text: 'dictated' }, 202);
      }
      return reply('');
    },
  };
}

const settle = () => new Promise((r) => setTimeout(r, 30));
const resumes = () => server.calls.filter((c) => c.startsWith('resume'));

// show boots a client with `panes` on screen: one on a phone, several as tiles.
async function show(panes, { hidden = [], mobile = panes.length === 1 } = {}) {
  server = fakeServer([...panes, ...hidden]);
  setState({ sessions: {}, activeSession: null, isMobile: mobile, tileTree: { type: 'tile', id: 1, sessionId: null } });
  await loadSessions();
  if (mobile) setState({ activeSession: panes[0] });
  else {
    setState({
      tileTree: { type: 'split', direction: 'horizontal', ratio: 0.5, children: panes.map((sessionId, i) => ({ type: 'tile', id: i + 1, sessionId })) },
      focusedTile: 1,
    });
  }
  // What the socket's init would have left behind.
  setState((s) => ({
    sessions: Object.fromEntries(Object.entries(s.sessions).map(([id, sess]) => [id, { ...sess, messages: [] }])),
  }));
}

beforeEach(() => {
  globalThis.fetch = (url, init) => Promise.resolve(server.fetch(url, init));
  getToasts().forEach(({ id }) => removeToast(id));
});
afterEach(() => { stopPolling(); setState({ sessions: {} }); });

test('a restart reloads every conversation on screen, only those, and moves nothing', async () => {
  await show(['a', 'b'], { hidden: ['c'] });
  const before = store.get();
  server.restart();
  await loadSessions();
  await settle();

  expect(resumes().sort()).toEqual(['resume a', 'resume b']);
  expect(store.get().tileTree).toEqual(before.tileTree);
  expect(store.get().focusedTile).toBe(1);
  expect(store.get().sessions.a.state).toBe('idle');
  expect(store.get().sessions.c.state).toBe('saved');
  expect(getToasts()).toHaveLength(0);
});

test('one another device closed stays closed, also through a later restart', async () => {
  await show(['closed']);
  server.loaded.delete('closed');
  await loadSessions();
  server.restart();
  await loadSessions();
  await settle();

  expect(resumes()).toEqual([]);
  expect(store.get().activeSession).toBe('closed');
});

test('sending to one closed elsewhere loads it and delivers the same message once', async () => {
  await show(['send']);
  server.loaded.delete('send');
  const photo = { name: 'f.png', mime: 'image/png', data: 'AAAA', isImage: true };

  expect(await sendMessage('send', 'hello', [photo], { sessionMentions: ['other'] })).toBe('send');

  expect(server.calls.filter((c) => /^(send|resume)/.test(c))).toEqual(['send send', 'resume send', 'send send']);
  expect(server.bodies[1]).toBe(server.bodies[0]);
  expect(JSON.parse(server.bodies[1]).once).toBe(true);
  expect(store.get().sessions.send.messages).toHaveLength(1);
  expect(getToasts()).toHaveLength(0);
});

test('Try again on one not loaded sends it under its first ids', async () => {
  await show(['retry']);
  server.loaded.delete('retry');

  await sendMessage('retry', 'hello', [], { retry: { msgId: 'm-1', steerId: 's-1' } });

  expect(JSON.parse(server.bodies[1])).toMatchObject({ msg_id: 'm-1', steer_id: 's-1', once: true });
});

test('one already known as saved gets a message, not a queued chip', async () => {
  await show(['known']);
  server.loaded.delete('known');
  setState((s) => ({ sessions: { known: { ...s.sessions.known, state: 'saved' } } }));

  let release;
  server.resume = (id) => new Promise((r) => { release = () => { server.loaded.add(id); r(reply({ id })); }; });
  const sending = sendMessage('known', 'hello');
  await settle();
  expect(store.get().sessions.known.pendingSteers).toBeFalsy();
  release();
  await sending;

  expect(store.get().sessions.known.messages).toHaveLength(1);
  expect(store.get().sessions.known.pendingSteers).toBeFalsy();
});

test('a dictated message loads it too', async () => {
  await show(['voice']);
  server.loaded.delete('voice');

  const res = await sendVoiceMessage('voice', { audio: new Blob(['x']), filename: 'a.webm' });

  expect(res.action).toBe('send');
  expect(server.calls.filter((c) => /send|resume/.test(c))).toEqual(['voice-send voice', 'resume voice', 'voice-send voice']);
});

test('a conversation that cannot be loaded refuses the send and says why', async () => {
  await show(['nodir']);
  server.loaded.delete('nodir');
  server.resume = () => reply('invalid working directory', 400);

  await expect(sendMessage('nodir', 'hello')).rejects.toThrow('invalid working directory');
  expect(store.get().sessions.nodir.messages).toHaveLength(0);
});

test('after a restart, one that cannot be loaded is said once and not asked again', async () => {
  await show(['gone']);
  server.resume = () => reply('invalid working directory', 400);
  server.restart();
  await loadSessions();
  await settle();
  await loadSessions();
  await loadSessions();
  await settle();

  expect(resumes()).toEqual(['resume gone']);
  expect(getToasts().map((t) => t.title)).toEqual(['Could not reopen session']);
});

test('one being loaded by someone else is waited for, not reported', async () => {
  await show(['busy']);
  server.restart();
  let asked = 0;
  server.resume = (id) => {
    if (++asked === 2) server.loaded.add(id);
    return reply('session already active', 409);
  };
  await loadSessions();
  await new Promise((r) => setTimeout(r, 700));

  expect(store.get().sessions.busy.state).toBe('idle');
  expect(getToasts()).toHaveLength(0);
  expect(asked).toBe(2);
});

test('a load that got no answer is asked again with the next roster', async () => {
  await show(['flaky']);
  server.restart();
  server.resume = () => Promise.reject(new TypeError('Failed to fetch'));
  await loadSessions();
  await settle();
  server.resume = null;
  server.restart();
  await loadSessions();
  await settle();

  expect(server.loaded.has('flaky')).toBe(true);
  expect(getToasts()).toHaveLength(0);
});

// The close may reach the server before the load does, or find it loading.
for (const [name, busy] of [['before the load', false], ['while it loads', true]]) {
  test(`a close that lands ${name} wins`, async () => {
    const id = `close-${busy}`;
    await show([id]);
    server.restart();
    let release;
    server.resume = () => new Promise((r) => { release = () => { server.loaded.add(id); r(reply({ id })); }; });
    const base = server.fetch.bind(server);
    let refused = busy;
    server.fetch = (url, init) => {
      if (refused && String(url).endsWith('/close')) { refused = false; return reply('session is busy', 409); }
      return base(url, init);
    };
    await loadSessions();
    const closing = closeSession(id);
    await settle();
    release();
    await closing;
    await settle();

    expect(server.loaded.has(id)).toBe(false);
    expect(store.get().activeSession).not.toBe(id);
    expect(getToasts()).toHaveLength(0);
  });
}

test('a socket refused before its init reads the roster at once', async () => {
  await show(['sock']);
  const sockets = [];
  const real = { WebSocket: globalThis.WebSocket, location: globalThis.location };
  globalThis.location = { protocol: 'http:', host: 'x' };
  globalThis.WebSocket = class { constructor() { this.readyState = 0; sockets.push(this); } close() {} send() {} };
  try {
    startPolling();
    syncConnections(['sock']);
    server.restart();
    sockets.at(-1).onclose();
    await new Promise((r) => setTimeout(r, 450));
    expect(resumes()).toEqual(['resume sock']);
  } finally {
    syncConnections([]);
    Object.assign(globalThis, real);
  }
});
