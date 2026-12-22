import { useCallback, useEffect, useRef, useState } from "preact/hooks";
import { ArrowUpRight, Check, ChevronRight, Loader2, MessageCircle } from "lucide-preact";
import { Sheet } from "../Sheet/Sheet.jsx";
import { QuestionCall, StopQuestionCall } from "../ForYou/QuestionCall.jsx";
import { Keycap, MOD_ENTER } from "../Tasks/parts.jsx";
import { tap } from "../../data/haptics.js";
import { hasBlockingOverlay } from "../../data/overlays.js";
import { hasOpenLayer } from "../../data/overlay-layers.js";
import { answerOf, caseSignature, closedText, keepUnits } from "../../data/decision-case.js";
import { useKeyboardBox } from "../../hooks/useKeyboardBox.js";
import { CaseOptions, LETTERS } from "./CaseOptions.jsx";
import { CaseEvidence } from "./CaseEvidence.jsx";
import { CaseThread } from "./CaseThread.jsx";
import { CaseViewer } from "./CaseViewer.jsx";
import "./DecisionCase.css";

// How long "Sent" stays before the case gives way: enough to be read.
const SENT_MS = 420;

// What the user typed and did not send, by case: leaving a case, or going on
// to the next one, never loses words. Choices are not kept.
const drafts = new Map();
const draftOf = (id) => drafts.get(id) || { own: "", ask: "" };
function keepDraft(id, patch) {
  const next = { ...draftOf(id), ...patch };
  if (next.own || next.ask) drafts.set(id, next); else drafts.delete(id);
}

const typing = (el) => !!el?.closest?.("input, textarea, select, [contenteditable='true']");

