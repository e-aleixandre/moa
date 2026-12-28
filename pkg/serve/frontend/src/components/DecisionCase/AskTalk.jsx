import { useEffect, useRef, useState } from "preact/hooks";
import { ArrowUp, ChevronRight, MessageCircle } from "lucide-preact";
import { OwnerAvatarFor } from "../Owners/OwnerAvatar.jsx";
import { GrowingField, LETTERS } from "./CaseOptions.jsx";
import { keepUnits } from "../../data/decision-case.js";
import { askOutbox, forgetAsks, sendAsk, unseenAsks } from "../../data/ask-outbox.js";
import { askRead, freshReply, markAskRead } from "../../data/ask-read.js";
import { newsExcerpt } from "../../data/for-you.js";
import { renderMarkdown } from "../../data/util/markdown.js";
import { useStore } from "../../hooks/useStore.js";
import "./AskTalk.css";

// What the user asks about a question before deciding, and what the agent
// answers. Asking never answers the question. DecisionCase says where each
// piece goes: a page of the same sheet, or a column where there is room.

// What the server takes. Typing stops at a length that always fits, whatever
// the script; dictation can go past it.
const MAX_QUESTION_BYTES = 8192;
const MAX_QUESTION = 2700;

// How long an answer is in sight before it counts as read.
const READ_MS = 900;

// The row that waits for the reply, after the last message.
const WAITS = { role: "agent" };

// useAskTalk — the talk about a question as it is on screen: what its thread
// has and what is on its way (data/ask-outbox.js). `live` is the question as it
// is now; onAsk(text, clientId) resolves once the server has the message, and
// onWhole() with the question and all of its thread: what comes with For you
// leaves out the start of a long one.
export function useAskTalk({ live, open, draft, onDraft, onAsk, onWhole }) {
  const [refused, setRefused] = useState("");
  const [sent, setSent] = useState(0); // messages sent from here
  const askIds = [live.askId, ...live.replaces];
  const outbox = useStore(askOutbox);
  const read = useStore(askRead);
  const [whole, setWhole] = useState(null); // the thread as it was read, or "failed"
  const earlier = Array.isArray(whole) && live.threadOmitted > 0 ? whole.filter((m) => m.id < live.thread[0].id) : [];
  const omitted = live.threadOmitted - earlier.length;
  const reading = open && omitted > 0 && whole !== "failed";
  useEffect(() => {
    if (!reading) return undefined;
    let on = true;
    Promise.resolve(onWhole?.()).then((o) => on && setWhole(o?.item?.thread || "failed"), () => on && setWhole("failed"));
    return () => { on = false; };
  }, [reading]);
  const messages = [...earlier, ...live.thread];
  const mine = unseenAsks(outbox, askIds, messages);
  const arrived = outbox.filter((e) => messages.some((m) => m.client_id === e.id)).map((e) => e.id);
  useEffect(() => { if (arrived.length) forgetAsks(arrived); }, [arrived.join()]);

  const rows = [
    ...messages.map((m) => ({ key: m.client_id || m.id, role: m.role, text: m.text, at: m.at })),
    ...mine.map((e) => ({ key: e.id, role: "user", text: e.text, state: e.state })),
  ];
  const last = rows[rows.length - 1];
  const sending = mine.some((e) => e.state === "sending");
  const unanswered = last?.role === "user" && last.state !== "failed";
  const waiting = unanswered && (!!last.state || live.threadWaiting);
  const fresh = mine.length ? null : freshReply(messages, askIds, read);

  const post = (text, key) => {
    setRefused("");
    setSent((n) => n + 1);
    sendAsk({ askId: askIds[0], session: live.sessionId }, text, onAsk, key);
  };
  return {
    rows, last, sending, waiting, fresh, sent, refused,
    omitted,
    earlier: earlier.length,
    missing: whole === "failed" ? () => setWhole(null) : null,
    full: live.threadFull,
    stopped: unanswered && !waiting,
    failed: last?.state === "failed",
    // The session has it and cannot go on until the user settles something else.
    stuck: waiting && live.blocked && !last.state,
    refuse: setRefused,
    markRead: () => markAskRead(askIds, fresh),
    send: () => {
      const text = draft.trim();
      if (!text || sending) return false;
      if (new TextEncoder().encode(text).length > MAX_QUESTION_BYTES) {
        setRefused("This question is too long to send. Shorten it and send it again.");
        return false;
      }
      onDraft("");
      post(text);
      return true;
    },
    again: (row) => post(row.text, row.key),
    rewrite: (row) => {
      forgetAsks([row.key]);
      onDraft([row.text, draft.trim()].filter(Boolean).join("\n"));
    },
  };
}

