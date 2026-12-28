import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { flushSync } from "preact/compat";
import { ArrowUpRight, Check, ChevronRight, Loader2, MessageCircle } from "lucide-preact";
import { QuestionCall, StopQuestionCall } from "../ForYou/QuestionCall.jsx";
import { BackIcon, Keycap, MOD_ENTER } from "../Tasks/parts.jsx";
import { tap } from "../../data/haptics.js";
import { hasBlockingOverlay } from "../../data/overlays.js";
import { hasOpenLayer } from "../../data/overlay-layers.js";
import { skipAnswers } from "../../data/ask-user-machine.js";
import { NO_CHOICE, answerOf, caseSignature, closedText, keepUnits, nextBlank, pick, writeOwn } from "../../data/decision-case.js";
import { askOutbox, forgetAsks, unseenAsks } from "../../data/ask-outbox.js";
import { forgetWords, keepWords, moveWords, wordsOf } from "../../data/question-words.js";
import { store } from "../../data/store.js";
import { useEdgeSwipeBack } from "../../hooks/useEdgeSwipeBack.js";
import { useKeyboardBox } from "../../hooks/useKeyboardBox.js";
import { CaseOptions, LETTERS } from "./CaseOptions.jsx";
import { CaseEvidence } from "./CaseEvidence.jsx";
import { AskField, AskedLine, OptionStrip, TalkRows, useAskTalk } from "./AskTalk.jsx";
import { useSheetSize, useTalkRoom } from "./talk-place.js";
import { CaseViewer } from "./CaseViewer.jsx";
import "./DecisionCase.css";

// How long "Sent" stays before the question gives way: enough to be read.
const SENT_MS = 420;
// A question past this many characters is a paragraph, and is set as one.
const LONG = 160;

// What the user typed and did not send is kept by question: leaving it, or
// going on to the next one, never loses words. Choices are not kept.
const keepDraft = (c, patch) => keepWords(c.id, { ...patch, session: c.sessionId });
function ownWords(c) {
  const { own } = wordsOf(c.id);
  return c.questions.map((_, i) => own[i] || "");
}
// forgetAll drops everything the user wrote about a question that is over.
function forgetAll(c) {
  forgetAsks(unseenAsks(askOutbox(store.get()), [c.askId, ...c.replaces], []).map((e) => e.id));
  forgetWords(c.id);
}
// Words left in a question are its answer until an option takes their place.
const firstChoices = (c) => ownWords(c).map((text, i) => (text ? writeOwn(c.questions[i], NO_CHOICE) : NO_CHOICE));

const typing = (el) => !!el?.closest?.("input, textarea, select, [contenteditable='true']");
const underLayer = () => hasBlockingOverlay() || hasOpenLayer();

// confirmText — the button names what it is about to send.
function confirmText(questions, choices, owns) {
  if (questions.length > 1) return `Send ${questions.length} answers`;
  const [q] = questions;
  const { picks, own } = choices[0];
  if (own || !picks.length) return "Send answer";
  if (!q.multiple) return `Confirm ${LETTERS[picks[0]] || ""}`.trim();
  const n = picks.length + (owns[0].trim() ? 1 : 0);
  return `Confirm ${n} ${n === 1 ? "choice" : "choices"}`;
}
// And, while there is nothing to send, what to do first.
function missingText([q], choice) {
  if (choice.own || !q.options.length) return "Write your answer";
  return q.multiple ? "Choose options" : "Choose an option";
}

