import { useEffect, useRef, useState } from "preact/hooks";
import { ArrowUp } from "lucide-preact";
import { OwnerAvatarFor } from "../Owners/OwnerAvatar.jsx";
import { GrowingField } from "./CaseOptions.jsx";
import { keepUnits } from "../../data/decision-case.js";
import { askOutbox, forgetAsks, sendAsk, unseenAsks } from "../../data/ask-outbox.js";
import { useStore } from "../../hooks/useStore.js";

// What the server takes. Typing stops at a length that always fits, whatever
// the script; dictation can go past it.
const MAX_QUESTION_BYTES = 8192;
const MAX_QUESTION = 2700;

// The row that waits for the reply, after the last message.
const WAITS = { role: "agent" };

// CaseThread — the case's own conversation: what the user asked before
// deciding and what the agent answered. Asking never answers the question.
// A message is in its place from the moment it is sent, and is the same one
// when the thread brings it back (data/ask-outbox.js); one that could not be
// sent stays there and says so. `askIds` are the question and the versions it
// replaced. `onAsk(text, clientId)` resolves once the server has it.
// `pending`: a reply to the last message can still come;
// `blocked`: not before the user settles something else the session waits for;
// `full`: nothing more can be asked; `omitted`: earlier messages not listed.
export function CaseThread({ askIds, messages, pending = false, blocked = false, full = false, omitted = 0, project = "", closed = false, owner, draft, onDraft, onAsk, fieldRef, docked = false }) {
  const [refused, setRefused] = useState("");
  const list = useRef(null);
  const ownField = useRef(null);
  const field = fieldRef || ownField;
  const outbox = useStore(askOutbox);
  const mine = unseenAsks(outbox, askIds, messages);
  const arrived = outbox.filter((e) => messages.some((m) => m.client_id === e.id)).map((e) => e.id);
  useEffect(() => { if (arrived.length) forgetAsks(arrived); }, [arrived.join()]);

  const rows = [
    ...messages.map((m) => ({ key: m.client_id || m.id, role: m.role, text: m.text })),
    ...mine.map((e) => ({ key: e.id, role: "user", text: e.text, state: e.state })),
  ];
  const last = rows[rows.length - 1];
  const sending = mine.some((e) => e.state === "sending");
  const unanswered = last?.role === "user" && last.state !== "failed";
  const waiting = unanswered && (!!last.state || pending);
  const stuck = blocked && !last?.state; // the session has it and cannot go on
  const awaited = useRef(false);
  const first = useRef(true);
  useEffect(() => {
    // Opening shows the latest, and so does sending. A reply takes the place of
    // the line that waited for it: it only moves the page to be read from its
    // start, and only under the eyes of who was waiting there.
    const end = list.current?.lastElementChild;
    const replied = awaited.current && last?.role === "agent";
    awaited.current = waiting;
    if (!end || (first.current && !docked)) { first.current = false; return; }
    if (!replied || first.current || inSight(end)) end.scrollIntoView({ block: "nearest", behavior: first.current ? "auto" : "smooth" });
    first.current = false;
  }, [rows.length, last?.state]);

  const send = () => {
    const text = draft.trim();
    if (!text || sending || closed) return;
    if (new TextEncoder().encode(text).length > MAX_QUESTION_BYTES) {
      setRefused("This question is too long to send. Shorten it and send it again.");
      return;
    }
    setRefused("");
    onDraft("");
    sendAsk(askIds[0], text, onAsk);
  };
  const rewrite = (row) => {
    forgetAsks([row.key]);
    onDraft([row.text, draft.trim()].filter(Boolean).join("\n"));
    field.current?.focus();
  };
  const onKeyDown = (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing && !docked) { e.preventDefault(); e.stopPropagation(); send(); }
  };

  return (
    <div class={`dc-thread${docked ? " is-docked" : ""}`}>
      <div class="dc-msgs" ref={list} role="log" aria-label="Questions about this case">
        {rows.length === 0 && (
          <p class="dc-thread-empty">Ask anything you need to decide. The question stays open meanwhile.</p>
        )}
        {omitted > 0 && <p class="dc-thread-empty">Earlier messages are in the conversation that asked.</p>}
        {[...rows, ...(waiting ? [WAITS] : [])].map((row, i) => (
          row.role === "user" ? (
            <div key={row.key} class={`dc-msg is-you${row.state === "sending" ? " is-sending" : ""}`}>
              <p>{keepUnits(row.text)}</p>
              {row.state === "failed" && (
                <span class="dc-unsent" role="alert">
                  Not sent.
                  {!closed && !full && (
                    <>
                      <button type="button" disabled={sending} onClick={() => sendAsk(askIds[0], row.text, onAsk, row.key)}>Try again</button>
                      <button type="button" onClick={() => rewrite(row)}>Edit</button>
                    </>
                  )}
                </span>
              )}
            </div>
          ) : (
            // Keyed by what it answers, as the line that waited for it was.
            <Said
              key={rows[i - 1]?.role === "user" ? `re-${rows[i - 1].key}` : row.key}
              owner={owner}
              state={row !== WAITS ? null : stuck ? "asks" : "working"}
            >
              {row !== WAITS ? keepUnits(row.text)
                : sending ? "Sending…"
                  : stuck ? `${project || "The session"} needs your OK on something else first. Find it in For you.`
                    : "Looking into it. You can leave meanwhile."}
            </Said>
          )
        ))}
        {unanswered && !waiting && !closed && (
          <p class="dc-thread-empty" role="status">{project || "The session"} stopped without answering here. {full ? "Decide without it." : "Ask again, or decide without it."}</p>
        )}
      </div>
      <div class="dc-composer-wrap">
        {refused && !full && <p class="dc-error" role="alert">{refused}</p>}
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
            onVoiceError={setRefused}
          >
            <button type="button" class="dc-send" aria-label="Send question" disabled={!draft.trim() || sending || closed} onClick={send}>
              <ArrowUp size={18} aria-hidden="true" />
            </button>
          </GrowingField>
        </div>}
      </div>
    </div>
  );
}

// Said — the agent's side: its reply or, with `state`, the line that waits for
// it. One element for both, so the reply lands where the line was.
function Said({ owner, state, children }) {
  return (
    <div class={`dc-msg is-agent${state ? " is-waiting" : ""}`} role={state ? "status" : undefined}>
      {owner && <OwnerAvatarFor owner={owner} state={state || "idle"} size={24} />}
      <p key={state ? "waits" : "said"}>{children}</p>
    </div>
  );
}

// Whether its start is on screen, inside whatever scrolls it.
function inSight(el) {
  let box = el.parentElement;
  while (box && box.scrollHeight <= box.clientHeight) box = box.parentElement;
  const { top } = el.getBoundingClientRect();
  const port = box?.getBoundingClientRect();
  return !port || (top >= port.top && top < port.bottom);
}
