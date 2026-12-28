// case-actions.js — what the user does with a question, always about the
// version of the question on screen. A 409 means it is no longer that one:
// For you is read again, and the case shows what became of it.

import { api } from './api.js';
import { reloadAfterChange } from './for-you.js';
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

// readOutcome says how a question that left For you ended. One that is still
// open was replaced by a version this client has not read yet.
export function readOutcome(sessionId, id) {
  return api('GET', questionPath(sessionId, id)).then((outcome) => {
    if (outcome?.state === 'open') reloadAfterChange();
    return outcome;
  });
}