// Said — the agent's side: its answer or, with `state`, the line that waits
// for it. One element for both, so the answer lands where the line was.
function Said({ owner, state, text }) {
  return (
    <div class={`dc-msg is-agent${state ? " is-waiting" : ""}`} role={state ? "status" : undefined}>
      {owner && <OwnerAvatarFor owner={owner} state={state || "idle"} size={24} />}
      {state ? <p key="waits">{text}</p>
        : <div key="said" class="dc-said zl-prose" dangerouslySetInnerHTML={{ __html: renderMarkdown(keepUnits(text)) }} />}
    </div>
  );
}

// TalkRows — the messages, in the box that scrolls them. A message is in its
// place from the moment it is sent, and is the same one when the thread brings
// it back; one that could not be sent stays there and says so. The last
// exchange keeps the room its answer will take, so nothing moves when it comes.
export function TalkRows({ talk, owner, name, closed, onRewrite }) {
  const { rows, last, waiting, sending, stuck, sent, fresh } = talk;
  const box = useRef(null);
  const all = waiting ? [...rows, WAITS] : rows;
  const from = rows.reduce((at, r, i) => (r.role === "user" ? i : at), 0);

  // It opens on the last exchange, and a message just sent goes to the top.
  const lastAsked = rows[from]?.role === "user" ? rows[from].key : null;
  // The start of a long talk arrives after, above: it is back on the last one.
  const shown = useRef(null);
  useEffect(() => {
    const el = lastAsked && [...box.current.querySelectorAll(".is-you")].pop();
    const added = shown.current !== null && shown.current !== talk.earlier;
    if (!el || (shown.current !== null && !sent && !added)) return;
    const top = el.getBoundingClientRect().top - box.current.getBoundingClientRect().top - 16;
    box.current.scrollBy?.({ top, behavior: shown.current === null || added ? "auto" : "smooth" });
    shown.current = talk.earlier;
  }, [lastAsked, sent, talk.earlier]);

  // Read once its start has been in sight for a moment.
  const markRead = useRef(null);
  markRead.current = talk.markRead;
  useEffect(() => {
    if (!fresh) return undefined;
    const el = [...box.current.querySelectorAll(".dc-said")].pop();
    if (!el || !globalThis.IntersectionObserver) { markRead.current(); return undefined; }
    let timer = null;
    let inSight = false;
    const sync = () => {
      const seen = inSight && document.visibilityState !== "hidden";
      if (seen && !timer) timer = setTimeout(() => markRead.current(), READ_MS);
      if (!seen) { clearTimeout(timer); timer = null; }
    };
    const watch = new IntersectionObserver(([e]) => { inSight = e.isIntersecting && e.intersectionRect.height >= Math.min(30, e.boundingClientRect.height * 0.9); sync(); }, { root: box.current, threshold: [0, 0.1, 0.3, 0.9, 1] });
    watch.observe(el);
    document.addEventListener("visibilitychange", sync);
    return () => { clearTimeout(timer); watch.disconnect(); document.removeEventListener("visibilitychange", sync); };
  }, [fresh?.id]);

  const draw = (row, i) => (row.role === "user" ? (
    <div key={row.key} class={`dc-msg is-you${row.state === "sending" ? " is-sending" : ""}`}>
      <p>{keepUnits(row.text)}</p>
      {row.state === "failed" && (
        <span class="dc-unsent" role="alert">
          Not sent.
          {!closed && !talk.full && (
            <>
              <button type="button" disabled={sending} onClick={() => talk.again(row)}>Try again</button>
              <button type="button" onClick={() => { talk.rewrite(row); onRewrite(); }}>Edit</button>
            </>
          )}
        </span>
      )}
    </div>
  ) : (
    // Keyed by what it answers, as the line that waited for it was.
    <Said
      key={all[i - 1]?.role === "user" ? `re-${all[i - 1].key}` : row.key}
      owner={owner}
      state={row !== WAITS ? null : stuck ? "asks" : "working"}
      text={row !== WAITS ? row.text
        : last.state === "sending" ? "Sending…"
          : stuck ? `${name} needs your OK on something else first. Find it in For you.`
            : "Looking into it. You can leave meanwhile."}
    />
  ));
  return (
    <div class="dc-talk-scroll" ref={box}>
      <div class="dc-talk-rows" role="log" aria-label="What you have talked about this">
        {rows.length === 0 && !closed && <p class="dc-talk-hint">Ask anything you need to decide. The question stays open meanwhile.</p>}
        {talk.omitted > 0 && (talk.missing
          ? <button type="button" class="dc-talk-more" onClick={talk.missing}>Couldn't load the earlier messages. Try again</button>
          : <p class="dc-talk-hint">Loading the earlier messages…</p>)}
        {all.slice(0, from).map((row, i) => draw(row, i))}
        {rows.length > 0 && (
          <div key="last" class={`dc-talk-last${sent ? " is-holding" : ""}`}>
            {all.slice(from).map((row, i) => draw(row, from + i))}
            {talk.stopped && !closed && (
              <p class="dc-talk-hint" role="status">{name} stopped without answering here. {talk.full ? "Decide without it." : "Ask again, or decide without it."}</p>
            )}
          </div>
        )}
      </div>
    </div>
  );
}

