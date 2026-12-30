import { ChatBoundary } from "../../components/ChatBoundary/ChatBoundary.jsx";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { AlertTriangle, ClockAlert, Clock3, Inbox, LoaderCircle, Lock, MessageCircleQuestionMark, Square } from "lucide-preact";
import { activityPhase, activityText, backgroundSummarizing, formatElapsed } from "../../data/util/activity.js";
import { StateDot } from "../../primitives/StateDot/StateDot.jsx";
import { LinkLine } from "../../components/LinkLine/LinkLine.jsx";
import { PendingReports } from "../../components/Owners/PendingReports.jsx";
import { LiveSentence } from "./LiveSentence.jsx";
import { waitsOnYou } from "../../data/owners-model.js";
import { ProviderWaitInfo } from './ProviderWaitInfo.jsx';
import { MobileSheet } from "../mobile/MobileSheet/MobileSheet.jsx";
import { TasksGlyph } from "../../components/Tasks/TasksGlyph.jsx";
import { askRead, talkOf } from "../../data/ask-read.js";
import { openForYouView, openQuestion, openQuestionOf } from "../../data/for-you.js";
import { openTaskSession } from "../../components/Tasks/parts.jsx";
import { pinsSpoken, pinsTally, questionLine } from "../../data/session-pins.js";
import { useStore } from "../../hooks/useStore.js";
import { tasksSlice } from "../../data/tasks.js";
import { usePresence } from "../../hooks/usePresence.js";
import { MOTION } from "../../hooks/motion.js";
import { FoldedRows, HeldRow, PinGroup, RequestNote, RequestRow, ScheduledRow, WaitingRow } from "./PinRows.jsx";
import { useQuestionNotice } from "./useQuestionNotice.js";
import { useNextQuestion } from "./useNextQuestion.js";
import { dropNextQuestion, holdNextQuestion } from "../../data/next-question.js";
import "./LiveBar.css";

// LiveBar — ONE bar of live work above the composer. Markup and CSS are the
// catalogue's (catalog/zones-lab.jsx `LiveZone`, zones-lab.css the `.zl-live*`
// block), MOVED here rather than imitated: the classes travelled with the
// rules, so the strip IS the accepted design instead of a translation of it.
// The catalogue imports this component now, which is what makes one definition
// rather than two.
//
// It is the merge of what used to be two stacked things fighting for the same
// slot (NowLine, the foreground activity phrase; LiveDock, the permanent home
// of async work). They said two verbs at once and pushed the transcript twice;
// now there is a single row with two fixed slots:
//
//   [ turn state / foreground sentence ............. ] [ tally ]
//
// The SENTENCE belongs to the foreground run whenever there is one. When the
// turn has ended, its own still line occupies that slot; background work never
// borrows it or rotates through it.
//
// The TALLY only exists while something async is alive, and it is the door to
// the panel. It speaks the owner row's state language
// (decisions/lenguaje-de-estado.md): the number and nothing else, never one
// mark per item, and the whole chip amber when something waits on you. Only a
// child session can wait -- a subagent or a command carries no such state. The
// panel holds one row per live thing (sessions, subagents, commands), grouped
// by kind, opening UPWARD so the bar stays where it was. Opening a row goes to its
// screen (a subagent's conversation, a background bash's output).
//
// What is NOT the catalogue's is everything the prototype never had, grafted
// on top: the real elapsed clock (origin = server-stamped runStartedAtMs),
// liveTrayAgents() for the background, `open`/`onToggle` so the caller persists
// the panel per session (session.dockOpen), `forceCompact` collapsing the panel
// while the mobile keyboard is up WITHOUT touching that stored preference, and
// the house rule that a missing datum hides its segment rather than drawing a
// zero.
//
// What the old now-line taught, kept verbatim: the bar is flex:none, so its
// presence PUSHES the transcript up instead of overlaying the composer; it is
// absent in repose (returns null); and while the run is parked on you it goes
// amber WITHOUT motion — animating something that is not moving would lie.
//
// WHAT THE CONVERSATION HOLDS FOR THE USER lives here too (`pins`,
// data/session-pins.js): an open question that does not block, the requests
// it made and what is scheduled into it. They used to be blocks stacked over
// this bar; the owner asked for them inside the tally (22/12), because he does
// not always want to answer yet. Folded, the tally counts them: amber for what
// waits on you, grey for the time to the next run. Unfolded, they are the
// first groups. A question that just arrived says its text once in the
// sentence's place (useQuestionNotice), so nothing moves, and then folds into
// its count. Blocking questions, permissions and passwords keep their cards.
//
// STOP lives here, not in the composer. This row is the one that says the
// agent is working, so "stop it" is its verb; the composer holds what the
// owner is about to say. It used to sit in the composer next to the mic,
// where two red squares side by side meant opposite things. `onStop` is
// passed only by hosts that have a run to stop; the button exists only while
// the FOREGROUND sentence is the agent's own -- a background-only bar has
// nothing to stop from here. Two steps, like the subagent head's Stop: the
// first tap asks, the second stops, and it disarms on its own.
//
// A pending ask_user or permission approval can be stopped: the run ends
// without a model call and the pending tool gets a stopped result.

