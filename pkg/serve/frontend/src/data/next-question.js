// next-question.js — the question to go on to after the one just answered,
// offered for a few seconds in that conversation's live bar.
//
// The offer is { from, key, who }: the conversation it was made in, the key of
// the question (none when what waits is not one) and who asks it. It is taken
// once: one that arrives meanwhile does not take its place under the finger.
// Its words are read from For you when it is drawn, so they are always those
// of the question it opens, also after the agent replaced it.
//
// Its time and its end are kept here and not in the bar: the conversation may
// be showing something else, or not be on screen at all, and an offer nobody
// ends would come back whenever the bar does.
import { questionKey } from './decision-case.js';
import { findOpenQuestion, forYouCount, isWaitingItem } from './for-you.js';
import { AFTER_HOLD_MS, NOTICE_MS } from './question-notice.js';
import { setState, store } from './store.js';

export const nextQuestionOf = (state, sessionId) => (state?.nextQuestion?.from === sessionId ? state.nextQuestion : null);

const waits = (state, offer) => (offer.key ? !!findOpenQuestion(state, offer.key) : forYouCount(state) > 0);

let timer = null;
let unwatch = () => {};
function endIn(ms) {
  clearTimeout(timer);
  timer = setTimeout(() => dropNextQuestion(), ms);
}

// `rows` are For you's, in its order.
export function offerNextQuestion(from, rows) {
  dropNextQuestion();
  if (!rows.some((r) => isWaitingItem(r.item))) return;
  const next = rows.find((r) => r.item.kind === 'question');
  setState({ nextQuestion: { from, key: next ? questionKey(next.item) : null, who: next?.owner?.name || next?.session } });
  unwatch = store.subscribe((s) => { if (s.nextQuestion && !waits(s, s.nextQuestion)) dropNextQuestion(); });
  endIn(NOTICE_MS);
}

// Only this one: a newer offer is not the old one's to take away.
export function dropNextQuestion(offer = store.get().nextQuestion) {
  if (!offer || store.get().nextQuestion !== offer) return;
  clearTimeout(timer);
  unwatch();
  setState({ nextQuestion: null });
}

// It stays while the pointer or the focus is on it.
export function holdNextQuestion(on) {
  if (!store.get().nextQuestion) return;
  if (on) clearTimeout(timer); else endIn(AFTER_HOLD_MS);
}
