// cold-return.js — after the prompt cache expires, the next message the user
// sends clears old tool output unless this conversation was told to keep it.
//
// That choice (session.keepToolWork) is shared by every device: the roster
// carries it and a live event moves it. Each live change bumps a revision, so
// an answer requested before the change cannot put the old choice back.

import { api } from './api.js';
import { store, updateSession } from './store.js';

const path = (id) => `/api/sessions/${id}/cold-return`;
const revision = (id) => store.get().sessions[id]?.keepToolWorkRev || 0;

export function setKeepToolWork(id, keep) {
  if (!store.get().sessions[id]) return;
  updateSession(id, { keepToolWork: !!keep, keepToolWorkRev: revision(id) + 1 });
}

// Both calls resolve to whether there is anything worth clearing.
export async function loadColdReturn(id) {
  const rev = revision(id);
  const res = await api('GET', path(id));
  if (store.get().sessions[id] && rev === revision(id)) updateSession(id, { keepToolWork: !!res.keep });
  return !!res.can_drop;
}

export async function saveKeepToolWork(id, keep) {
  const rev = revision(id);
  const res = await api('POST', path(id), { keep });
  if (rev === revision(id)) setKeepToolWork(id, res.keep);
  return !!res.can_drop;
}

// placeColdMarker puts the marker above the message that caused the clearing.
// The sender has already drawn that message; it has no timestamp until its
// broadcast, which follows the marker. Other devices have not drawn it yet.
export function placeColdMarker(messages, marker) {
  if (!marker?._msg_id || messages.some(m => m?._msg_id === marker._msg_id)) return messages;
  const last = messages.at(-1);
  const at = last?.role === 'user' && !last.timestamp ? messages.length - 1 : messages.length;
  return [...messages.slice(0, at), marker, ...messages.slice(at)];
}
