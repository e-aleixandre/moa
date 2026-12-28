import { useState } from "preact/hooks";
import { ChevronRight, MessageCircle } from "lucide-preact";
import { openAskedQuestion } from "../../data/case-actions.js";
import "./TalkNote.css";

// TalkNote — what the user and the agent said about a question, as one line of
// the chat: it opens the question on what was said, closed or not. One whose
// question is gone still says what was asked.
export function TalkNote({ block, sessionId }) {
  const [gone, setGone] = useState(false);
  const [busy, setBusy] = useState(false);
  const open = () => {
    if (busy) return;
    setBusy(true);
    openAskedQuestion(sessionId, block.questionId, { talk: true })
      .catch((e) => setGone(e?.status === 404 || !block.questionId ? "gone" : "failed"))
      .finally(() => setBusy(false));
  };
  return (
    <div class="zl-note-wrap">
      <button type="button" class="zl-note" onClick={open} aria-busy={busy}>
        <MessageCircle size={15} class="talk-note-ico" aria-hidden="true" />
        <span class="zl-note-l">You asked about</span>
        <span class="zl-note-subj talk-note-q">{block.question || "a question"}</span>
        <ChevronRight size={14} class="zl-note-go" aria-hidden="true" />
      </button>
      {gone && <p class="talk-note-gone" role="status">{gone === "gone" ? `This question is no longer kept. You asked: “${block.message}”` : "Couldn't open it. Try again."}</p>}
    </div>
  );
}