// DecisionCase — one case, read and decided on one page: the question, what
// is happening, the options, what happens without an answer, and under them
// the evidence and the thread. Three actions stay at its foot.
//
// It knows nothing about where the case comes from:
//   data        the case as it is now (data/decision-case.js), or null once
//               the question is no longer open; `initial` is the last known
//               one, for a view that opens on a closed question
//   onAnswer    (text, id) => Promise    onDismiss  (id) => Promise
//   onAsk       (text, id, clientId) => Promise    onOpenSession  () => void
//   onOutcome   (id) => Promise of how a closed question ended
//               (id is the version on screen, which may have been replaced)
//   onDone      ("answered" | "dismissed" | "gone") when it is finished with
//   doneLabel   what the button says when there is nothing left to answer
//   shortcuts   the letters choose and ⌘↵ confirms (desktop)
export function DecisionCase({ data, initial = data, phone = false, shortcuts = false, age, doneLabel = "Close", onAnswer, onDismiss, onAsk, onOutcome, onOpenSession, onDone }) {
  // What is on screen. It only follows the live case in what the user is not
  // deciding on; a changed question waits for them to ask for it.
  const [shown, setShown] = useState(initial);
  const changed = !!data && caseSignature(data) !== caseSignature(shown);
  const c = data && !changed ? data : shown;

  const [choice, setChoice] = useState(() => (draftOf(c.id).own ? { own: true } : null));
  const [own, setOwnText] = useState(() => draftOf(c.id).own);
  const [ask, setAskText] = useState(() => draftOf(c.id).ask);
  const setOwn = (text) => { setOwnText(text); keepDraft(c.id, { own: text }); };
  const setAsk = (text) => { setAskText(text); keepDraft(c.id, { ask: text }); };
  const [status, setStatus] = useState("open"); // open | sending | sent | dismissing | dismissed
  const [error, setError] = useState(null); // { text, retry }
  const [asking, setAsking] = useState(false);
  const [view, setView] = useState(null);

  const root = useRef(null);
  const ownRef = useRef(null);
  const askRef = useRef(null);
  const timer = useRef(null);
  useEffect(() => () => clearTimeout(timer.current), []);
  const surface = useRef(null);
  useEffect(() => { surface.current = root.current.closest(".dc-surface"); }, []);
  useKeyboardBox(surface, phone && !asking);

  const settled = status === "sent" || status === "dismissed";
  const busy = status !== "open";
  const gone = !data && !busy;
  const locked = busy || gone || changed;
  const answer = answerOf(choice, c.options, own);

  // How it ended, asked for when it leaves under the user.
  const [outcome, setOutcome] = useState(undefined);
  useEffect(() => {
    if (!gone) { setOutcome(undefined); return undefined; }
    let on = true;
    Promise.resolve(onOutcome?.(c.id)).then((o) => on && setOutcome(o || null), () => on && setOutcome(null));
    return () => { on = false; };
  }, [gone, c.id]);

  const choose = (next) => {
    if (locked) return;
    if (!next.own && next.option !== choice?.option) tap("select");
    setChoice(next);
    setError(null);
  };

  const run = (during, after, request, failure) => {
    setError(null);
    setStatus(during);
    request().then(() => {
      drafts.delete(c.id);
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
    if (locked || !answer) return;
    run("sending", "sent", () => onAnswer(answer, c.id), { text: "Couldn't send your decision. Your choice is still here.", retry: "confirm" });
  };
  const dismiss = () => {
    if (locked) return;
    run("dismissing", "dismissed", () => onDismiss(c.id), { text: "Couldn't dismiss this question. Try again.", retry: "dismiss" });
  };
  const [updated, setUpdated] = useState([]); // the options that are not what they were
  const showNew = () => {
    const before = shown.options.map((o) => JSON.stringify(o));
    setUpdated(data.options.map((o, i) => i).filter((i) => !before.includes(JSON.stringify(data.options[i]))));
    // What was typed belongs to the decision, not to one version of it.
    const typed = draftOf(c.id);
    drafts.delete(c.id);
    keepDraft(data.id, typed);
    setShown(data);
    setChoice(own ? { own: true } : null);
    setError(null);
    const page = root.current?.querySelector(".dc-scroll");
    if (page) page.scrollTop = 0;
  };
  const openAsk = () => {
    if (phone) { setAsking(true); return; }
    askRef.current?.scrollIntoView({ block: "center", behavior: "smooth" });
    askRef.current?.focus({ preventScroll: true });
  };

  // On the desktop the thread is on the page: Ask is the way to it only while
  // its field, or the notice in its place, is out of sight.
  const [askInView, setAskInView] = useState(false);
  useEffect(() => {
    if (phone || !askRef.current || !globalThis.IntersectionObserver) return undefined;
    const seen = new IntersectionObserver(([entry]) => setAskInView(entry.isIntersecting), { root: root.current.querySelector(".dc-scroll") });
    seen.observe(askRef.current);
    return () => seen.disconnect();
  }, [phone, data?.threadFull]);

  const keys = useRef({});
  keys.current = { confirm, choose, options: c.options.length };
  useEffect(() => {
    if (!shortcuts) return undefined;
    const onKey = (e) => {
      if (e.defaultPrevented || e.isComposing || hasBlockingOverlay() || hasOpenLayer()) return;
      const k = keys.current;
      if (e.key === "Enter" && (e.metaKey || e.ctrlKey || e.altKey)) { e.preventDefault(); k.confirm(); return; }
      if (typing(e.target) || e.metaKey || e.ctrlKey || e.altKey || e.key.length !== 1) return;
      const i = LETTERS.indexOf(e.key.toUpperCase());
      if (i < 0 || i > k.options) return;
      e.preventDefault();
      if (i === k.options) ownRef.current?.focus();
      else k.choose({ option: i });
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [shortcuts]);

  const origin = useCallback((i) => root.current?.querySelector(`[data-shot="${i}"] img`), []);
  const closeView = useCallback(() => setView(null), []);
  // The conversation goes on whichever version is on screen.
  const live = data || c;
  const thread = <CaseThread messages={live.thread} pending={live.threadWaiting} blocked={live.blocked} full={live.threadFull} omitted={live.threadOmitted} project={c.project} closed={gone || changed} owner={c.owner} draft={ask} onDraft={setAsk} onAsk={(text, clientId) => onAsk(text, c.id, clientId)} fieldRef={askRef} docked={phone} />;
  const lastReply = live.thread[live.thread.length - 1];

  return (
    <article class={`dc${phone ? " is-phone" : ""}`} ref={root} data-case={c.id} aria-busy={busy}>
      <div class="dc-scroll">
        <div class={`dc-col${gone || (changed && !busy) ? " is-stale" : ""}`}>
          <h1 class="dc-question">{keepUnits(c.question)}</h1>
          <div class="dc-meta">
            {c.stopped && !gone && <span class="dc-stopped">Stopped until you answer</span>}
            {c.session && c.session !== c.project && (
              <button type="button" class="dc-session" onClick={onOpenSession} aria-label={`Open the conversation ${c.session}`}>
                <span>{c.session}</span><ArrowUpRight size={14} aria-hidden="true" />
              </button>
            )}
            {age && <span>{age}</span>}
            {c.onlyYou && <span>Only you can answer</span>}
          </div>
          {c.call && <div class="dc-call"><QuestionCall item={c.call} /><StopQuestionCall item={c.call} /></div>}
          {c.summary && <p class="dc-summary">{keepUnits(c.summary)}</p>}

          <CaseOptions options={c.options} updated={updated} choice={gone || changed ? null : choice} onChoose={choose} own={own} onOwn={setOwn} ownRef={ownRef} disabled={locked} onVoiceError={(text) => setError({ text })} />

          {c.ifNoAnswer && (
            <div class="dc-otherwise">
              <h2>If you don't answer</h2>
              <p>{keepUnits(c.ifNoAnswer)}</p>
            </div>
          )}

          <CaseEvidence facts={c.facts} attachments={c.attachments} onView={(attachment, index) => setView({ attachment, index })} />

          {phone ? (lastReply && (
            <button type="button" class="dc-asked" onClick={openAsk}>
              <span class="dc-asked-h">{lastReply.role === "user" ? "You asked" : `${c.project} answered`}<ChevronRight size={16} aria-hidden="true" /></span>
              <span class="dc-asked-t">{keepUnits(lastReply.text)}</span>
            </button>
          )) : (
            <section class="dc-ask-inline" aria-label="Ask about this">
              <h2>Ask about this</h2>
              {thread}
            </section>
          )}
        </div>
      </div>

      <footer class="dc-foot">
        <div class="dc-foot-in">
          {gone && (
            <>
              <p class="dc-foot-note" role="status">{outcome === undefined ? "This question is closed." : keepUnits(closedText(outcome, c.project))}</p>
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
                {status === "dismissing" ? "Dismissing…" : status === "dismissed" ? "Dismissed" : "Dismiss"}
              </button>
              {!askInView && <button type="button" class="dc-btn is-ask" disabled={busy} onClick={openAsk} aria-label="Ask about this" title={phone ? undefined : "Ask about this"}>
                <MessageCircle size={phone ? 18 : 16} aria-hidden="true" />Ask
              </button>}
              <button type="button" class={`dc-btn is-primary is-confirm${settled ? " is-settled" : ""}`} disabled={(!answer && !busy) || status === "dismissing" || status === "dismissed"} aria-disabled={busy} onClick={confirm}>
                {status === "sending" && <><Loader2 size={16} class="spin" aria-hidden="true" />Sending…</>}
                {status === "sent" && <><Check size={18} class="dc-sent-ico" aria-hidden="true" />Sent</>}
                {status !== "sending" && status !== "sent" && (
                  answer ? <>{error?.retry === "confirm" ? "Try again" : choice.own ? "Send answer" : `Confirm ${LETTERS[choice.option]}`}{!phone && <Keycap>{MOD_ENTER}</Keycap>}</>
                    : choice?.own ? "Write your answer" : "Choose an option"
                )}
              </button>
            </>
          )}
        </div>
      </footer>

      {phone && (
        <Sheet open={asking} onClose={() => setAsking(false)} title="Ask about this" class="dc-ask-sheet">
          <AskSheetBody>{thread}</AskSheetBody>
        </Sheet>
      )}
      <CaseViewer view={view} origin={origin} onIndex={(index) => setView((v) => v && { ...v, index })} onClose={closeView} />
    </article>
  );
}

// The sheet's own keyboard box: the composer stays above the keys.
function AskSheetBody({ children }) {
  const ref = useRef(null);
  const sheet = useRef(null);
  useEffect(() => { sheet.current = ref.current?.closest(".sheet-overlay"); }, []);
  useKeyboardBox(sheet, true);
  return <div class="dc-ask-body" ref={ref}>{children}</div>;
}
