// unsent.js — messages the server never confirmed. Each one stays at the end of
// its conversation, with what it takes to try it again or edit it, until the
// server is known to have it. The same shape as what the user asks about a
// question (ask-outbox.js); it is kept in IndexedDB because a photo does not
// fit where drafts live.
//
// Nothing is sent by itself when the connection comes back: the user decides.
// A send that got no answer may still have arrived, so trying again sends the
// same ids (`once`: the server takes a message once) and a message the
// conversation already shows drops its copy here.

import { newSteerId, sendMessage } from './session-actions.js';
import { addToast } from './notifications.js';
import { failureReason } from './request-error.js';
import { setState, store } from './store.js';

const MAX_AGE_MS = 30 * 24 * 60 * 60 * 1000;

let opening = null;
function database() {
  opening ||= new Promise((resolve, reject) => {
    const req = indexedDB.open('moa-unsent', 1);
    req.onupgradeneeded = () => req.result.createObjectStore('messages', { keyPath: 'id' });
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  }).catch((e) => { opening = null; throw e; });
  return opening;
}
// Settles with the transaction: a full device fails it after its requests
// have succeeded.
async function records(mode, run) {
  const db = await database();
  return new Promise((resolve, reject) => {
    const tx = db.transaction('messages', mode);
    const req = run(tx.objectStore('messages'));
    tx.oncomplete = () => resolve(req.result);
    tx.onabort = () => reject(tx.error || req.error);
  });
}

// Every tab shows the same list: one sends or edits a message, and the others
// must not offer it again.
let tabs = null;
const tell = () => { try { tabs?.postMessage('changed'); } catch { /* only this tab */ } };
const erase = (id) => records('readwrite', (s) => s.delete(id)).then(tell, () => {});

const list = () => store.get().unsent;

function put(entry) {
  setState((s) => ({
    unsent: s.unsent.some((e) => e.id === entry.id)
      ? s.unsent.map((e) => (e.id === entry.id ? entry : e)) : [...s.unsent, entry],
  }));
}

// A record this version cannot draw is left alone: one bad entry must not take
// the conversation down.
const readable = (e) => ['id', 'steerId', 'sessionId', 'text'].every((k) => typeof e?.[k] === 'string')
  && typeof e.at === 'number' && typeof e.draft?.text === 'string'
  && Array.isArray(e.attachments) && e.attachments.every((a) => typeof a?.data === 'string' && typeof a.name === 'string' && typeof a.mime === 'string');

// sync takes what the device has: other tabs write there too. What is only
// here (it could not be saved) or on its way stays as it is.
async function sync() {
  const kept = (await records('readonly', (s) => s.getAll())).filter(readable);
  setState((s) => ({
    unsent: [
      ...kept.map((e) => s.unsent.find((x) => x.id === e.id) || { ...e, state: 'failed', saved: true }),
      ...s.unsent.filter((e) => (!e.saved || e.state === 'sending') && !kept.some((x) => x.id === e.id)),
    ].sort((a, b) => a.at - b.at),
  }));
}

export async function loadUnsent() {
  if (!tabs && globalThis.BroadcastChannel) {
    tabs = new BroadcastChannel('moa-unsent');
    tabs.onmessage = () => { sync().catch(() => {}); };
  }
  await sync().catch(() => {});
  // One whose conversation is gone from another device goes this way too: only
  // delivering it, editing it or deleting the conversation here is sure.
  forgetUnsent(list().filter((e) => Date.now() - e.at > MAX_AGE_MS).map((e) => e.id));
}

// keepUnsent takes over a message whose send got no answer. `message` is what
// sendMessage was given; `draft` is what the composer held, for Edit. One the
// device has no room for says so (`saved: false`).
export async function keepUnsent(sessionId, ids, message, draft) {
  const entry = { id: ids.msgId, steerId: ids.steerId, sessionId, ...message, draft, at: Date.now() };
  put({ ...entry, state: 'failed' });
  const saved = await records('readwrite', (s) => s.put(entry)).then(() => true, () => false);
  const now = list().find((e) => e.id === entry.id);
  // Gone meanwhile: it was sent or taken back while it was being written.
  if (!now) erase(entry.id);
  else put({ ...now, saved });
  if (saved) tell();
}

export function forgetUnsent(ids) {
  if (!list().some((e) => ids.includes(e.id))) return;
  setState((s) => ({ unsent: s.unsent.filter((e) => !ids.includes(e.id)) }));
  ids.forEach(erase);
}

export const forgetUnsentOf = (sessionId) => forgetUnsent(list().filter((e) => e.sessionId === sessionId).map((e) => e.id));

// arrivedUnsent — the ones the conversation turns out to have: as a message,
// or waiting in its queue.
export function arrivedUnsent(unsent, session) {
  const ids = new Set((session?.messages || []).flatMap((m) => [m._msg_id, m._steer_id]).filter(Boolean));
  (session?.pendingSteers || []).forEach((s) => { if (s?.id) ids.add(s.id); });
  return unsent.filter((e) => e.sessionId === session?.id && (ids.has(e.id) || ids.has(e.steerId)));
}

export async function retryUnsent(id) {
  const entry = list().find((e) => e.id === id);
  if (!entry || entry.state === 'sending') return;
  put({ ...entry, state: 'sending', noRoom: false });
  // A tab that slept through the news may offer what another one already took
  // back to edit: the device is what says it is still unsent.
  if (entry.saved && await records('readonly', (s) => s.get(id)).then((kept) => !kept, () => false)) {
    forgetUnsent([id]);
    return;
  }
  try {
    await sendMessage(entry.sessionId, entry.text, entry.attachments, { ...entry.options, retry: { msgId: entry.id, steerId: entry.steerId } });
    forgetUnsent([id]);
  } catch (e) {
    if (list().some((x) => x.id === id)) put({ ...entry, state: 'failed' });
    // It was answered, and refused: say why. Without an answer the row does.
    if (!e?.unanswered) addToast({ sessionId: entry.sessionId, title: 'Message not sent', detail: failureReason(e), type: 'error' });
  }
}

// editUnsent offers the message to its composer, which takes it whole and
// forgets it here, or has no room for it and moves nothing.
export function editUnsent(id) {
  const entry = list().find((e) => e.id === id);
  if (!entry || entry.state === 'sending') return;
  const { text, mentions, quotes, previewRef } = entry.draft;
  setState((s) => ({
    composerDrops: {
      ...s.composerDrops,
      [entry.sessionId]: { id: `unsent-${newSteerId()}`, unsentId: id, text, mentions, quotes, previewRef, attachments: entry.attachments, focus: true },
    },
  }));
}

export function noRoomForUnsent(id) {
  const entry = list().find((e) => e.id === id);
  if (entry) put({ ...entry, noRoom: true });
}
