import { useEffect } from "preact/hooks";
import { useStore } from "../../hooks/useStore.js";
import { questionKey } from "../../data/decision-case.js";
import { findOpenQuestion, forYouCount } from "../../data/for-you.js";
import { dropNextQuestion, nextQuestionOf } from "../../data/next-question.js";

// useNextQuestion — the line this conversation says after an answer, or null
// with nothing waiting: { n, key, question, who }. `n` is For you's own number
// and the rest is the question `key` opens, both as they are now. The offer
// does not outlive the conversation being on screen.
export function useNextQuestion(sessionId) {
  const offer = useStore((s) => nextQuestionOf(s, sessionId));
  const n = useStore(forYouCount);
  const item = useStore((s) => (offer?.key ? findOpenQuestion(s, offer.key) : null));
  useEffect(() => (offer ? () => dropNextQuestion(offer) : undefined), [offer]);
  if (!offer || !(offer.key ? item : n)) return null;
  return { n, key: item && questionKey(item), question: item?.questions[0].question, who: offer.who };
}
