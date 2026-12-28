// Messages the server never confirmed (unsent.js) over a small IndexedDB: it
// settles with the transaction, and fails it when the device is full.
import { afterEach, beforeEach, expect, test } from 'bun:test';

let disk = new Map();
let full = false;
globalThis.indexedDB = {
  open() {
    const req = {};
    setTimeout(() => { req.result = { transaction: () => transaction() }; req.onsuccess(); });
    return req;
  },
};
function transaction() {
  const tx = { error: null };
  const op = (run, writes) => {
    const req = { result: run() };
    setTimeout(() => {
      if (writes && full) { tx.error = new DOMException('full', 'QuotaExceededError'); tx.onabort?.(); return; }
      writes?.();
      tx.oncomplete?.();
    });
    return req;
  };
  tx.objectStore = () => ({
    put: (e) => op(() => e.id, () => disk.set(e.id, structuredClone(e))),
    delete: (id) => op(() => undefined, () => disk.delete(id)),
    get: (id) => op(() => structuredClone(disk.get(id))),
    getAll: () => op(() => structuredClone([...disk.values()])),
  });
  return tx;
}

let answer; // (path, body) => Response | throws
const sent = [];
globalThis.fetch = async (path, init) => {
  const body = init?.body && JSON.parse(init.body);
  if (init?.method === 'POST' && path.endsWith('/send')) sent.push(body);
  return answer(path, body);
};
const offline = () => { throw new TypeError('Failed to fetch'); };

const { setState, store } = await import('./store.js');
const { deleteSession, sendMessage } = await import('./session-actions.js');
const { getToasts } = await import('./notifications.js');
const { arrivedUnsent, editUnsent, forgetUnsent, keepUnsent, loadUnsent, noRoomForUnsent, retryUnsent } = await import('./unsent.js');

const PHOTO = { name: 'terrace.png', mime: 'image/png', data: 'AAAA', size: 3, isImage: true };
const unsent = (id = 's1') => store.get().unsent.filter((e) => e.sessionId === id).map((e) => e.text);
const settle = () => new Promise((r) => setTimeout(r, 25));
const session = (id, extra) => ({ id, state: 'idle', messages: [], ...extra });

// What the composer does with a send that got no answer.
async function say(id, text, attachments = []) {
  const error = await sendMessage(id, text, attachments).then(() => null, (e) => e);
  if (!error) return null;
  await keepUnsent(id, error.ids, { text, attachments, options: {} }, { text, mentions: [], quotes: [], previewRef: null });
  return error.ids.msgId;
}
// A reload: only the device remembers.
async function reload() { setState({ unsent: [] }); await loadUnsent(); await settle(); }

beforeEach(() => {
  disk = new Map(); full = false; sent.length = 0; answer = offline;
  setState({ unsent: [], link: null, composerDrops: {}, sessions: { s1: session('s1'), s2: session('s2') } });
});
afterEach(settle);

test('it survives a reload with its photo, in its own conversation, and is not sent by itself', async () => {
  await say('s1', 'for one', [PHOTO]);
  await say('s2', 'for two');
  answer = () => Response.json({}); // the network is back
  await reload();
  expect([unsent('s1'), unsent('s2')]).toEqual([['for one'], ['for two']]);
  expect(store.get().unsent[0]).toMatchObject({ state: 'failed', attachments: [PHOTO] });
  expect(sent).toHaveLength(2);
});

test('trying again is the same message, and once sent the device forgets it', async () => {
  const id = await say('s1', 'hello');
  await retryUnsent(id); // still offline
  expect(store.get().unsent[0].state).toBe('failed');
  answer = (path, body) => Response.json({ action: 'send', msg_id: body?.msg_id }, { status: 202 });
  await Promise.all([retryUnsent(id), retryUnsent(id)]); // a double tap
  await settle();
  expect(sent).toHaveLength(3);
  expect(new Set(sent.map((b) => `${b.msg_id}/${b.steer_id}/${b.once}`)).size).toBe(1);
  expect(store.get().sessions.s1.messages.map((m) => m._msg_id)).toEqual([id]);
  await reload();
  expect(unsent()).toEqual([]);
});

