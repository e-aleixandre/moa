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
        const own = this.resume?.(id, init);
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

// Runs the waits of a load at once, and notes which were asked for.
const realSetTimeout = globalThis.setTimeout;
function hurry() {
  const waited = [];
  globalThis.setTimeout = (fn, ms, ...args) => {
    if (![500, 1000, 2000, 4000, 8000, 60000].includes(ms)) return realSetTimeout(fn, ms, ...args);
    waited.push(ms);
    return realSetTimeout(fn, 1, ...args);
  };
  return waited;
}

beforeEach(() => {
  globalThis.fetch = (url, init) => Promise.resolve(server.fetch(url, init));
  getToasts().forEach(({ id }) => removeToast(id));
});
afterEach(() => { stopPolling(); setState({ sessions: {} }); globalThis.setTimeout = realSetTimeout; });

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

test('one being loaded by someone else is waited for, not asked again', async () => {
  await show(['busy']);
  server.restart();
  server.resume = () => reply('session already active', 409);
  const waited = hurry();
  server.fetch = ((base) => (url, init) => {
    if (waited.length === 2) server.loaded.add('busy');
    return base(url, init);
  })(server.fetch.bind(server));
  await loadSessions();
  await settle();

  expect(store.get().sessions.busy.state).toBe('idle');
  expect(resumes()).toEqual(['resume busy']);
  expect(getToasts()).toHaveLength(0);
});

test('one still saved after the wait is left so, without a word', async () => {
  await show(['stuck']);
  server.restart();
  server.resume = () => reply('session already active', 409);
  const waited = hurry();
  await loadSessions();
  await settle();
  await loadSessions();
  await settle();

  expect(waited.filter((ms) => ms !== 60000)).toEqual([500, 1000, 2000, 4000, 8000]);
  expect(resumes()).toEqual(['resume stuck']);
  expect(getToasts()).toHaveLength(0);
});

test('a send that cannot wait it out stays as not sent', async () => {
  await show(['stuck-send']);
  server.loaded.delete('stuck-send');
  server.resume = () => reply('session already active', 409);
  hurry();

  await expect(sendMessage('stuck-send', 'hello')).rejects.toMatchObject({ unanswered: true, ids: expect.anything() });
});

test('a load that never answers ends the send as not sent', async () => {
  await show(['silent']);
  server.loaded.delete('silent');
  server.resume = (id, init) => new Promise((_, no) => init.signal?.addEventListener('abort', () => no(new DOMException('aborted', 'AbortError'))));
  const waited = hurry();

  const hung = new Promise((_, no) => realSetTimeout(() => no(new Error('still sending')), 500));
  await expect(Promise.race([sendMessage('silent', 'hello'), hung])).rejects.toMatchObject({ unanswered: true, ids: expect.anything() });
  expect(waited).toContain(60000);
});

test('a second restart while the first load is on its way loads it again', async () => {
  await show(['twice']);
  server.restart();
  let release;
  server.resume = () => new Promise((r) => { release = () => r(reply({ id: 'twice' })); });
  await loadSessions();
  server.restart();
  await loadSessions();
  server.resume = null;
  release();
  await settle();
  await loadSessions();
  await settle();

  expect(server.loaded.has('twice')).toBe(true);
  expect(resumes()).toHaveLength(2);
});

test('a recording that may have arrived is not sent again after a 404', async () => {
  await show(['unsure']);
  server.loaded.delete('unsure');
  let asked = 0;
  const doFetch = (url, init) => {
    if (++asked === 1) return Promise.reject(new TypeError('Failed to fetch'));
    return Promise.resolve(server.fetch(url, init));
  };

  await expect(sendVoiceMessage('unsure', { audio: new Blob(['x']), filename: 'a.webm' },
    { fetch: doFetch, wait: () => {}, awake: () => {} })).rejects.toThrow('not found');
  expect(asked).toBe(2);
  expect(resumes()).toEqual([]);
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

test('a close while it loads waits for it and closes once', async () => {
  await show(['closing']);
  server.restart();
  let release;
  server.resume = () => new Promise((r) => { release = () => { server.loaded.add('closing'); r(reply({ id: 'closing' })); }; });
  await loadSessions();
  const closing = closeSession('closing');
  await settle();
  expect(server.calls).not.toContain('close closing');
  release();
  await closing;
  await settle();

  expect(server.calls.filter((c) => c === 'close closing')).toHaveLength(1);
  expect(server.loaded.has('closing')).toBe(false);
  expect(store.get().activeSession).not.toBe('closing');
  expect(getToasts()).toHaveLength(0);
});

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
