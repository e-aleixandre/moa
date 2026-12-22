import { useEffect, useRef, useState } from "preact/hooks";
import { ArrowUp } from "lucide-preact";
import { OwnerAvatarFor } from "../Owners/OwnerAvatar.jsx";
import { GrowingField } from "./CaseOptions.jsx";
import { keepUnits } from "../../data/decision-case.js";

const newMessageId = () => Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, "0")).join("");

// What the server takes. Typing stops at a length that always fits, whatever
// the script; dictation can go past it.
const MAX_QUESTION_BYTES = 8192;
const MAX_QUESTION = 2700;

// CaseThread — the case's own conversation: what the user asked before
// deciding and what the agent answered. Asking never answers the question.
// `onAsk(text, clientId)` resolves once the server has it; the reply arrives
// later with the case itself, so the thread only draws `messages` and what is
// on its way. `pending`: a reply to the last message can still come;
// `blocked`: not before the user settles something else the session waits for;
// `full`: nothing more can be asked; `omitted`: earlier messages not listed.
export function CaseThread({ messages, pending = false, blocked = false, full = false, omitted = 0, project = "", closed = false, owner, draft, onDraft, onAsk, fieldRef, docked = false }) {
  const [sending, setSending] = useState(null);
  const [failed, setFailed] = useState("");
  const end = useRef(null);
  const ownField = useRef(null);
  const field = fieldRef || ownField;
  const count = messages.length;
  const unanswered = !sending && messages[count - 1]?.role === "user";
  const waiting = !!sending || (unanswered && pending);
  const first = useRef(true);
  useEffect(() => {
    // Opening shows the latest; a message that arrives slides into view.
    if (docked || !first.current) end.current?.scrollIntoView({ block: "nearest", behavior: first.current ? "auto" : "smooth" });
    first.current = false;
  }, [count, !!sending, failed]);

  // A send that failed may have arrived: trying the same text again is the
  // same message.
  const attempt = useRef(null);
  const send = () => {
    const text = draft.trim();
    if (!text || sending || closed) return;
    if (new TextEncoder().encode(text).length > MAX_QUESTION_BYTES) {
      setFailed("This question is too long to send. Shorten it and send it again.");
      return;
    }
    if (attempt.current?.text !== text) attempt.current = { text, id: newMessageId() };
    setFailed("");
    setSending(text);
    onDraft("");
    onAsk(text, attempt.current.id)
      .then(() => { attempt.current = null; })
      .catch(() => { onDraft(text); setFailed("Couldn't send your question. Try again."); })
      .finally(() => setSending(null));
  };
  const onKeyDown = (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing && !docked) { e.preventDefault(); e.stopPropagation(); send(); }
  };

  return (
    <div class={`dc-thread${docked ? " is-docked" : ""}`}>
      <div class="dc-msgs" role="log" aria-label="Questions about this case">
        {count === 0 && !sending && (
          <p class="dc-thread-empty">Ask anything you need to decide. The question stays open meanwhile.</p>
        )}
        {omitted > 0 && <p class="dc-thread-empty">Earlier messages are in the conversation that asked.</p>}
        {messages.map((m) => (
          m.role === "user"
            ? <div key={m.id} class="dc-msg is-you"><p>{keepUnits(m.text)}</p></div>
            : (
              <div key={m.id} class="dc-msg is-agent">
                {owner && <OwnerAvatarFor owner={owner} state="idle" size={24} />}
                <p>{keepUnits(m.text)}</p>
              </div>
            )
        ))}
        {sending && <div class="dc-msg is-you is-sending"><p>{sending}</p></div>}
        {waiting && (
          <div class="dc-msg is-agent is-waiting" role="status">
            {owner && <OwnerAvatarFor owner={owner} state={blocked && !sending ? "asks" : "working"} size={24} />}
            <p>{sending ? "Sending…"
              : blocked ? `${project || "The session"} needs your OK on something else first. Find it in For you.`
                : "Looking into it. You can leave, the answer will be here."}</p>
          </div>
        )}
        {unanswered && !pending && !closed && (
          <p class="dc-thread-empty" role="status">{project || "The session"} stopped without answering here. {full ? "Decide without it." : "Ask again, or decide without it."}</p>
        )}
        <div ref={end} />
      </div>
      <div class="dc-composer-wrap">
        {failed && !full && <p class="dc-error" role="alert">{failed}</p>}
        {full && <p ref={field} tabIndex={-1} class="dc-thread-full" role="status">You've asked all this case can hold. Choose an option, or write your own under “Something else”.</p>}
        {!full && <div class="dc-composer" onClick={(e) => { if (!e.target.closest("button")) field.current?.focus(); }}>
          <GrowingField
            fieldRef={field}
            value={draft}
            onChange={onDraft}
            onKeyDown={onKeyDown}
            placeholder="Write a question…"
            label="Ask about this case"
            maxLength={MAX_QUESTION}
            onVoiceError={setFailed}
          >
            <button type="button" class="dc-send" aria-label="Send question" disabled={!draft.trim() || !!sending || closed} onClick={send}>
              <ArrowUp size={18} aria-hidden="true" />
            </button>
          </GrowingField>
        </div>}
      </div>
    </div>
  );
}
