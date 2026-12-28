// voice-send.test.js — dictation's "send now" (sendVoiceMessage): one request
// with the recording, retried with the same identity when no answer came back.
import { test, expect, beforeEach } from 'bun:test';

const { store, setState } = await import('./store.js');
const { sendVoiceMessage, joinVoiceText, VOICE_SEND_RETRY_DELAYS_MS } = await import('./session-actions.js');

beforeEach(() => {
  setState({ sessions: {
    s1: { id: 's1', state: 'idle', messages: [], pendingSteers: null },
  } });
});

function fieldsOf(body) {
  const out = {};
  for (const [k, v] of body.entries()) out[k] = typeof v === 'string' ? v : `<${v.size}>`;
  return out;
}

const audio = new Blob([new Uint8Array(900)], { type: 'audio/mp4' });
const noWait = { wait: async () => {}, awake: async () => {} };

test('the recording and the composer around it go in one multipart request', async () => {
  const calls = [];
  const fetch = async (url, init) => {
    calls.push({ url, init, fields: fieldsOf(init.body) });
    return new Response(JSON.stringify({ action: 'send', msg_id: calls[0].fields.msg_id, text: 'hola', attachments: [] }), { status: 202 });
  };
  const res = await sendVoiceMessage('s1', {
    audio, filename: 'recording.mp4', before: 'Contexto:', after: '', coldReturnVisible: true,
    attachments: [{ name: 'a.png', mime: 'image/png', data: 'AAAA', isImage: true }],
    sessionMentions: ['20261214-aaaaaa'],
  }, { fetch, ...noWait });
  expect(res).toEqual({ action: 'send', text: 'hola' });
  expect(calls).toHaveLength(1);
  expect(calls[0].url).toBe('/api/sessions/s1/voice-send');
  expect(calls[0].init.headers['X-Moa-Request']).toBe('1');
  const f = calls[0].fields;
  expect(f.audio).toBe('<900>');
  expect(f.cold_return_visible).toBe('true');
  expect(f.before).toBe('Contexto:');
  expect(f.after).toBeUndefined();
  expect(f.msg_id).toBeTruthy();
  expect(f.steer_id).toBeTruthy();
  expect(JSON.parse(f.session_mentions)).toEqual(['20261214-aaaaaa']);
  expect(JSON.parse(f.attachments)).toEqual([{ name: 'a.png', mime: 'image/png', data: 'AAAA' }]);
  // The message shows up even if this response beats the socket's broadcast.
  const msgs = store.get().sessions.s1.messages;
  expect(msgs).toHaveLength(1);
  expect(msgs[0]._msg_id).toBe(f.msg_id);
  expect(msgs[0].content.at(-1)).toEqual({ type: 'text', text: 'Contexto: hola' });
});

test('a queued voice message becomes a confirmed chip', async () => {
  setState({ sessions: { s1: { id: 's1', state: 'running', messages: [], pendingSteers: null } } });
  const fetch = async (_, init) => new Response(JSON.stringify({ action: 'steer', steer_id: init.body.get('steer_id'), text: 'y un test' }), { status: 202 });
  const res = await sendVoiceMessage('s1', { audio, filename: 'r.webm' }, { fetch, ...noWait });
  expect(res.action).toBe('steer');
  expect(store.get().sessions.s1.pendingSteers).toMatchObject([{ text: 'y un test', confirmed: true }]);
});

test('no answer at all is retried with the same identity once the page is awake', async () => {
  const ids = [];
  let awakened = 0;
  const waits = [];
  const fetch = async (_, init) => {
    ids.push([init.body.get('msg_id'), init.body.get('steer_id')]);
    if (ids.length < 3) throw new TypeError('Load failed');
    return new Response(JSON.stringify({ action: 'send', msg_id: ids[0][0], text: 'en el bolsillo' }), { status: 202 });
  };
  const res = await sendVoiceMessage('s1', { audio, filename: 'r.mp4' }, {
    fetch, wait: async (ms) => { waits.push(ms); }, awake: async () => { awakened++; },
  });
  expect(res.text).toBe('en el bolsillo');
  expect(ids).toHaveLength(3);
  expect(new Set(ids.map(String)).size).toBe(1);
  expect(awakened).toBe(2);
  expect(waits).toEqual(VOICE_SEND_RETRY_DELAYS_MS.slice(0, 2));
});

test('a refusal is not retried, and an endless outage gives up with a clear error', async () => {
  let calls = 0;
  const refused = async () => { calls++; return new Response('No speech detected. Try again a bit closer to the mic.', { status: 422 }); };
  const err = await sendVoiceMessage('s1', { audio, filename: 'r.mp4' }, { fetch: refused, ...noWait }).catch((e) => e);
  expect(calls).toBe(1);
  expect(err.status).toBe(422);
  expect(err.message).toBe('No speech detected. Try again a bit closer to the mic.');
  expect(store.get().sessions.s1.messages).toEqual([]);

  calls = 0;
  const down = async () => { calls++; throw new TypeError('Load failed'); };
  const lost = await sendVoiceMessage('s1', { audio, filename: 'r.mp4' }, { fetch: down, ...noWait }).catch((e) => e);
  expect(calls).toBe(VOICE_SEND_RETRY_DELAYS_MS.length + 1);
  expect(lost.status).toBeNull();
  expect(lost.message).toBe('Couldn’t reach moa. Try again.');
});

test('joinVoiceText matches the server join', () => {
  expect(joinVoiceText('', 'hola', '')).toBe('hola');
  expect(joinVoiceText('Contexto:', 'hola', '')).toBe('Contexto: hola');
  expect(joinVoiceText('<q>\n\n', 'hola', '\n\nref')).toBe('<q>\n\nhola\n\nref');
  expect(joinVoiceText('a', 'b', 'c')).toBe('a b c');
});