test('one the server turns out to have is not drawn at the end nor offered again', async () => {
  const id = await say('s1', 'hello');
  const [entry] = store.get().unsent;
  const has = (extra) => arrivedUnsent([entry], session('s1', extra)).length;
  expect(has({})).toBe(0);
  expect(has({ messages: [{ role: 'user', _msg_id: id }] })).toBe(1);
  expect(has({ pendingSteers: [{ id: entry.steerId }] })).toBe(1);
  answer = () => Response.json({ action: 'send', msg_id: id, duplicate: true }, { status: 202 });
  await retryUnsent(id);
  expect(unsent()).toEqual([]);
  expect(store.get().sessions.s1.messages).toEqual([]); // its place comes with the history
});

test('Edit offers it whole to the composer, and it stays until the composer has taken it', async () => {
  const id = await say('s1', 'hello', [PHOTO]);
  editUnsent(id);
  await settle();
  expect(store.get().composerDrops.s1).toMatchObject({ unsentId: id, text: 'hello', attachments: [PHOTO], focus: true });
  expect([unsent(), disk.size]).toEqual([['hello'], 1]);
  noRoomForUnsent(id);
  await reload();
  expect(unsent()).toEqual(['hello']);
  forgetUnsent([id]); // taken
  await settle();
  expect(disk.size).toBe(0);
  await say('s1', 'hello again');
  expect(sent[1].msg_id).not.toBe(id);
});

test('a damaged record is left alone and the others are shown', async () => {
  await say('s1', 'good');
  const good = [...disk.values()][0];
  const damaged = [{ attachments: null }, { attachments: [null] }, { draft: undefined }, { text: 7 }, { at: 'x' }, { sessionId: undefined }];
  damaged.forEach((bad, i) => disk.set(`bad${i}`, { ...good, id: `bad${i}`, ...bad }));
  await reload();
  expect(unsent()).toEqual(['good']);
  expect(disk.size).toBe(1 + damaged.length);
});

test('it expires after a month, and asks the server nothing on the way in', async () => {
  await say('s1', 'old'); await say('s2', 'recent');
  for (const e of disk.values()) if (e.text === 'old') e.at = Date.now() - 31 * 24 * 3600e3;
  let asked = 0;
  answer = () => { asked++; return new Response('not found', { status: 404 }); };
  await reload();
  expect([unsent('s1'), unsent('s2'), disk.size, asked]).toEqual([[], ['recent'], 1, 0]);
});

test('another tab sees the same list, and cannot send what this one took back', async () => {
  await loadUnsent();
  const id = await say('s1', 'hello');
  const [entry] = store.get().unsent;
  // The other tab adds one and says so.
  disk.set('other', { ...structuredClone(entry), id: 'other', text: 'from the other tab', at: entry.at + 1 });
  const other = new BroadcastChannel('moa-unsent');
  other.postMessage('changed');
  await settle();
  expect(unsent()).toEqual(['hello', 'from the other tab']);
  // It edits the first while this one sleeps: no news arrives, the tap does.
  disk.delete(id);
  answer = () => Response.json({ action: 'send' }, { status: 202 });
  await retryUnsent(id);
  expect(sent).toHaveLength(1);
  expect(unsent()).toEqual(['from the other tab']);
  other.close();
});

test('a device with no room says so and keeps it while moa is open', async () => {
  full = true;
  const id = await say('s1', 'hello', [PHOTO]);
  expect(store.get().unsent[0]).toMatchObject({ saved: false, state: 'failed', attachments: [PHOTO] });
  await loadUnsent(); // news from another tab must not take it away
  expect(unsent()).toEqual(['hello']);
  answer = (path, body) => Response.json({ action: 'send', msg_id: body?.msg_id }, { status: 202 });
  await retryUnsent(id);
  expect(unsent()).toEqual([]);
});

test('a refusal is said in words, and the message stays', async () => {
  const id = await say('s1', 'hello');
  answer = () => new Response('queue full', { status: 503 });
  await retryUnsent(id);
  expect(unsent()).toEqual(['hello']);
  expect(getToasts().at(-1)).toMatchObject({ title: 'Message not sent', detail: 'queue full' });
});

test('deleting the conversation here takes them along', async () => {
  await say('s1', 'one'); await say('s2', 'two');
  answer = () => new Response(null, { status: 204 });
  await deleteSession('s1');
  await settle();
  expect([...disk.values()].map((e) => e.text)).toEqual(['two']);
});