// foregroundLine decides WHAT the foreground says: the phrase, whether the run
// is parked on the user, and the elapsed counter (empty unless the agent is
// actually running). Pure, so the decision is testable without a DOM.
export function foregroundLine(session, nowMs) {
  const phase = activityPhase(session);
  if (!phase) return null;

  // liveLabel is the catalogue adapter's fixture phrase. Production never sets
  // it: activityText is the single source the TUI and this bar share.
  const text = session.liveLabel || activityText(session);
  if (!text) return null;

  const waiting = phase === "waiting" || phase === 'provider_wait' || phase === 'awaiting_provider';
  // Elapsed only for the running phases; waiting parks the run, so no
  // elapsed-as-work counter (mirrors the app's timerless "Waiting for you").
  const runStartedAtMs = session.runStartedAtMs || 0;
  const showTimer = !waiting && runStartedAtMs > 0 && (phase === "thinking" || phase === "working");
  const elapsed = showTimer ? formatElapsed(Math.max(0, nowMs - runStartedAtMs)) : "";

  return { text, waiting, elapsed, phase };
}

const SUMMARIZING_TEXT = "Summarizing context…";

// liveBarModel decides the WHOLE bar: the foreground run owns its sentence.
// With no foreground, the line names the ended turn; background work is only
// ever represented by the tally and its panel. `tally.waiting` is what turns
// the chip amber. Null means repose — no bar, the
// transcript reclaims the space.
//
// `link` is the connection while it is gone (data/connection.js): it takes the
// sentence, since what the agent does now is not known.
export function liveBarModel(session, agents, nowMs, pins = null, link = null) {
  const list = Array.isArray(agents) ? agents : [];
  const fg = foregroundLine(session, nowMs);

  // A background summary is secondary: it never replaces what the agent is
  // doing. The hard wait (context_wait) and a manual compaction already say it
  // as the primary line, so no second row repeats it.
  const summarizing = backgroundSummarizing(session);
  const secondary = fg && summarizing && fg.phase !== "compacting" ? SUMMARIZING_TEXT : null;

  let sentence = null;
  if (link) {
    sentence = { kind: "link", waiting: false, elapsed: "" };
  } else if (fg) {
    sentence = { kind: "foreground", text: fg.text, waiting: fg.waiting, elapsed: fg.elapsed, phase: fg.phase };
  } else if (summarizing) {
    // Idle with a summary in flight: not a run (no timer, composer untouched),
    // but it is live work the owner can stop.
    sentence = { kind: "summary", text: SUMMARIZING_TEXT, waiting: false, elapsed: "", phase: "working" };
  } else if (session?.pendingReports?.count > 0) {
    sentence = { kind: "reports" };
  } else if (list.length || pins) {
    // A conversation that only has something scheduled may never have run.
    const ran = list.length > 0 || session?.messages?.length > 0;
    sentence = { kind: ran ? "ended" : "quiet", waiting: false, elapsed: "" };
  }
  if (!sentence) return null;

  // A session with an error is said apart: it asks nothing, so it is not in
  // For you's number either.
  const stopped = list.filter((a) => a.kind === "session" && a.state === "error").length;
  const tally = list.length || pins
    ? {
      count: list.length - stopped,
      stopped,
      waiting: list.some((a) => a.kind === "session" && a.state !== "error" && waitsOnYou(a.state)),
      ...(pins ? { pins: pinsTally(pins, nowMs) } : {}),
    }
    : null;
  return { sentence, tally, secondary: link ? null : secondary };
}

