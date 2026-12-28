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
import { setPreviewRef } from './preview-ref.js';
import { setState, store } from './store.js';

const MAX_AGE_MS = 30 * 24 * 60 * 60 * 1000;

let opening = null;
function records(mode, run) {
  opening ||= new Promise((resolve, reject) => {
    const req = indexedDB.open('moa-unsent', 1);
    req.onupgradeneeded = () => req.result.createObjectStore('messages', { keyPath: 'id' });
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
  return opening.then((db) => new Promise((resolve, reject) => {
    const req = run(db.transaction('messages', mode).objectStore('messages'));
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  }));
}
// Without storage a message lasts while the page is open.
const save = (entry) => records('readwrite', (s) => s.put({ ...entry, state: 'failed' })).catch(() => {});
const erase = (id) => records('readwrite', (s) => s.delete(id)).catch(() => {});

const list = () => store.get().unsent;

function put(entry) {
  setState((s) => ({
    unsent: s.unsent.some((e) => e.id === entry.id)
      ? s.unsent.map((e) => (e.id === entry.id ? entry : e)) : [...s.unsent, entry],
  }));
}

export async function loadUnsent() {
  const kept = await records('readonly', (s) => s.getAll()).catch(() => []);
  const [old, live] = [kept.filter((e) => Date.now() - e.at > MAX_AGE_MS), kept.filter((e) => Date.now() - e.at <= MAX_AGE_MS)];
  old.forEach((e) => erase(e.id));
  setState((s) => ({
    unsent: [...live.filter((e) => !s.unsent.some((x) => x.id === e.id)), ...s.unsent].sort((a, b) => a.at - b.at),
  }));
}

// keepUnsent takes over a message whose send got no answer. `message` is what
// sendMessage was given; `draft` is what the composer held, for Edit.
export function keepUnsent(sessionId, ids, message, draft) {
  const entry = { id: ids.msgId, steerId: ids.steerId, sessionId, ...message, draft, at: Date.now(), state: 'failed' };
  put(entry);
  return save(entry);
}

export function forgetUnsent(ids) {
  if (!list().some((e) => ids.includes(e.id))) return;
  setState((s) => ({ unsent: s.unsent.filter((e) => !ids.includes(e.id)) }));
  ids.forEach(erase);
}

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
  put({ ...entry, state: 'sending' });
  try {
    await sendMessage(entry.sessionId, entry.text, entry.attachments, { ...entry.options, retry: { msgId: entry.id, steerId: entry.steerId } });
    forgetUnsent([id]);
  } catch (e) {
    if (list().some((x) => x.id === id)) put({ ...entry, state: 'failed' });
    // It was answered, and refused: say why. Without an answer the row does.
    if (!e?.unanswered) addToast({ sessionId: entry.sessionId, title: 'Message not sent', detail: failureReason(e), type: 'error' });
  }
}

// editUnsent hands the message back to the composer. What is sent from there
// is another message.
export function editUnsent(id) {
  const entry = list().find((e) => e.id === id);
  if (!entry || entry.state === 'sending') return;
  const { text, mentions, quotes, previewRef } = entry.draft;
  setState((s) => ({
    composerDrops: {
      ...s.composerDrops,
      [entry.sessionId]: { id: `unsent-${newSteerId()}`, text, mentions, quotes, attachments: entry.attachments, focus: true },
    },
  }));
  if (previewRef) setPreviewRef(entry.sessionId, previewRef);
  forgetUnsent([id]);
}
