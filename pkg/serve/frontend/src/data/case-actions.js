// case-actions.js — what the user does with a question, always about the
// version of the question on screen. A 409 means it is no longer that one:
// For you is read again, and the case shows what became of it.

import { api } from './api.js';
import { findOpenQuestion, openQuestion, reloadAfterChange } from './for-you.js';
import { store } from './store.js';
import { dismissAskUser, resolveAskUser } from './session-actions.js';

const questionPath = (sessionId, id) => `/api/sessions/${sessionId}/questions/${encodeURIComponent(id)}`;

function refreshOnConflict(request) {
  return request.catch(async (error) => {
    if (error?.status === 409) await reloadAfterChange();
    throw error;
  });
}

export function answerCase(sessionId, id, answers) {
  return refreshOnConflict(resolveAskUser(sessionId, id, answers));
}

export function dismissCase(sessionId, id) {
  return refreshOnConflict(dismissAskUser(sessionId, id, { strict: true }));
}

// askAboutCase resolves once the server has the message; the thread shows it
// with the next For you that is kept, which may be a later one (ask-outbox.js
// holds it meanwhile). Repeating a send with the same clientId is the same
// message.
export function askAboutCase(sessionId, id, text, clientId) {
  return refreshOnConflict(api('POST', `${questionPath(sessionId, id)}/messages`, { text, client_id: clientId }))
    .then(() => { reloadAfterChange(); });
}

// openAskedQuestion opens the question a talk of a conversation was about: the
// one of For you, or as it ended when it is closed. Rejects when the server has
// it no more.
export async function openAskedQuestion(sessionId, id, { talk = false } = {}) {
  let item = null;
  if (!findOpenQuestion(store.get(), id)) {
    const outcome = await api('GET', questionPath(sessionId, id));
    if (!outcome?.item) throw new Error('no question');
    item = outcome.item;
    // Asked just now: For you is about to have it, and then it is that one.
    if (outcome.state === 'open') await reloadAfterChange();
  }
  openQuestion(id, sessionId, { talk, item });
}

// readOutcome says how a question that left For you ended. One that is still
// open was replaced by a version this client has not read yet.
export function readOutcome(sessionId, id) {
  return api('GET', questionPath(sessionId, id)).then((outcome) => {
    if (outcome?.state === 'open') reloadAfterChange();
    return outcome;
  });
}