export function panelHasOverflow({ scrollHeight, clientHeight }) {
  return scrollHeight > clientHeight;
}

export function canStopForeground(session, sentence) {
  if (sentence?.kind === "summary") return true;
  return sentence?.kind === "foreground"
    && (!sentence.waiting || sentence.phase === 'provider_wait' || sentence.phase === 'awaiting_provider' || session?.state === "permission");
}

const NOTHING = [];

function StopButton({ onStop, sentence }) {
  const [stopArmed, setStopArmed] = useState(false);
  useEffect(() => {
    if (!stopArmed) return undefined;
    const t = setTimeout(() => setStopArmed(false), 2000);
    return () => clearTimeout(t);
  }, [stopArmed]);

  const stop = () => {
    if (!stopArmed) { setStopArmed(true); return; }
    setStopArmed(false);
    onStop();
  };

  return (
    <button
      type="button"
      class={`zl-live-stop${stopArmed ? " is-armed" : ""}`}
      onClick={stop}
      aria-label={stopArmed ? "Confirm stop" : sentence.kind === "summary" ? "Stop summarizing" : "Stop the run"}
      title={stopArmed ? "Tap again to stop" : sentence.kind === "summary" ? "Stop — cancels the summary" : "Stop — ends the run (Esc in the composer)"}
    >
      <Square size={11} fill="currentColor" aria-hidden="true" />
      <span class={stopArmed ? undefined : "zl-live-stop-t"}>{stopArmed ? "sure?" : "Stop"}</span>
    </button>
  );
}

function StopFallback({ session, onStop, link }) {
  if (!onStop || link) return null;
  // Derive eligibility without reading the activity label or messages.
  const phase = activityPhase(session);
  const sentence = phase ? { kind: "foreground", phase, waiting: phase === "waiting" }
    : backgroundSummarizing(session) ? { kind: "summary" } : null;
  if (!canStopForeground(session, sentence)) return null;
  return <div class="zl-live"><div class="zl-live-bar"><StopButton sentence={sentence} onStop={onStop} /></div></div>;
}

export function LiveBar(props) {
  return <ChatBoundary sessionId={props.session?.id} kind="ledger" phase={props.session?.state} fallback={<StopFallback {...props} />}><LiveContent {...props} /></ChatBoundary>;
}

