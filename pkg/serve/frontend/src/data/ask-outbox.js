// ask-outbox.js — what the user asked about a question, from the tap until the
// question's own thread shows it. The thread arrives with For you, whose reads
// can be late, fail or be dropped by a newer change, so a message is drawn from
// here until the thread has the very same one (client_id), never until a
// request resolves. It outlives the view that sent it: closing the question and
// opening it again finds the message where it was, and one that was not sent is
// still there after a reload (question-words.js).

import { keepWords, unsentWords } from './question-words.js';
import { setState, store } from './store.js';

let loaded = null;
export const askOutbox = (state) => state?.askOutbox || (loaded ||= unsentWords());

const newMessageId = () => Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, '0')).join('');

// What the server does not have is kept by the device. A reload cuts a send
// short: it reads back as failed, and trying it again is the same message.
function keep(askId) {
  const unsent = askOutbox(store.get()).filter((e) => e.askId === askId && e.state !== 'sent');
  keepWords(askId, { unsent: unsent.map((e) => ({ ...e, state: 'failed' })), ...(unsent[0] && { session: unsent[0].session }) });
}

function put(entry) {
  setState((s) => {
    const all = askOutbox(s);
    const at = all.findIndex((e) => e.id === entry.id);
    return { askOutbox: at < 0 ? [...all, entry] : all.map((e, i) => (i === at ? entry : e)) };
  });
  keep(entry.askId);
}

// sendAsk shows the message at once and posts it: post(text, id). `state` goes
// from "sending" to "sent" or "failed". A send that failed may have arrived:
// trying it again with its id is the same message.
export function sendAsk({ askId, session }, text, post, id = newMessageId()) {
  const entry = { id, askId, session, text };
  put({ ...entry, state: 'sending' });
  const settle = (state) => {
    if (askOutbox(store.get()).some((e) => e.id === id)) put({ ...entry, state });
  };
  return post(text, id).then(() => settle('sent'), () => settle('failed'));
}

// forgetAsks drops messages: the ones the thread has, or one taken back to be
// rewritten.
export function forgetAsks(ids) {
  const gone = askOutbox(store.get()).filter((e) => ids.includes(e.id));
  if (!gone.length) return;
  setState((s) => ({ askOutbox: askOutbox(s).filter((e) => !ids.includes(e.id)) }));
  for (const askId of new Set(gone.map((e) => e.askId))) keep(askId);
}

// unseenAsks — the messages about a question (its id and the versions it
// replaced) that its thread does not have yet, in the order they were sent.
export function unseenAsks(outbox, askIds, thread) {
  return outbox.filter((e) => askIds.includes(e.askId) && !thread.some((m) => m.client_id === e.id));
}

export function __resetAskOutboxForTests() { loaded = null; }
