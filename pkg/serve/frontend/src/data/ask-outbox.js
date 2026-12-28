// ask-outbox.js — what the user asked about a question, from the tap until the
// question's own thread shows it. The thread arrives with For you, whose reads
// can be late, fail or be dropped by a newer change, so a message is drawn from
// here until the thread has the very same one (client_id), never until a
// request resolves. It outlives the view that sent it: closing the question and
// opening it again finds the message where it was.

import { setState, store } from './store.js';

const EMPTY = [];
export const askOutbox = (state) => state?.askOutbox || EMPTY;

const newMessageId = () => Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, '0')).join('');

function put(entry) {
  setState((s) => {
    const all = askOutbox(s);
    const at = all.findIndex((e) => e.id === entry.id);
    return { askOutbox: at < 0 ? [...all, entry] : all.map((e, i) => (i === at ? entry : e)) };
  });
}

// sendAsk shows the message at once and posts it: post(text, id). `state` goes
// from "sending" to "sent" or "failed". A send that failed may have arrived:
// trying it again with its id is the same message.
export function sendAsk(askId, text, post, id = newMessageId()) {
  put({ id, askId, text, state: 'sending' });
  const settle = (state) => {
    if (askOutbox(store.get()).some((e) => e.id === id)) put({ id, askId, text, state });
  };
  return post(text, id).then(() => settle('sent'), () => settle('failed'));
}

// forgetAsks drops messages: the ones the thread has, or one taken back to be
// rewritten.
export function forgetAsks(ids) {
  setState((s) => {
    const all = askOutbox(s);
    const left = all.filter((e) => !ids.includes(e.id));
    return left.length === all.length ? null : { askOutbox: left };
  });
}

// unseenAsks — the messages about a question (its id and the versions it
// replaced) that its thread does not have yet, in the order they were sent.
export function unseenAsks(outbox, askIds, thread) {
  return outbox.filter((e) => askIds.includes(e.askId) && !thread.some((m) => m.client_id === e.id));
}