function LiveContent({
  session,
  agents = [],
  nowMs: nowMsProp,
  open: openProp,
  onToggle,
  onOpen,
  onStop,
  dense = false,
  forceCompact = false,
  pins = null,
  link = null,
  phone = false,
  onOpenTask,
}) {
  const waits = pins?.waiting || NOTHING;
  // A session stopped for the user is listed by what it asks, not twice.
  const list = (Array.isArray(agents) ? agents : []).filter((a) => !waitsOnYou(a.state) || !waits.some((it) => it.session_id === a.id));
  const ask = pins?.ask || null;
  const listed = list.length + waits.length + (pins?.held ? 1 : 0) + (pins ? pins.requests.length + pins.late.length + pins.upcoming.length : 0);
  const panelRows = list.map((agent) => `${agent.kind}:${agent.id}`).join(",") + `|${listed}`;
  const fgActive = activityPhase(session) !== null;
  // With nothing running, only the minutes to the next run move.
  const alive = fgActive || list.length > 0 || backgroundSummarizing(session);
  const tick = alive ? 1000 : pins?.upcoming.length > 0 ? 15000 : 0;

  // Own clock, used only when the caller does not supply one (ConversationScreen
  // already runs a one-second tick). Hooks run unconditionally; the interval is
  // what we skip.
  const driven = nowMsProp != null;
  const [ownNowMs, setOwnNowMs] = useState(() => Date.now());
  useEffect(() => {
    if (driven || !tick) return;
    setOwnNowMs(Date.now());
    const t = setInterval(() => setOwnNowMs(Date.now()), tick);
    return () => clearInterval(t);
  }, [driven, tick]);
  // The timer ORIGIN is always the server-stamped runStartedAtMs; the clock only
  // supplies "now".
  const nowMs = driven ? nowMsProp : ownNowMs;

  const [localExpanded, setLocalExpanded] = useState(false);
  const [forceCompactOverride, setForceCompactOverride] = useState(false);
  const panelRef = useRef(null);
  const panelId = `live-panel-${session?.id || "0"}`;
  const [panelOverflows, setPanelOverflows] = useState(false);
  // The request whose note is open in the phone's sheet.
  const [completing, setCompleting] = useState(null);
  const completingRef = useRef(null);
  completingRef.current = completing;
  useEffect(() => { setCompleting(null); }, [session?.id]);
  const controlled = onToggle != null;
  const expanded = controlled ? !!openProp : localExpanded;
  const setExpanded = (next) => {
    if (controlled) onToggle(typeof next === "function" ? next(expanded) : next);
    else setLocalExpanded(next);
  };
  // The keyboard state is inferred from the viewport and can briefly be stale
  // on iOS. A deliberate tap on this primary navigation control wins over that
  // heuristic, rather than leaving live work inaccessible until a reload.
  // The keyboard of a sheet the panel opened is not a reason to fold it either.
  const inSheet = phone && !!completing;
  const openPanel = expanded && listed > 0 && (!forceCompact || forceCompactOverride || inSheet);
  const keyboardUp = useRef(false);
  keyboardUp.current = forceCompact;

  // The lower wash is a claim that rows are clipped. Measure the mounted panel
  // before paint so that claim is never shown for a list that fits. Its row
  // identity changes whenever background work starts or finishes, keeping it
  // current without a persistent observer.
  useLayoutEffect(() => {
    const panel = panelRef.current;
    const measure = () => {
      const next = !!panel && panelHasOverflow(panel);
      setPanelOverflows((current) => current === next ? current : next);
    };
    measure();
    // A row can grow by itself (a note, "N more", a long answer).
    if (!panel || !pins || typeof ResizeObserver === "undefined") return undefined;
    const observer = new ResizeObserver(measure);
    for (const group of panel.children) observer.observe(group);
    return () => observer.disconnect();
  }, [openPanel, panelRows, dense]);

  useEffect(() => {
    if (!forceCompact) setForceCompactOverride(false);
  }, [forceCompact]);

  // The sheet still shows its task while it leaves.
  const noteTask = useRef(null);
  if (completing) noteTask.current = completing;
  const heldTitle = useStore((s) => tasksSlice(s).details[noteTask.current?.id]?.title);

  // In repose the bar is there only to say what waits next. The line goes by
  // itself, maybe under the eyes of someone reading the end of the thread, so
  // its row stays, empty, until the bar has something of its own to say.
  const next = useNextQuestion(session?.id);
  const offered = usePresence(!!next, MOTION.exitBase);
  const lastNext = useRef(null);
  if (next) lastNext.current = next;
  const own = liveBarModel(session, list, nowMs, pins, link);
  const rowOf = useRef(null);
  if (offered.mounted) rowOf.current = session?.id;
  else if (own || rowOf.current !== session?.id) rowOf.current = null;
  const model = own || (rowOf.current ? { sentence: { kind: "quiet" }, tally: null, secondary: null } : null);

  // Unfolding stays as the user left it, with one exception: once the last
  // thing held for him is gone there is no panel to see, and the next question
  // must not arrive unfolded over the conversation.
  const heldOnly = useRef(false);
  useEffect(() => {
    if (listed > 0) heldOnly.current = list.length === 0;
    else if (heldOnly.current && expanded) setExpanded(false);
  }, [listed, list.length, expanded]);

  // An answer to what the user asked is announced once, as a question is. Not
  // while a question is open over this: the answer is read there.
  const read = useStore(askRead);
  const reading = useStore((s) => !!openQuestionOf(s));
  const answered = waits.find((it) => talkOf(it, read) === "new") || null;
  const reply = answered?.thread[answered.thread.length - 1];
  const saying = answered || ask;
  const notice = useQuestionNotice({ sessionId: session?.id, askId: reply ? `${answered.id}#${reply.id}` : ask?.id, listed: openPanel || reading, busy: offered.mounted });
  // What it said stays in it while it leaves: by then it may have been read.
  const said = useRef(null);
  if (notice.on) said.current = { item: saying, reply: !!reply };
  const line = said.current;
  const noticed = usePresence(notice.on, MOTION.exitBase);

  if (!model) return null;

  const canStop = !!onStop && canStopForeground(session, model.sentence);
  // While the keyboard normally keeps the panel shut, an explicit tap is still
  // an unambiguous request to inspect the live work. This also provides a safe
  // escape hatch when Safari has not yet reported the keyboard closing.
  const toggle = () => {
    if (forceCompact && !openPanel) {
      // `expanded` may already be true behind the compact presentation. Make
      // the first tap reveal it rather than toggling that hidden preference off
      // and making the user tap a second time.
      setForceCompactOverride(true);
      setExpanded(true);
      return;
    }
    setExpanded((v) => !v);
  };

  // A question is read and answered over the conversation, which stays put.
  const answer = (item = ask, talk = false) => {
    notice.end();
    if (item.kind === "question" && item.async) openQuestion(item.id, session.id, { talk });
    else if (item.session_id === session.id) setExpanded(false); // its card is right here
    else openTaskSession(item.session_id);
  };

  // The keyboard leaves after a sheet; the panel must not blink meanwhile.
  // Read now: Done closes once the server answers, with the keyboard perhaps
  // already gone, and an override left behind would outlive it.
  const keepPanel = () => { if (keyboardUp.current) setForceCompactOverride(true); };
  // Of ONE request: a slow answer finds another one's note open, or none.
  const closeNote = (task) => {
    if (!task || completingRef.current?.id !== task.id) return;
    keepPanel();
    setCompleting(null);
  };
  const note = noteTask.current;
  const { sentence, tally, secondary } = model;
  const sessions = list.filter((a) => a.kind === "session");
  const subs = list.filter((a) => a.kind === "subagent");
  const bashes = list.filter((a) => a.kind === "bash");
  const waiting = sentence.waiting;
  const summary = backgroundSummary(list);
  const held = tally?.pins;
  const asked = waits.length + (pins ? pins.requests.length : 0);
  // The phone says the chip in words while they fit: at rest, with two things
  // or fewer in it. With three, a running sentence needs Stop's word too.
  const things = held ? [held.waiting, held.late, held.held, held.requests, held.next, tally.stopped, tally.count].filter(Boolean).length : 0;
  const crowded = things > 2;
  const roomy = things > 0 && !crowded && (sentence.kind === "ended" || sentence.kind === "quiet");
  const spoken = [...pinsSpoken(held), tally?.stopped > 0 && `${tally.stopped} stopped with an error`, tally?.count > 0 && `${tally.count} in the background`, tally?.waiting && "something waits on you"].filter(Boolean).join(", ");

  return (
    <div class={`zl-live${dense ? " is-dense" : ""}${openPanel ? " is-open" : ""}${sentence.kind === "ended" ? " is-ended" : ""}${held ? " has-pins" : ""}${crowded ? " is-crowded" : ""}${things > 5 ? " is-packed" : ""}${roomy ? " is-roomy" : ""}${!link && (notice.on || next) ? " is-announcing" : ""}${link ? " is-link" : ""}`}>
      {openPanel && (
        <div
          ref={panelRef}
          id={panelId}
          class={`zl-live-panel${panelOverflows ? " has-overflow" : ""}`}
          role="region"
          aria-label={pins ? "Asked of you, scheduled and in the background" : "Live in the background"}
        >
          {asked > 0 && (
            <PinGroup title="Asked of you" n={asked}>
              {waits.map((it) => <WaitingRow key={`${it.session_id}/${it.id}`} item={it} onAnswer={() => answer(it)} />)}
              <FoldedRows rows={pins.requests} row={(t) => <RequestRow key={t.id} task={t} onDone={phone ? setCompleting : undefined} onOpenTask={onOpenTask} />} />
            </PinGroup>
          )}
          {pins?.late.length > 0 && (
            <PinGroup title="Late runs" n={pins.late.length}>
              {pins.late.map((t) => <ScheduledRow key={t.id} t={t} now={nowMs} late onOpenTask={onOpenTask} />)}
            </PinGroup>
          )}
          {pins?.held && (
            <PinGroup title={`With ${pins.held.with_owner}`} n={1}>
              <HeldRow ask={pins.held} onAnswer={() => openQuestion(pins.held.id, session.id)} />
            </PinGroup>
          )}
          {pins?.upcoming.length > 0 && (
            <PinGroup title="Scheduled" n={pins.upcoming.length}>
              <FoldedRows rows={pins.upcoming} row={(t) => <ScheduledRow key={t.id} t={t} now={nowMs} onOpenTask={onOpenTask} />} />
            </PinGroup>
          )}
          {[["Sessions", sessions], ["Subagents", subs], ["Commands", bashes]].map(([title, items]) => items.length > 0 && (
            <div class="zl-live-grp" key={title}>
              <div class="zl-group">
                <span>{title}</span>
                <span class="zl-group-n zl-data">{items.length}</span>
              </div>
              {items.map((a) => <LiveRow key={a.id} agent={a} onOpen={onOpen} />)}
            </div>
          ))}
        </div>
      )}

      <div class="zl-live-bar">
        <div class={`zl-live-slot${!link && (notice.on || next) ? " is-noticing" : ""}`}>
          {sentence.kind === "link" ? <LinkLine link={link} /> : sentence.kind === "foreground" || sentence.kind === "summary" ? (
            <div class={`zl-live-now${waiting ? " is-waiting" : ""}`} role="status" aria-live="polite">
              <span class={`zl-live-dot is-${sentence.phase || "working"}`} aria-hidden="true" />
              {/* LiveSentence owns the shimmer and the cross-fade: it keeps the
                  outgoing words on screen while the new ones arrive, which is
                  what makes the change visible at all. Shimmering only while
                  something runs -- never on "Waiting for you". */}
              <LiveSentence
                class="zl-live-txt"
                text={sentence.text}
                shimmer={!waiting && sentence.phase !== "waiting"}
              />
              {!!sentence.elapsed && <span class="zl-live-el zl-data">{sentence.elapsed}</span>}
            </div>
          ) : sentence.kind === "reports" ? (
            <div class="zl-live-now">
              <PendingReports batch={session.pendingReports} chat />
            </div>
          ) : sentence.kind === "quiet" ? null : (
            <div class="zl-live-now is-ended" role="status" aria-live="polite">
              <span class="zl-live-ended-mark" aria-hidden="true" />
              <span class="zl-live-ended-title">Turn ended</span>
              <span class={`zl-live-ended-summary${openPanel ? " is-silent" : ""}`} aria-hidden={openPanel}>
                {summary}
              </span>
            </div>
          )}
          {!link && noticed.mounted && line && (
            <button
              type="button"
              class={`zl-live-notice${noticed.leaving ? " is-leaving" : ""}${line.reply ? " is-answer" : ""}`}
              onClick={() => answer(line.item, line.reply)}
              onPointerEnter={() => notice.hold(true)}
              onPointerLeave={() => notice.hold(false)}
              onFocus={() => notice.hold(true)}
              onBlur={() => notice.hold(false)}
              aria-label={`${line.reply ? "Read the answer about" : "Answer"}: ${line.item.questions[0].question}`}
            >
              {line.reply ? <i class="ask-dot" aria-hidden="true" /> : <MessageCircleQuestionMark size={14} aria-hidden="true" />}
              <span class="zl-live-notice-t">{line.reply ? "Answered: " : ""}{questionLine(line.item.questions[0].question)}</span>
            </button>
          )}
          {!link && offered.mounted && (
            <NextQuestion
              next={lastNext.current} leaving={offered.leaving}
              onAll={() => { dropNextQuestion(); openForYouView(); }}
              onNext={() => { dropNextQuestion(); openQuestion(lastNext.current.key, session.id); }}
            />
          )}
        </div>
        <span class="zl-live-sr" role="status">{next ? `${next.n} more waiting` : notice.said && saying ? `${reply ? "New answer about" : "New question"}: ${saying.questions[0].question}` : null}</span>

        {tally && (
          <button
            type="button"
            class={`zl-live-tally${tally.waiting || tally.stopped > 0 || held?.waiting || held?.late ? " is-waiting" : ""}`}
            onClick={toggle}
            aria-expanded={openPanel}
            aria-controls={openPanel ? panelId : undefined}
            aria-label={`${answered ? "New answer, " : ""}${spoken}${openPanel ? ", collapse" : ", expand"}`}
          >
            {answered && !openPanel && <i class="ask-dot" aria-hidden="true" />}
            <span class="zl-live-segs">
              {held?.waiting && (
                <span class="zl-live-seg is-wait">
                  <MessageCircleQuestionMark size={14} aria-hidden="true" />
                  <span class="zl-data">{held.waiting.n}</span>
                  <span class="zl-live-word">{held.waiting.word}</span>
                </span>
              )}
              {held?.late && (
                <span class="zl-live-seg is-wait">
                  <ClockAlert size={13} aria-hidden="true" />
                  <span class="zl-data">{held.late.n}</span>
                  <span class="zl-live-word is-extra">{held.late.word}</span>
                </span>
              )}
              {tally.stopped > 0 && (
                <span class="zl-live-seg is-wait">
                  <AlertTriangle size={13} aria-hidden="true" />
                  <span class="zl-data">{tally.stopped}</span>
                  <span class="zl-live-word is-extra">stopped</span>
                </span>
              )}
              {held?.held && (
                <span class="zl-live-seg">
                  <MessageCircleQuestionMark size={14} aria-hidden="true" />
                  <span class="zl-live-word">with {held.held.owner}</span>
                </span>
              )}
              {held?.requests && (
                <span class="zl-live-seg">
                  <TasksGlyph />
                  <span class="zl-data">{held.requests.n}</span>
                  <span class="zl-live-word is-extra">{held.requests.word}</span>
                </span>
              )}
              {held?.next && (
                <span class="zl-live-seg is-next">
                  <Clock3 size={13} aria-hidden="true" />
                  <span class="zl-data zl-live-until">{held.next.short}</span>
                  <span class="zl-live-word is-extra">{held.next.long}</span>
                </span>
              )}
              {tally.count > 0 && (
                <span class={`zl-live-n zl-data${tally.waiting ? "" : " is-quiet"}`}>
                  {/* Alone, the number is the bar's; beside others it says which. */}
                  {held && <LoaderCircle size={12} aria-hidden="true" />}
                  {tally.count}
                </span>
              )}
            </span>
            <ChevIcon up={!openPanel} />
          </button>
        )}

        {canStop && <StopButton onStop={onStop} sentence={sentence} />}
      </div>

      {phone && (
        <MobileSheet open={!!completing} onClose={() => closeNote(completing)} title={heldTitle || note?.title} aboveKeyboard>
          <RequestNote key={note?.id} task={note} phone onClose={() => closeNote(note)} />
        </MobileSheet>
      )}

      {/* An idle compaction keeps its Stop control; the incoming batch is
          still due, so it gets the same secondary slot as other side work. */}
      {sentence.kind === "summary" && session.pendingReports?.count > 0 && (
        <div class="zl-live-sub">
          <PendingReports batch={session.pendingReports} chat />
        </div>
      )}
      <ProviderWaitInfo execution={session?.providerExecution} />
      {secondary && (
        <div class="zl-live-sub" role="status" aria-live="polite">
          <span class="zl-live-dot is-summary" aria-hidden="true" />
          <span class="zl-live-sub-txt">{secondary}</span>
        </div>
      )}
    </div>
  );
}

