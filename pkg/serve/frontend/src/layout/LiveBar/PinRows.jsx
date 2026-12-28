import { useState } from "preact/hooks";
import { AlertTriangle, Check, ChevronDown, Clock3, KeyRound, MessageCircleQuestionMark, Repeat, SquareTerminal, UserCheck } from "lucide-preact";
import { useStore } from "../../hooks/useStore.js";
import { QuestionCall, StopQuestionCall } from "../../components/ForYou/QuestionCall.jsx";
import { CompletionFlow, TasksGlyph } from "../../components/Tasks/parts.jsx";
import { heldText, itemTitle, missedText } from "../../data/question-origin.js";
import { selectSessionDirectory } from "../../data/tasks.js";
import { awaitingPermission } from "../../data/tasks-model.js";
import { deviceZone, isRepeat, schedRight } from "../../data/schedule-model.js";
import { foldRows, questionLine } from "../../data/session-pins.js";
import { askRead, talkOf } from "../../data/ask-read.js";
import "./PinRows.css";

// PinRows — the live panel's first two groups: what asks something of you
// ("Asked of you": the open question, runs that need your OK, requests) and what
// is scheduled into this conversation (data/session-pins.js).

function TapOnly() {
  return <span class="zl-pin-tap"><UserCheck size={12} aria-hidden="true" />Only you can answer</span>;
}

// QuestionNeeds — what goes with a question wherever it is read: that only
// the user can answer it, the call it will make, and the way to stop that call.
export function QuestionNeeds({ item }) {
  return (
    <>
      {!!item.requires_tap && <TapOnly />}
      <QuestionCall item={item} />
      <StopQuestionCall item={item} />
    </>
  );
}

const WAIT_ICON = { question: MessageCircleQuestionMark, permission: SquareTerminal, secret: KeyRound };
const WAIT_ACT = { question: "Answer", permission: "Review", secret: "Enter" };

// WaitingRow — one thing that waits for the user, in short; the whole row
// opens it. `item.from` names the session that asks when it is not this
// conversation.
export function WaitingRow({ item, onAnswer }) {
  const Icon = WAIT_ICON[item.kind] || MessageCircleQuestionMark;
  const more = (item.questions?.length || 1) - 1;
  const text = itemTitle(item);
  const talk = talkOf(item, useStore(askRead));
  return (
    <div class="zl-pin-row is-ask" onClick={onAnswer}>
      <span class="zl-pin-ico is-amber"><Icon size={14} aria-hidden="true" /></span>
      <span class="zl-pin-main">
        <span class="zl-pin-t is-wrap">{questionLine(text, 130)}</span>
        <span class="zl-pin-needs">
          {talk === "new" && <span class="is-new"><i class="ask-dot" aria-hidden="true" />New answer</span>}
          {talk === "waiting" && <span>Answering you</span>}
          {item.from && <span class="zl-pin-from">{item.from}</span>}
          {item.missed && <span>{missedText(item.missed)}</span>}
          {more > 0 && <span class="zl-pin-more-q">and {more} more</span>}
          <QuestionNeeds item={item} />
        </span>
      </span>
      <button type="button" class="zl-pin-act is-amber" aria-label={`${WAIT_ACT[item.kind]}: ${text}`} onClick={(e) => { e.stopPropagation(); onAnswer(); }}>
        {WAIT_ACT[item.kind]}
      </button>
    </div>
  );
}

// HeldRow — the question this session's owner has. It asks nothing of the
// user, who may still answer it.
export function HeldRow({ ask, onAnswer }) {
  const text = itemTitle({ kind: "question", questions: ask.questions });
  return (
    <div class="zl-pin-row is-ask" onClick={onAnswer}>
      <span class="zl-pin-ico"><MessageCircleQuestionMark size={14} aria-hidden="true" /></span>
      <span class="zl-pin-main">
        <span class="zl-pin-t is-wrap">{questionLine(text, 130)}</span>
        <span class="zl-pin-needs"><span>{heldText(ask)}</span></span>
      </span>
      <button type="button" class="zl-pin-act" aria-label={`Open: ${text}`} onClick={(e) => { e.stopPropagation(); onAnswer(); }}>Open</button>
    </div>
  );
}