// DecisionCase — what an agent asks, read and answered on one page, whatever
// it brings: the question, what is happening and the options; with a brief,
// also what happens without an answer and the evidence. Several questions
// asked together go one under the other and are sent at once. The actions stay
// at its foot.
//
// What the user asks about it never opens anything else: the talk slides over
// the question as a page of the same sheet, or stands beside it where there is
// room, and a line under the question says there is one.
//
// It knows nothing about where the question comes from:
//   data        the case as it is now (data/decision-case.js), or null once
//               the question is no longer open; `initial` is the last known
//               one, for a view that opens on a closed question
//   onAnswer    (answers, id) => Promise, one answer per question
//   onDismiss   (id) => Promise
//   onAsk       (text, id, clientId) => Promise
//   onOpenSession  () => void, or nothing where the conversation is under it
//   onOpenOrigin   (sessionId) => void: the session a raised question is for
//   onOutcome   (id) => Promise of how a closed question ended
//               (id is the version on screen, which may have been replaced)
//   onDone      ("answered" | "dismissed" | "gone") when it is finished with
//   talkAge     (iso) => how long ago, for the line about the talk
//   doneLabel   what the button says when there is nothing left to answer
//   shortcuts   the letters choose and ⌘↵ confirms (desktop)
//   covered     () => whether something over it takes the keys
//   talkFirst   opens on the talk instead of the question
//   askAt       where Ask leads when it is not here: the question its owner
//               took to the user, or null while the owner has it
// Origin — who the question was first asked of: the session's own words under
// the owner's, or why the owner's session reached the user directly.
function Origin({ origin, onOpen }) {
  const { lead, link, quote, work, sessionId } = origin;
  return (
    <aside class="dc-origin">
      <p>
        {lead}
        {link && <> <button type="button" class="dc-origin-link" onClick={() => onOpen(sessionId)}>{link}<ArrowUpRight size={13} aria-hidden="true" /></button></>}
      </p>
      {quote && <blockquote>{quote}</blockquote>}
      {work && <p class="dc-origin-work">{work}</p>}
    </aside>
  );
}

