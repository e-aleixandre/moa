// answer-notice.js — the notification that what the user asked about a question
// was answered (kind ask_reply): where its tap leads, and when it is retired.

import { askIdsOf, askRead, freshReply } from './ask-read.js';
import { openAskedQuestion } from './case-actions.js';
import { forYouSlice, reloadAfterChange } from './for-you.js';
import { SHELL_NATIVE, detectShell } from './shell.js';
import { store } from './store.js';

// openAnswer opens the question on what was said, over the conversation that
// is already on screen. One that is gone leaves the user in the conversation.
export async function openAnswer(sessionId, questionId) {
  await reloadAfterChange(); // the answer may be newer than what is shown
  return openAskedQuestion(sessionId, questionId, { talk: true }).then(() => true, () => false);
}

// latestAnswer — the question of a session whose unread answer is the last
// thing it has for the user, or null. The installed app only says which
// session a notification was of: anything that waits for the user, or came
// after, may be what it said.
export function latestAnswer(items, sessionId, read) {
  const own = items.filter((it) => it.session_id === sessionId && it.kind !== 'task_request');
  if (own.some((it) => it.blocking)) return null;
  const at = (iso) => Date.parse(iso || '') || 0;
  let best = null;
  for (const it of own) {
    const reply = it.kind === 'question' && !it.thread_waiting ? freshReply(it.thread, askIdsOf(it), read) : null;
    if (reply && (!best || reply.id > best.reply.id)) best = { item: it, reply };
  }
  return best && own.every((it) => it === best.item || at(it.since) < at(best.reply.at)) ? best.item : null;
}

export async function openLatestAnswer(sessionId) {
  await reloadAfterChange();
  const s = store.get();
  const item = latestAnswer(forYouSlice(s).items, sessionId, askRead(s));
  return item ? openAskedQuestion(sessionId, item.id, { talk: true }).then(() => true, () => false) : false;
}

// openLinkedAnswer opens what a notification's link says once its conversation
// is on screen. The installed app's links only name the conversation.
export function openLinkedAnswer(params, sessionId, shell = detectShell()) {
  const question = params.get('question');
  params.delete('question');
  if (question) return openAnswer(sessionId, question);
  return shell === SHELL_NATIVE ? openLatestAnswer(sessionId) : Promise.resolve(false);
}

// A push cannot take back a notification without showing another, so the page
// does it: once the answer was read here, or its question is no longer open.
export async function retireAnswerNotices(state, registration) {
  if (!forYouSlice(state).loaded || typeof registration?.getNotifications !== 'function') return;
  const unread = new Set(forYouSlice(state).items
    .filter((it) => it.kind === 'question' && freshReply(it.thread, askIdsOf(it), askRead(state)))
    .flatMap(askIdsOf));
  try {
    for (const n of await registration.getNotifications()) {
      if (n.data?.kind === 'ask_reply' && n.data.request_id && !unread.has(n.data.request_id)) n.close();
    }
  } catch { /* best effort: it expires on its own */ }
}

// watchAnswerNotices retires them as For you and what was read change. The list
// must be newer than the notification, which can be ahead of it.
export function watchAnswerNotices() {
  if (typeof navigator === 'undefined' || !navigator.serviceWorker?.getRegistration) return () => {};
  let last = null;
  const sync = () => {
    const s = store.get();
    if (document.visibilityState === 'hidden' || (last && last[0] === s.forYou && last[1] === s.askRead)) return;
    last = [s.forYou, s.askRead];
    navigator.serviceWorker.getRegistration('/').then((reg) => retireAnswerNotices(s, reg)).catch(() => {});
  };
  return store.subscribe(sync);
}