// ScheduledRow — a run to come, or one that waits for the user's OK. Both
// open the task, where it is run, skipped, paused or deleted; the late one asks.
export function ScheduledRow({ t, now, late = false, onOpenTask }) {
  const right = schedRight(t, now, deviceZone());
  const Icon = late ? AlertTriangle : isRepeat(t) ? Repeat : Clock3;
  return (
    <button type="button" class="zl-pin-row" onClick={() => onOpenTask?.(t.id)}>
      <span class={`zl-pin-ico${late ? " is-amber" : ""}`}><Icon size={13} aria-hidden="true" /></span>
      <span class="zl-pin-main">
        <span class="zl-pin-t">{t.title}</span>
        {late && <span class="zl-pin-late">Late{right.startsWith("was ") && ` · ${right}`}</span>}
      </span>
      {late
        ? <span class="zl-pin-act is-amber">Review</span>
        : <span class="zl-pin-when zl-data">{right}</span>}
    </button>
  );
}

// RequestNote — Done with its optional note.
export function RequestNote({ task, phone, onClose }) {
  const sessions = useStore(selectSessionDirectory);
  return <CompletionFlow task={task} sessions={sessions} phone={phone} onDone={onClose} onCancel={onClose} />;
}

// RequestRow — something this session asked of the user. Done asks for its
// optional note in place, or where the host says (`onDone`: the phone's sheet);
// a request to another owner is answered in its task.
export function RequestRow({ task, onDone, onOpenTask }) {
  const [closing, setClosing] = useState(false);
  if (closing) {
    return (
      <div class="zl-pin-card">
        <div class="zl-pin-card-head">
          <span class="zl-pin-ico"><TasksGlyph /></span>
          <span class="zl-pin-card-t">{task.title}</span>
        </div>
        <RequestNote task={task} onClose={() => setClosing(false)} />
      </div>
    );
  }
  return (
    <div class="zl-pin-row" onClick={() => onOpenTask?.(task.id)}>
      <span class="zl-pin-ico"><TasksGlyph /></span>
      <button type="button" class="zl-pin-main zl-pin-link" onClick={(e) => { e.stopPropagation(); onOpenTask?.(task.id); }}>
        <span class="zl-pin-t is-two">{task.title}</span>
      </button>
      {awaitingPermission(task) ? (
        // The server refuses Done until the request is sent, allowed or
        // declined; the task has those three answers.
        <button type="button" class="zl-pin-act" onClick={(e) => { e.stopPropagation(); onOpenTask?.(task.id); }}>Answer</button>
      ) : (
        <button type="button" class="zl-pin-act" aria-label={`Done: ${task.title}`} onClick={(e) => { e.stopPropagation(); if (onDone) onDone(task); else setClosing(true); }}>
          <Check size={14} strokeWidth={2.4} aria-hidden="true" />Done
        </button>
      )}
    </div>
  );
}

export function PinGroup({ title, n, children }) {
  return (
    <div class="zl-live-grp">
      <div class="zl-group"><span>{title}</span><span class="zl-group-n zl-data">{n}</span></div>
      {children}
    </div>
  );
}

// FoldedRows — the first rows of a long group and "N more", in place.
export function FoldedRows({ rows, row }) {
  const [all, setAll] = useState(false);
  const { shown, more } = foldRows(rows, all);
  return (
    <>
      {shown.map(row)}
      {more > 0 && (
        <button type="button" class="zl-pin-row zl-pin-more" onClick={() => setAll(true)}>
          <span class="zl-pin-ico" aria-hidden="true"><ChevronDown size={13} /></span>
          <span class="zl-pin-main">{more} more</span>
        </button>
      )}
    </>
  );
}