// NextQuestion — what else waits, said in the sentence's place on the way back
// from an answer. It reads and is tapped from its left end: Stop or the tally
// can come in on the right without taking a tap meant for it.
function NextQuestion({ next, leaving, onAll, onNext }) {
  return (
    <div
      class={`zl-live-next${leaving ? " is-leaving" : ""}${next.key ? "" : " is-alone"}`}
      onPointerEnter={() => holdNextQuestion(true)}
      onPointerLeave={() => holdNextQuestion(false)}
      onFocusIn={() => holdNextQuestion(true)}
      onFocusOut={() => holdNextQuestion(false)}
    >
      <button type="button" class="zl-live-next-all" onClick={onAll} title="See all in For you" aria-label={`${next.n} more waiting. See all in For you`}>
        <Inbox size={14} aria-hidden="true" />
        <span class="zl-live-next-n">{next.n}</span>
        <span class="zl-live-next-word">more waiting</span>
      </button>
      {next.key && (
        <button type="button" class="zl-live-next-go" onClick={onNext} aria-label={`Next: ${next.question} ${next.who}`}>
          <span class="zl-live-next-verb">Next</span>
          <span class="zl-live-next-t">{questionLine(next.question)}</span>
          <span class="zl-live-next-who">{next.who}</span>
        </button>
      )}
    </div>
  );
}