export function DecisionCase({ data, initial = data, phone = false, shortcuts = false, covered = underLayer, talkFirst = false, askAt, age, talkAge, doneLabel = "Close", onAnswer, onDismiss, onAsk, onOutcome, onOpenSession, onOpenOrigin, onDone }) {
  // What is on screen. It only follows the live case in what the user is not
  // deciding on; a changed question waits for them to ask for it.
  const [shown, setShown] = useState(initial);
  const changed = !!data && caseSignature(data) !== caseSignature(shown);
  const c = data && !changed ? data : shown;

  const several = c.questions.length > 1;

  // Written for a version this one replaced, before it was opened.
  useState(() => c.replaces.forEach((id) => moveWords(id, c.id)));
  const [choices, setChoices] = useState(() => firstChoices(c));
  const [owns, setOwns] = useState(() => ownWords(c));
  const [at, setAt] = useState(0); // the question the letters answer
  const [ask, setAskText] = useState(() => wordsOf(c.id).ask);
  const setAsk = (text) => { setAskText(text); keepDraft(c, { ask: text }); };
  const [status, setStatus] = useState("open"); // open | sending | sent | dismissing | dismissed
  const [error, setError] = useState(null); // { text, retry }
  const [asking, setAsking] = useState(talkFirst && askAt === undefined);
  const [view, setView] = useState(null);

  const root = useRef(null);
  const ownRefs = useRef([]);
  const ownRef = (i) => (ownRefs.current[i] ||= { current: null });
  const askRef = useRef(null);
  const askButton = useRef(null);
  const timer = useRef(null);
  useEffect(() => () => clearTimeout(timer.current), []);
  const surface = useRef(null);
  useEffect(() => { surface.current = root.current.closest(".dc-surface, .sheet-overlay"); }, []);
  useKeyboardBox(surface, phone);

  const settled = status === "sent" || status === "dismissed";
  const busy = status !== "open";
  const gone = !data && !busy;
  const locked = busy || gone || changed;
  const answers = c.questions.map((q, i) => answerOf(q, choices[i], owns[i]));
  const left = answers.filter((a) => !a).length;

  // How it ended, asked for when it leaves under the user.
  const [outcome, setOutcome] = useState(undefined);
  useEffect(() => {
    if (!gone) { setOutcome(undefined); return undefined; }
    let on = true;
    Promise.resolve(onOutcome?.(c.askId)).then((o) => on && setOutcome(o || null), () => on && setOutcome(null));
    return () => { on = false; };
  }, [gone, c.id]);
  // Closed under the user, what they were writing stays in sight until they
  // leave it.
  const closedCase = useRef(null);
  closedCase.current = gone && outcome && outcome.state !== "open" ? c : null;
  useEffect(() => () => { if (closedCase.current) forgetAll(closedCase.current); }, []);

  // The next question comes into sight; one already in sight does not move.
  const goTo = (i) => {
    setAt(i);
    root.current?.querySelector(`[data-question="${i}"]`)?.scrollIntoView?.({ block: "nearest", behavior: "smooth" });
  };
  const setChoice = (i, change) => {
    setChoices((all) => all.map((was, n) => (n === i ? change(c.questions[i], was) : was)));
    setError(null);
  };
  const choose = (i, option) => {
    if (locked) return;
    const q = c.questions[i];
    if (q.multiple || !choices[i].picks.includes(option)) tap("select");
    setChoice(i, (_, was) => pick(q, was, option));
    // One choice answers it; where several fit, only the user knows when.
    const next = q.multiple ? -1 : nextBlank(answers, i);
    if (next < 0) setAt(i); else goTo(next);
  };
  const chooseOwn = (i) => {
    if (locked) return;
    setChoice(i, writeOwn);
    setAt(i);
  };
  const pickOwn = (i) => {
    chooseOwn(i);
    ownRef(i).current?.focus();
  };
  const setOwn = (i, text) => {
    const next = owns.map((was, n) => (n === i ? text : was));
    keepDraft(c, { own: next });
    setOwns(next);
    chooseOwn(i);
  };

  const run = (during, after, request, failure) => {
    setError(null);
    setStatus(during);
    request().then(() => {
      forgetAll(c);
      tap("impact");
      setStatus(after);
      timer.current = setTimeout(() => onDone(after === "sent" ? "answered" : "dismissed"), SENT_MS);
    }, (e) => {
      setStatus("open");
      // Closed or replaced: what became of it takes the footer's place.
      setError(e?.status === 409 ? { text: "This question just changed." } : failure);
    });
  };
  const confirm = () => {
    if (locked) return;
    if (left) {
      if (several) goTo(answers[at] ? nextBlank(answers, at) : at);
      return;
    }
    run("sending", "sent", () => onAnswer(answers, c.askId), { text: "Couldn't send your answer. It is still here.", retry: "confirm" });
  };
  // A session stopped on its question cannot just lose it: it goes on with
  // what there is.
  const dismiss = () => {
    if (locked) return;
    if (c.async) run("dismissing", "dismissed", () => onDismiss(c.askId), { text: "Couldn't dismiss this question. Try again.", retry: "dismiss" });
    else run("dismissing", "dismissed", () => onAnswer(skipAnswers(c.questions, answers), c.askId), { text: "Couldn't skip this question. Try again.", retry: "dismiss" });
  };
  const quiet = c.async ? ["Dismiss", "Dismissing…", "Dismissed"] : ["Skip", "Skipping…", "Skipped"];

  const [updated, setUpdated] = useState([]); // by question, the options that are not what they were
  const showNew = () => {
    setUpdated(data.questions.map((q, n) => {
      const before = (shown.questions[n]?.options || []).map((o) => JSON.stringify(o));
      return q.options.map((_, i) => i).filter((i) => !before.includes(JSON.stringify(q.options[i])));
    }));
    // What was typed belongs to the decision, not to one version of it.
    moveWords(c.id, data.id);
    setShown(data);
    setChoices(firstChoices(data));
    setOwns(ownWords(data));
    setAt(0);
    setError(null);
    const page = root.current?.querySelector(".dc-scroll");
    if (page) page.scrollTop = 0;
  };
  // The conversation goes on whichever version is on screen, and stays as it
  // last was when the question closes.
  const lastLive = useRef(initial);
  if (data) lastLive.current = data;
  const live = lastLive.current;
  const { name, owner: asked } = c.asker;
  const talk = useAskTalk({ live, open: asking, onWhole: () => onOutcome?.(live.askId), draft: ask, onDraft: setAsk, onAsk: (text, clientId) => onAsk(text, c.askId, clientId) });
  const room = useTalkRoom(root, phone);
  const beside = asking && room;
  const over = asking && !room;
  // Beside the question it does not hide it, so it is there from the start.
  useLayoutEffect(() => { if (room && initial.async && initial.thread.length > 0) setAsking(true); }, [room]);
  useSheetSize(root, "data-tall", asking || talk.rows.length > 0, "height");
  useSheetSize(root, "data-wide", beside, "width");

  const startAsk = () => {
    if (askAt) { askAt(); return; }
    // In the tap itself: later, iOS does not bring the keyboard up.
    flushSync(() => setAsking(true));
    askRef.current?.focus({ preventScroll: true });
  };
  const stopAsk = () => {
    setAsking(false);
    if (!phone) setTimeout(() => askButton.current?.focus({ preventScroll: true }));
  };
  const page = useEdgeSwipeBack({ onBack: stopAsk, parentRef: root, ignore: ".dc-strip" });
  const chooseFromTalk = (i) => {
    // Touching the one already chosen is going back to it.
    if (!choices[0].picks.includes(i)) choose(0, i);
    page.back();
    requestAnimationFrame(() => root.current?.querySelectorAll(".dc-option")[i]?.scrollIntoView?.({ block: "nearest" }));
  };

  // Whether the user is in the talk beside the question: the last thing they
  // touched or focused. There, no key answers it.
  const inTalk = useRef(false);
  const track = (e) => { inTalk.current = !!e.target?.closest?.(".dc-panel"); };

  const keys = useRef({});
  keys.current = { confirm, choose, pickOwn, covered: () => over || (beside && inTalk.current) || covered(), at, options: c.questions[at]?.options.length || 0 };
  useEffect(() => {
    if (!shortcuts) return undefined;
    const onKey = (e) => {
      const k = keys.current;
      if (e.defaultPrevented || e.isComposing || k.covered()) return;
      if (e.key === "Enter" && (e.metaKey || e.ctrlKey || e.altKey)) { e.preventDefault(); k.confirm(); return; }
      if (typing(e.target) || e.metaKey || e.ctrlKey || e.altKey || e.key.length !== 1) return;
      const i = LETTERS.indexOf(e.key.toUpperCase());
      if (i < 0 || i > k.options) return;
      e.preventDefault();
      if (i === k.options) k.pickOwn(k.at);
      else k.choose(k.at, i);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [shortcuts]);

  // Escape takes one step back: from the talk to the question. On the window,
  // before whatever holds the question reads it as leaving.
  const escape = useRef(null);
  escape.current = (e) => {
    if (e.key !== "Escape" || e.defaultPrevented || covered()) return;
    if (beside && !inTalk.current) return;
    e.preventDefault();
    e.stopPropagation();
    if (over) page.back(); else stopAsk();
  };
  useEffect(() => {
    if (!asking) return undefined;
    const onKey = (e) => escape.current(e);
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [asking]);

  const origin = useCallback((i) => root.current?.querySelector(`[data-shot="${i}"] img`), []);
  const closeView = useCallback(() => setView(null), []);
  // A tap that began on a field can end on the foot, lifted there meanwhile by
  // the keyboard: only one that began here presses a button. The keyboard and
  // assistive technology click with no pointer (detail 0).
  const pressed = useRef(false);
  const ownPress = (e) => {
    const own = pressed.current;
    pressed.current = false;
    if (e.detail && !own) { e.preventDefault(); e.stopPropagation(); }
  };

  const answerPart = (q, i) => (
    <>
      {q.summary && <p class="dc-summary">{keepUnits(q.summary)}</p>}
      <CaseOptions
        q={q} updated={updated[i]} choice={gone || changed ? NO_CHOICE : choices[i]} own={owns[i]} ownRef={ownRef(i)} disabled={locked}
        onPick={(option) => choose(i, option)} onPickOwn={() => pickOwn(i)} onOwnFocus={() => setAt(i)} onOwn={(text) => setOwn(i, text)} onVoiceError={(text) => setError({ text })}
      />
    </>
  );

  const rows = <TalkRows talk={talk} owner={asked} name={name} closed={gone || changed} onRewrite={() => askRef.current?.focus()} />;
  const dock = (
    <div class="dc-dock">
      {gone || changed ? (
        <>
          {ask && <p class="dc-kept">{ask}</p>}
          <p class="dc-foot-note" role="status">{gone ? "This question is closed." : "This question changed."}</p>
          {over && <button type="button" class="dc-btn" onClick={() => { if (changed && !gone) showNew(); page.back(); }}>{gone ? "Back to the question" : "Show the new version"}</button>}
        </>
      ) : (
        <AskField talk={talk} draft={ask} onDraft={setAsk} fieldRef={askRef} name={name} enterSends={!phone} onSent={() => { if (phone) askRef.current?.blur(); }} />
      )}
    </div>
  );
  const strip = !several && !locked && c.questions[0].options.length > 0;

  return (
    <>
    <article class={`dc${phone ? " is-phone" : ""}${beside ? " is-talking" : ""}`} ref={root} data-case={c.id} aria-busy={busy} inert={over || undefined} onPointerDownCapture={track} onFocusCapture={track}>
      <div class="dc-scroll">
        <div class={`dc-col${gone || (changed && !busy) ? " is-stale" : ""}`}>
          <h1 class={`dc-question${!several && c.questions[0].question.length > LONG ? " is-long" : ""}`}>{several ? `${c.questions.length} questions` : keepUnits(c.questions[0].question)}</h1>
          <div class="dc-meta">
            {c.stopped && !gone && <span class="dc-stopped">Stopped until you answer</span>}
            {onOpenSession && (
              <button type="button" class="dc-session" onClick={onOpenSession} aria-label={`Open the conversation ${c.session}`}>
                <span>{c.session === c.project ? "Open conversation" : c.session}</span><ArrowUpRight size={14} aria-hidden="true" />
              </button>
            )}
            {age && <span>{age}</span>}
            {c.onlyYou && <span>Only you can answer</span>}
          </div>
          {!beside && <AskedLine talk={talk} owner={asked} name={name} age={talkAge} onOpen={() => setAsking(true)} />}
          {c.origin && <Origin origin={c.origin} onOpen={onOpenOrigin} />}
          {c.call && <div class="dc-call"><QuestionCall item={c.call} /><StopQuestionCall item={c.call} /></div>}
          {several ? c.questions.map((q, i) => (
            <section key={i} class={`dc-part${shortcuts && i !== at ? " is-aside" : ""}`} data-question={i}>
              <h2>{keepUnits(q.question)}</h2>
              {answerPart(q, i)}
            </section>
          )) : answerPart(c.questions[0], 0)}

          {c.ifNoAnswer && (
            <div class="dc-otherwise">
              <h2>If you don't answer</h2>
              <p>{keepUnits(c.ifNoAnswer)}</p>
            </div>
          )}

          <CaseEvidence facts={c.facts} attachments={c.attachments} onView={(attachment, index) => setView({ attachment, index })} />

        </div>
      </div>

      <footer class="dc-foot" onPointerDown={() => { pressed.current = true; }} onPointerCancel={() => { pressed.current = false; }} onClickCapture={ownPress}>
        <div class="dc-foot-in">
          {gone && (
            <>
              <p class="dc-foot-note" role="status">{outcome === undefined ? "This question is closed." : keepUnits(closedText(outcome, c.project))}</p>
              {ask && !beside && <button type="button" class="dc-btn is-ask has-draft" onClick={() => setAsking(true)} aria-label="See what you were asking: not sent">
                <MessageCircle size={phone ? 18 : 16} aria-hidden="true" /><span class="dc-ask-word">Draft</span>
              </button>}
              <button type="button" class="dc-btn is-primary" onClick={() => onDone("gone")}>{doneLabel}</button>
            </>
          )}
          {!gone && changed && !busy && (
            <>
              <p class="dc-foot-note" role="status">This question changed while you were reading.</p>
              <button type="button" class="dc-btn is-primary" onClick={showNew}>Show the new version</button>
            </>
          )}
          {!gone && (!changed || busy) && (
            <>
              {error && <p class="dc-error" role="alert">{error.text}</p>}
              <button type="button" class="dc-btn is-quiet" disabled={busy} onClick={dismiss}>
                {quiet[status === "dismissing" ? 1 : status === "dismissed" ? 2 : 0]}
              </button>
              {c.async && askAt !== null && !beside && <button type="button" class={`dc-btn is-ask${ask ? " has-draft" : ""}`} ref={askButton} disabled={busy} onClick={startAsk} aria-label={ask ? "Ask about this: not sent yet" : "Ask about this"} title={phone ? undefined : "Ask about this"}>
                <MessageCircle size={phone ? 18 : 16} aria-hidden="true" /><span class="dc-ask-word">{ask ? "Draft" : "Ask"}</span>
              </button>}
              <button type="button" class={`dc-btn is-confirm${left && several ? "" : " is-primary"}${settled ? " is-settled" : ""}`} disabled={(!!left && !several && !busy) || status === "dismissing" || status === "dismissed"} aria-disabled={busy} aria-label={left && several && !busy ? `${left} left to answer, go to the next one` : undefined} onClick={confirm}>
                {status === "sending" && <><Loader2 size={16} class="spin" aria-hidden="true" />Sending…</>}
                {status === "sent" && <><Check size={18} class="dc-sent-ico" aria-hidden="true" />Sent</>}
                {status !== "sending" && status !== "sent" && (
                  left ? (several ? `${left} left` : missingText(c.questions, choices[0]))
                    : <>{error?.retry === "confirm" ? "Try again" : confirmText(c.questions, choices, owns)}{!phone && <Keycap>{MOD_ENTER}</Keycap>}</>
                )}
              </button>
            </>
          )}
        </div>
      </footer>

      {beside && (
        <section class="dc-panel" aria-label={`Ask ${name}`}>
          <header class="dc-panel-head">
            <h2>Ask {name}</h2>
            <button type="button" onClick={stopAsk} aria-label="Hide what you talked about"><ChevronRight size={18} aria-hidden="true" /></button>
          </header>
          {rows}
          {dock}
        </section>
      )}
      <CaseViewer view={view} origin={origin} onIndex={(index) => setView((v) => v && { ...v, index })} onClose={closeView} />
    </article>
    {over && (
      <section class={`dc-talkpage${phone ? " is-phone" : ""}${page.dragging ? " is-swiping" : ""}`} aria-label={`Ask ${name}`} ref={page.screenRef} {...(phone ? page.swipeBind : null)}>
        <header class="dc-head">
          <button type="button" class="zi-back" onClick={page.back} aria-label="Back to the question"><BackIcon /></button>
          <span class="dc-head-t"><span>Ask {name}</span></span>
        </header>
        <button type="button" class="dc-about" onClick={page.back} aria-label="Back to the question">
          <span>{several ? `${c.questions.length} questions` : keepUnits(c.questions[0].question)}</span>
        </button>
        {strip && <OptionStrip q={c.questions[0]} choice={choices[0]} onPick={chooseFromTalk} />}
        {rows}
        {dock}
      </section>
    )}
    </>
  );
}