// AskField — where the user asks, or why nothing more can be asked.
export function AskField({ talk, draft, onDraft, fieldRef, name, enterSends, onSent }) {
  if (talk.full) return <p ref={fieldRef} tabIndex={-1} class="dc-talk-full" role="status">You've asked all this question can hold. Choose an option, or write your own under “Something else”.</p>;
  const send = () => { if (talk.send()) onSent?.(); };
  return (
    <>
      {talk.refused && <p class="dc-error" role="alert">{talk.refused}</p>}
      <div class="dc-composer" onClick={(e) => { if (!e.target.closest("button")) fieldRef.current?.focus(); }}>
        <GrowingField
          fieldRef={fieldRef} value={draft} onChange={onDraft} placeholder={`Ask ${name}…`} label={`Ask ${name} about this`} maxLength={MAX_QUESTION}
          onVoiceError={talk.refuse}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.shiftKey && !e.isComposing && enterSends) { e.preventDefault(); e.stopPropagation(); send(); }
          }}
        >
          <button type="button" class="dc-send" aria-label="Send question" disabled={!draft.trim() || talk.sending} onClick={send}><ArrowUp size={18} aria-hidden="true" /></button>
        </GrowingField>
      </div>
    </>
  );
}

// AskedLine — right under the question: that there is a talk about it, how
// long it is, and whether it has something new or on its way.
export function AskedLine({ talk, owner, name, age, onOpen }) {
  const { rows, waiting, fresh, failed, stopped } = talk;
  if (!rows.length) return null;
  const answer = [...rows].reverse().find((r) => r.role === "agent");
  const lead = failed ? "Your question was not sent"
    : waiting ? `${name} is answering you`
      : stopped ? `${name} stopped without answering`
        : fresh ? `${name} answered you` : "You talked about this";
  const count = rows.length + (talk.omitted || 0);
  return (
    <button type="button" class={`dc-talked${fresh ? " is-new" : ""}${failed ? " is-failed" : ""}`} onClick={onOpen}>
      <span class="dc-talked-ico">
        {owner && (waiting || fresh) ? <OwnerAvatarFor owner={owner} state={waiting ? "working" : "idle"} size={24} /> : <MessageCircle size={16} aria-hidden="true" />}
      </span>
      <span class="dc-talked-main">
        <span class="dc-talked-t">
          <b>{lead}</b>
          <span>{count} message{count === 1 ? "" : "s"}{answer?.at && !waiting && !fresh && age ? ` · ${age(answer.at)}` : ""}</span>
        </span>
        {fresh && <span class="dc-talked-x">{newsExcerpt(fresh.text)}</span>}
      </span>
      {fresh && <i class="ask-dot" role="img" aria-label="Not read" />}
      <ChevronRight size={16} class="dc-talked-go" aria-hidden="true" />
    </button>
  );
}

// OptionStrip — the options in one line, while the talk covers them. Choosing
// here only chooses: it still takes Confirm.
export function OptionStrip({ q, choice, onPick }) {
  return (
    <div class="dc-strip" role="group" aria-label="The options">
      {q.options.map((o, i) => {
        const on = choice.picks.includes(i);
        return (
          <button key={i} type="button" class={`dc-chip${on ? " is-on" : ""}`} aria-pressed={on} onClick={() => onPick(i)}>
            <span class="dc-key" aria-hidden="true">{LETTERS[i]}</span><span class="dc-chip-t">{o.label}</span>
          </button>
        );
      })}
    </div>
  );
}