function backgroundSummary(agents) {
  const sessions = agents.filter((agent) => agent.kind === "session").length;
  const subs = agents.filter((agent) => agent.kind === "subagent").length;
  const commands = agents.filter((agent) => agent.kind === "bash").length;
  const parts = [];
  if (sessions) parts.push(`${sessions} session${sessions === 1 ? "" : "s"}`);
  if (subs) parts.push(`${subs} subagent${subs === 1 ? "" : "s"}`);
  if (commands) parts.push(`${commands} command${commands === 1 ? "" : "s"}`);
  return parts.join(" · ");
}

// LiveId — the identity mark of a background item. A subagent gets its fanout
// accent (identity, never a state colour); a command gets a mono `$`, which
// says "shell" without borrowing a hue that would mean something else. The
// catalogue's model chips reuse this mark with a hue (`--h`);
// production agents carry a named accent (`--sky` etc.).
function LiveId({ agent }) {
  if (agent.kind === "session") {
    return <span class="zl-live-id"><StateDot state={agent.state || "running"} size={7} aria-hidden="true" /></span>;
  }
  if (agent.kind === "subagent") {
    return <span class="zl-live-id is-agent" style={liveIdStyle(agent)} aria-hidden="true" />;
  }
  return <span class="zl-live-id is-bash zl-data" aria-hidden="true">$</span>;
}

