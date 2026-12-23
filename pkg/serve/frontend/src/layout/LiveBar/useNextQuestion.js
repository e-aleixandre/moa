import { useEffect, useRef, useState } from "preact/hooks";
import { useStore } from "../../hooks/useStore.js";
import { dropNextQuestion, findOpenQuestion, forYouCount, nextQuestionOf } from "../../data/for-you.js";
import { AFTER_HOLD_MS, NOTICE_MS } from "./useQuestionNotice.js";

// useNextQuestion — what this conversation is offering after an answer. It
// goes by itself, stays while the pointer or the focus is on it, and does not
// outlive its question, or the conversation being on screen. `n` is For you's
// own number, now.
export function useNextQuestion(sessionId) {
  const offer = useStore((s) => nextQuestionOf(s, sessionId));
  const n = useStore(forYouCount);
  const open = useStore((s) => (offer?.key ? !!findOpenQuestion(s, offer.key) : forYouCount(s) > 0));
  const [held, hold] = useState(false);
  const wait = useRef(NOTICE_MS);
  useEffect(() => {
    if (!offer) return undefined;
    wait.current = NOTICE_MS;
    hold(false);
    return () => dropNextQuestion(offer);
  }, [offer]);
  useEffect(() => {
    if (!offer) return undefined;
    if (!open) { dropNextQuestion(offer); return undefined; }
    if (held) return undefined;
    const t = setTimeout(() => dropNextQuestion(offer), wait.current);
    return () => clearTimeout(t);
  }, [offer, held, open]);
  return { offer, n, end: () => dropNextQuestion(offer), hold: (on) => { if (on) wait.current = AFTER_HOLD_MS; hold(on); } };
}
