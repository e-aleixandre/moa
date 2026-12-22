import { useEffect, useState } from "preact/hooks";
import { ChevronDown, MessageCircleQuestionMark, UserCheck } from "lucide-preact";
import { AskUserPrompt } from "./AskUserPrompt.jsx";
import { MobileSheet } from "../../layout/mobile/MobileSheet/MobileSheet.jsx";
import { QuestionCall, StopQuestionCall } from "../ForYou/QuestionCall.jsx";
import { useStore } from "../../hooks/useStore.js";
import { forYouSlice, openForYouCase } from "../../data/for-you.js";
import "./AsyncAskPin.css";

// AsyncAskPin — an open asynchronous question, pinned over the composer the
// way a scheduled run or a request is (Tasks' PinnedTaskLine): one line that
// says what was asked, while the session keeps working and the transcript
// stays readable. Answer opens the card in place, inside the pin; Later folds
// it back. A blocking question keeps its full card in the transcript. On the
// phone the pin stays one line and Answer opens the card in a bottom sheet
// (the one-sheet MobileSheet); closing it returns to the pin.
export function AsyncAskPin({ session, phone = false }) {
  const ask = session?.pendingAsk;
  const [open, setOpen] = useState(false);
  useEffect(() => setOpen(false), [ask?.id]);
  // For you is refreshed on every call change; the ask is as posted.
  const listed = useStore((s) => forYouSlice(s).items.find((i) => i.id === ask?.id));
  const call = { ...(listed ? { id: ask?.id, call_at: listed.call_at, call_state: listed.call_state } : ask), session_id: session?.id };
  if (!ask?.async || !(ask.questions?.length > 0)) return null;
  const first = ask.questions[0];
  const more = ask.questions.length - 1;
  const tap = !!ask.requires_tap;
  // A decision case is read and answered on its own page.
  const answer = () => (first.case ? openForYouCase(ask.id) : setOpen(true));
  const inPin = open && !phone;
  return (
    <div class="tk-pin-host">
      <div
        class={`tk-pin aq-pin${phone ? " is-phone" : ""}${inPin ? " is-open" : ""}`}
        role="region"
        aria-label="Question for you"
      >
        {inPin ? (
          <>
            <div class="aq-pin-head">
              <span class="aq-pin-ico"><MessageCircleQuestionMark size={15} aria-hidden="true" /></span>
              <span class="tk-pin-k">{more > 0 ? `${ask.questions.length} questions` : "Question"}</span>
              {tap && <span class="aq-pin-tap"><UserCheck size={12} aria-hidden="true" />Only you can answer</span>}
              <QuestionCall item={call} />
              <StopQuestionCall item={call} />
              <span class="aq-pin-spring" />
              <button type="button" class="aq-pin-later" onClick={() => setOpen(false)} aria-label="Answer later">
                Later<ChevronDown size={14} aria-hidden="true" />
              </button>
            </div>
            <div class="aq-pin-body">
              <AskUserPrompt key={ask.id} session={session} compact />
            </div>
          </>
        ) : (
          <div class="tk-pin-bar" onClick={answer}>
            <span class="aq-pin-ico"><MessageCircleQuestionMark size={15} aria-hidden="true" /></span>
            {phone ? (
              // The phone has one column: the question takes two lines at
              // most (the sheet shows it whole) and what it needs goes in one
              // row below it. The clamp is on the span: WebKit ignores
              // -webkit-line-clamp on a <button>.
              <span class="aq-pin-main">
                <button type="button" class="tk-pin-t" onClick={(e) => { e.stopPropagation(); answer(); }}>
                  <span class="aq-pin-q">{first.question}</span>
                </button>
                {(more > 0 || tap || call?.call_state) && (
                  <span class="aq-pin-meta">
                    {more > 0 && <span class="tk-pin-more tk-data" aria-label={`${more} more`}>+{more}</span>}
                    {tap && <span class="aq-pin-tap"><UserCheck size={12} aria-hidden="true" />Only you can answer</span>}
                    <QuestionCall item={call} />
                  </span>
                )}
              </span>
            ) : (
              <>
                <button type="button" class="tk-pin-t" onClick={(e) => { e.stopPropagation(); answer(); }}>
                  {first.question}
                </button>
                {more > 0 && <span class="tk-pin-more tk-data" aria-label={`${more} more`}>+{more}</span>}
                {tap && <span class="aq-pin-tap"><UserCheck size={12} aria-hidden="true" />Only you can answer</span>}
                <QuestionCall item={call} />
                <StopQuestionCall item={call} />
              </>
            )}
            <button type="button" class="tk-pin-done aq-pin-answer" onClick={(e) => { e.stopPropagation(); answer(); }}>
              Answer
            </button>
          </div>
        )}
      </div>
      {phone && (
        <MobileSheet open={open} onClose={() => setOpen(false)} title={more > 0 ? `${ask.questions.length} questions` : "Question"}>
          <div class="aq-sheet-body">
            {tap && <span class="aq-pin-tap"><UserCheck size={12} aria-hidden="true" />Only you can answer</span>}
            <QuestionCall item={call} />
            <StopQuestionCall item={call} />
            <AskUserPrompt key={ask.id} session={session} />
          </div>
        </MobileSheet>
      )}
    </div>
  );
}