function ChevIcon({ up }) {
  return (
    <svg class={`zl-live-chev${up ? " is-up" : ""}`} viewBox="0 0 12 12" aria-hidden="true">
      <path d="M2.5 4.5L6 8l3.5-3.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

function LiveRow({ agent, onOpen }) {
  // Both kinds open a detail view: a subagent its conversation (where you can
  // steer it), a background bash its read-only output (where you can only stop
  // it). What each row IS stays readable from the row itself, not from whether
  // it can be tapped.
  const openable = !!onOpen;
  const Tag = openable ? "button" : "div";
  const isBash = agent.kind === "bash";
  const isSession = agent.kind === "session";
  return (
    <Tag
      class="zl-live-row"
      type={openable ? "button" : undefined}
      onClick={openable ? () => onOpen(agent.id, agent.kind) : undefined}
      aria-label={openable
        ? (isBash ? `Show output of ${agent.action || agent.name}` : isSession ? `Open session ${agent.name}` : `Open subagent ${agent.name}`)
        : undefined}
    >
      <LiveId agent={agent} />
      <span class="zl-live-row-main">
        {isBash ? (
          <span class="zl-live-row-t zl-data">{agent.action || agent.name}</span>
        ) : (
          <>
            <span class="zl-live-row-t">{agent.name}{!!agent.task && <> <span class="zl-live-row-task">· {agent.task}</span></>}</span>
            {!!agent.action && <span class="zl-live-row-d">{agent.lock && <Lock size={11} aria-hidden="true" class="zl-row-lock" />}{agent.action}</span>}
          </>
        )}
      </span>
      {!!agent.time && <span class="zl-live-el zl-data">{agent.time}</span>}
      {openable && (
        <svg class="zl-live-go" viewBox="0 0 12 12" aria-hidden="true">
          <path d="M4 2.5L7.5 6 4 9.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
        </svg>
      )}
    </Tag>
  );
}

function liveIdStyle(agent) {
  if (agent.kind !== "subagent") return undefined;
  if (agent.accent) return { "--zl-live-accent": `var(--${agent.accent})` };
  if (agent.hue != null) return { "--h": agent.hue };
  return undefined;
}
