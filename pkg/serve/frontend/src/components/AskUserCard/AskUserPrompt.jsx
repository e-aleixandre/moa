import { useState, useEffect, useLayoutEffect, useRef, useCallback } from "preact/hooks";
import { ChevronUp, ChevronDown, Check } from "lucide-preact";
import { AskUserCard } from "./AskUserCard.jsx";
import { resolveAskUser, dismissAskUser } from "../../data/session-actions.js";
import { addToast } from "../../data/notifications.js";
import { useVoiceGesture } from "../../hooks/useVoiceGesture.js";
import { useAnswerBox } from "../../hooks/useAnswerBox.js";
import { useCanTranscribe } from "../../hooks/useCanTranscribe.js";
import {
  initAnswers, setAnswer, firstUnanswered, allAnswered, skipAnswers, skipActivates, submitBlocked,
  appendDictation, initSelections, toggleSelection, finalAnswers,
} from "../../data/ask-user-machine.js";
import "./AskUserPrompt.css";

// AskUserPrompt — stateful container that drives the multi-question ask_user
// flow around the single-question AskUserCard mock. State transitions are the
// pure ask-user-machine.js (see src/data/ask-user-machine.js and its tests);
// this component only wires that machine to the visual card + resolveAskUser,
// porting the old SPA's AskUserCard.jsx (pkg/serve/frontend/src/components/
// AskUserCard.jsx) semantics: per-question answers that never bleed into each
// other, a counter with up/down steppers, Continue/Submit jumps to the first
// unanswered question, Skip fills the blanks with '(skipped)', and picking an
// option auto-advances to the next question.
// `ask` and `sessionId` let a view that is not the session's own (For you)
// drive the same card for a question it read elsewhere; `compact` drops the
// card's own frame and note when it sits inside a pinned bar; `onDone` hears
// the outcome ("answered" | "dismissed"); `onStep` that another question of
// the batch is on screen.
export function AskUserPrompt({ session, ask: askProp = null, sessionId = null, compact = false, onDone, onStep }) {
  const ask = askProp || session?.pendingAsk;
  const sid = sessionId || session?.id;
  const questions = ask?.questions || [];

  const [current, setCurrent] = useState(0);
  // For a `multiple` question answers[i] is only its free text; the ticked
  // options live in selections[i] and are composed on the way out.
  const [answers, setAnswers] = useState(() => initAnswers(questions));
  const [selections, setSelections] = useState(() => initSelections(questions));
  const [submitting, setSubmitting] = useState(false);
  const [dismissing, setDismissing] = useState(false);
  const [voiceError, setVoiceError] = useState(null);
  // Synchronous in-flight guard: `submitting` is reactive state, so two
  // activations before the next render could both fire resolveAskUser. This ref
  // latches the moment a resolve starts and is only released on error / on a
  // new ask batch, guaranteeing a single resolution.
  const resolvingRef = useRef(false);
  // A click only counts as a Skip when this button also received its
  // pointerdown. The card moves under the finger — the voice error box above the
  // actions row comes and goes with every recording attempt, and the card mounts
  // at the tail of a growing transcript — so a click completing a tap aimed
  // elsewhere can land on Skip and throw away a question the agent is blocked
  // on. See skipActivates for the rule and the precedent.
  const skipPointerDown = useRef(null);
  // Submit slides to where the field was when the phone's keyboard opens, so a
  // tap begun on the field must not end on it either.
  const submitPointerDown = useRef(false);

  // Reset whenever the ask batch changes (new ask.id) — mirrors the old
  // card's `useEffect(..., [ask.id])`.
  useEffect(() => {
    setCurrent(0);
    setAnswers(initAnswers(questions));
    setSelections(initSelections(questions));
    setSubmitting(false);
    setDismissing(false);
    setVoiceError(null);
    resolvingRef.current = false;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ask?.id]);

  // `current` and the submit action are read through refs by the voice hook:
  // a transcript (or a tap-to-send) resolves asynchronously, and the hook keeps
  // its first callback identity, so without these it would target whatever
  // question was on screen at mount.
  const currentRef = useRef(current);
  currentRef.current = current;
  const steppedFrom = useRef(current);
  useLayoutEffect(() => {
    if (steppedFrom.current === current) return;
    steppedFrom.current = current;
    onStep?.();
  }, [current]);
  const questionsRef = useRef(questions);
  questionsRef.current = questions;
  // Scopes the keyboard shortcut to this card (see the effect below).
  const rootRef = useRef(null);
  useAnswerBox(rootRef, !submitting && questions.length > 0 && ask.id);
  // The ask batch a recording belongs to. A transcription resolves
  // asynchronously, so one started under a previous batch (or after the answer
  // was submitted) must be dropped rather than typed into a different question.
  const askIdRef = useRef(ask?.id);
  askIdRef.current = ask?.id;
  const recordingAskRef = useRef(null);

  // Dictation appends to what is already there, so an answer can be spoken in
  // several passes; if the current answer is a picked option, speaking replaces
  // it (see appendDictation).
  const insertDictation = useCallback((text) => {
    if (recordingAskRef.current !== askIdRef.current) return;
    const idx = currentRef.current;
    // A multiple question's answer is free text only: dictation never has a
    // picked option to replace.
    const qd = questionsRef.current[idx];
    const opts = qd?.multiple ? [] : (qd?.options || []);
    setAnswers((prev) => appendDictation(prev, idx, text, opts));
    // A successful transcription clears a previous failure: leaving "No
    // microphone found" under a working answer is just confusing.
    setVoiceError(null);
  }, []);

  const canTranscribe = useCanTranscribe();
  const voice = useVoiceGesture({
    onTranscript: insertDictation,
    onError: setVoiceError,
  });

  // Stamp each recording with the batch that started it, and clear a stale
  // error the moment a new attempt begins.
  useEffect(() => {
    if (voice.recording) {
      recordingAskRef.current = askIdRef.current;
      setVoiceError(null);
    }
  }, [voice.recording]);

  // ⌘. / Alt+. mirrors the composer's shortcut. The event is claimed with
  // preventDefault + stopPropagation so no other listener on window (the
  // composer's, another pane's question) also starts recording. Ownership: if
  // focus sits inside some question card, only that card reacts — otherwise
  // every visible question in a grid would record at once. With focus nowhere
  // in particular (body, right after the prompt appeared) the shortcut must
  // still work, so a card with no competing focus takes it.
  const voiceUsable = canTranscribe && voice.supported;
  const toggleVoice = voice.toggleFromShortcut;
  useEffect(() => {
    if (!voiceUsable || !ask?.id || submitting) return undefined;
    const onKey = (e) => {
      if (!((e.metaKey || e.altKey) && !e.ctrlKey && e.key === ".")) return;
      if (e.defaultPrevented) return;
      const root = rootRef.current;
      if (!root) return;
      const active = document.activeElement;
      if (active && active !== document.body) {
        const focusedCard = active.closest?.(".ask-user-prompt");
        // Focus inside another question, or in the composer/any other field:
        // that element owns the shortcut, not this card.
        if (focusedCard !== root) return;
      } else if (document.querySelectorAll(".ask-user-prompt").length > 1) {
        // Nothing focused and several questions on screen: there is no way to
        // tell which one the user meant, and claiming it would record in all
        // of them at once. Let them focus the one they want.
        return;
      }
      e.preventDefault();
      e.stopPropagation();
      toggleVoice();
    };
    // Capture phase: claim the key before the composer's bubble-phase listener.
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [voiceUsable, ask?.id, submitting, toggleVoice]);

  if (!ask || questions.length === 0) return null;
  if (submitting) return <div class="ask-user-resolved"><Check size={14} aria-hidden="true" /> {dismissing ? "Dismissed" : "Answered"}</div>;

  const q = questions[current];
  const options = (q.options || []).map((label) => ({ label }));
  const multiple = !!q.multiple;
  const selected = selections[current] || [];
  // What the user has answered so far, as it would be sent.
  const composed = finalAnswers(questions, answers, selections);
  const currentAnswer = answers[current] || "";
  // The free-text field only echoes the current answer when it isn't one of
  // the option labels (an option is shown via the highlighted button instead).
  const freeValue = !multiple && (q.options || []).includes(currentAnswer) ? "" : currentAnswer;

  const goTo = (idx) => setCurrent(Math.max(0, Math.min(questions.length - 1, idx)));

  const pick = (opt) => {
    // Ticking is not an answer to move on from: the user confirms with
    // Continue/Submit, so they can tick several.
    if (multiple) {
      setSelections((prev) => toggleSelection(prev, current, opt.label));
      return;
    }
    setAnswers((prev) => setAnswer(prev, current, opt.label));
    if (current < questions.length - 1) goTo(current + 1);
  };

  // Free text is controlled: every keystroke persists into answers[current] so
  // it survives navigating between questions (and reaches Skip/Submit).
  const changeFree = (text) => {
    setAnswers((prev) => setAnswer(prev, current, text));
  };

  const submitFree = () => {
    if (current < questions.length - 1) goTo(current + 1);
    else handleSubmit();
  };

  const resolve = async (finalAnswers) => {
    if (resolvingRef.current) return;
    resolvingRef.current = true;
    setSubmitting(true);
    try {
      await resolveAskUser(sid, ask.id, finalAnswers);
      onDone?.("answered");
    } catch (e) {
      console.error("Ask user resolve failed:", e);
      resolvingRef.current = false;
      setSubmitting(false);
    }
  };

  const handleSubmit = () => {
    const trimmed = composed.map((a) => a.trim());
    const idx = firstUnanswered(trimmed);
    if (idx !== -1) {
      goTo(idx);
      return;
    }
    resolve(trimmed);
  };

  const handleDismiss = async () => {
    if (resolvingRef.current) return;
    resolvingRef.current = true;
    setSubmitting(true);
    setDismissing(true);
    try {
      await dismissAskUser(sid, ask.id);
      onDone?.("dismissed");
    } catch (e) {
      console.error("Ask user dismiss failed:", e);
      resolvingRef.current = false;
      setSubmitting(false);
      setDismissing(false);
      // The card comes back as it was; say why, so a second tap is a choice.
      addToast({ title: "Could not dismiss this question", detail: "Try Dismiss again.", type: "error" });
    }
  };

  const handleSkip = (e) => {
    const armedPointerId = skipPointerDown.current;
    skipPointerDown.current = null;
    if (!skipActivates({ armedPointerId, pointerId: e?.pointerId, detail: e?.detail })) return;
    resolve(skipAnswers(questions, composed));
  };

  const canSubmit = allAnswered(composed);

  const last = current === questions.length - 1;
  // Continue is the primary: on an earlier question it steps forward, on the
  // last one it submits (jumping back to whatever is still blank).
  const blocked = submitBlocked({ last, canSubmit, count: questions.length });
  const handleContinue = () => {
    if (blocked) return;
    if (last) handleSubmit();
    else goTo(current + 1);
  };
  const handleSubmitClick = (e) => {
    const own = submitPointerDown.current;
    submitPointerDown.current = false;
    // `detail` is 0 for the keyboard and assistive technology: no pointer.
    if (e?.detail && !own) return;
    handleContinue();
  };
  // With one question there is nowhere to jump: the blank one is on screen.
  const jumps = last && !canSubmit && questions.length > 1;
  const continueLabel = last && !jumps ? "Submit" : "Continue";
  // The ⏎ drawn on Continue is a real key: Enter with focus on the card (a
  // click inside gives it focus) but not in the field or on a button, which
  // answer Enter themselves. Focus is never pulled from the composer.
  const onKeyDown = (e) => {
    if (e.key !== "Enter") return;
    const tag = e.target?.tagName;
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "BUTTON" || e.target?.isContentEditable) return;
    e.preventDefault();
    handleContinue();
  };

  return (
    <div class={`ask-user-prompt${compact ? " is-compact" : ""}`} ref={rootRef} tabIndex={-1} onKeyDown={onKeyDown}>
      <AskUserCard
        question={q.question}
        context={q.context || ""}
        options={options}
        currentAnswer={currentAnswer}
        multiple={multiple}
        selected={selected}
        onPick={pick}
        onSubmitFree={submitFree}
        freeValue={freeValue}
        onFreeChange={changeFree}
        voice={voiceUsable ? voice : null}
      />
      {voiceError && (
        <div class="ask-user-prompt-voice-error" role="alert">{voiceError}</div>
      )}
      {ask.async && !compact && (
        <div class="ask-user-prompt-async">Stop keeps this question open. Answer now or later, or Dismiss it.</div>
      )}
      <div class="ask-user-prompt-foot">
        {questions.length > 1 && (
          <div class="ask-user-prompt-nav" aria-label="Questions">
            <button
              type="button"
              class="ask-user-prompt-step"
              aria-label="Previous question"
              disabled={current === 0}
              onClick={() => goTo(current - 1)}
            >
              <ChevronUp size={15} />
            </button>
            <span class="ask-user-prompt-count zl-data" aria-live="polite">
              {current + 1}/{questions.length}
            </span>
            <button
              type="button"
              class="ask-user-prompt-step"
              aria-label="Next question"
              disabled={last}
              onClick={() => goTo(current + 1)}
            >
              <ChevronDown size={15} />
            </button>
          </div>
        )}
        <div class="ask-user-prompt-actions">
          {ask.async && (
            <button type="button" class="ask-user-prompt-skip ask-user-prompt-dismiss" onClick={handleDismiss}>
              Dismiss
            </button>
          )}
          {/* An async question waits without blocking anyone, so it has no
              Skip: it is answered or dismissed, never filled with '(skipped)'. */}
          {!ask.async && (
            <button
              type="button"
              class="ask-user-prompt-skip"
              onPointerDown={(e) => { skipPointerDown.current = e.pointerId ?? true; }}
              onPointerCancel={() => { skipPointerDown.current = null; }}
              onClick={handleSkip}
            >
              Skip
            </button>
          )}
          <button
            type="button"
            class="ask-user-prompt-submit"
            disabled={blocked}
            onPointerDown={() => { submitPointerDown.current = true; }}
            onPointerCancel={() => { submitPointerDown.current = false; }}
            onClick={handleSubmitClick}
          >
            {/* A phone's foot has no room for the long one (AskUserPrompt.css). */}
            {jumps && <span class="ask-user-prompt-jump">Submit — jump to unanswered</span>}
            <span class={jumps ? "ask-user-prompt-jump-short" : undefined}>{continueLabel}</span>
            <kbd class="ask-user-prompt-key" aria-hidden="true">⏎</kbd>
          </button>
        </div>
      </div>
    </div>
  );
}
