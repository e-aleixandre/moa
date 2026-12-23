import { useEffect, useState } from "preact/hooks";
import { store } from "../../data/store.js";
import { isPresent } from "../../data/presence.js";
import { isPlaceView } from "../../data/places.js";
import { markQuestionNoticed, questionNoticed } from "../../data/question-notice.js";

export const NOTICE_MS = 7000;
export const AFTER_HOLD_MS = 2500;

// On screen for real: the page is visible, this conversation is the one shown
// and no place or drawer covers it. Announcing to nobody would spend the one
// announcement a question has.
function beingRead(sessionId) {
  const s = store.get();
  return isPresent(s, sessionId) && !s.drawerOpen && !isPlaceView(s.view);
}

// useQuestionNotice — whether the live bar is saying this question's text now.
// It starts the first time the question is on screen and ends by itself, when
// the question closes, or when the panel opens (its row says it whole).
// `end()` is for when it is opened to be answered: it has been read.
// `said` is for the screen reader, which hears it with the panel open too.
// `busy` is the slot saying something else: the question waits its turn.
// `hold(true)` keeps it while the pointer or the focus is on it.
export function useQuestionNotice({ sessionId, askId, listed, busy = false }) {
  const [active, setActive] = useState(null);
  const [held, hold] = useState(false);
  const [wait, setWait] = useState(NOTICE_MS);
  const [said, setSaid] = useState(null);

  useEffect(() => {
    if (busy || !askId || questionNoticed(askId)) return undefined;
    let stop = () => {};
    const start = () => {
      if (!beingRead(sessionId)) return false;
      stop();
      markQuestionNoticed(askId);
      setSaid(askId);
      if (!listed) { setWait(NOTICE_MS); hold(false); setActive(askId); }
      return true;
    };
    if (start()) return undefined;
    const off = store.subscribe(start);
    document.addEventListener("visibilitychange", start);
    stop = () => { off(); document.removeEventListener("visibilitychange", start); };
    return () => stop();
  }, [sessionId, askId, listed, busy]);

  const on = !!askId && active === askId && !listed && !busy;
  useEffect(() => {
    if (!active) return undefined;
    // Only this one: the effect above may have just started the next question.
    const end = () => setActive((current) => (current === active ? null : current));
    if (!on) { end(); hold(false); return undefined; }
    if (held) return undefined;
    const t = setTimeout(end, wait);
    return () => clearTimeout(t);
  }, [active, on, held, wait]);

  useEffect(() => {
    if (!said) return undefined;
    const t = setTimeout(() => setSaid(null), NOTICE_MS);
    return () => clearTimeout(t);
  }, [said]);

  return { on, said: !!askId && said === askId, end: () => setActive(null), hold: (h) => { if (h) setWait(AFTER_HOLD_MS); hold(h); } };
}
