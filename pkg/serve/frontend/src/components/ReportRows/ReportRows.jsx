// ReportRows — what the sessions of a project told their owner, one row each.
//
// An owner gets hundreds of these a day, so a row is two quiet lines: which
// session, then how it stopped and the first thing it said. Colour is kept for
// a session that is still waiting; a question answered since, or an error the
// session has left behind, reads like any other row.
//
// Opened, it is the report as it was written, and the way to the session. The
// text the agent received (paths, git, what to do next) waits one step further.
import { useLayoutEffect, useRef, useState } from "preact/hooks";
import { ArrowUpRight, ChevronRight, Import } from "lucide-preact";
import { useStore } from "../../hooks/useStore.js";
import { useEnsureSession } from "../../hooks/useEnsureSession.js";
import { ensureSession, isSessionResolving } from "../../data/session-actions.js";
import { renderMarkdown, splitBookDeltaTokens } from "../../data/util/markdown.js";
import { asksUser } from "../../data/util/format.js";
import { SessionChip } from "../SessionChip/SessionChip.jsx";
import { CodeBlock } from "../CodeBlock/CodeBlock.jsx";
import { eventAge } from "../EventBlock/EventBlock.jsx";
import "./ReportRows.css";

// The report without the section addressed to the owner's book.
export function reportBody(text) {
  const split = splitBookDeltaTokens(text);
  return split ? split.bodyTokens.map((t) => t.raw).join("") : text;
}

// stateOf is what the row says about the session. Colour is for what is known to
// be waiting now: this very question, still open, or the error of the session's
// last failed report, still standing. An approval carries no id to tell it by,
// so it is told in words only. An error is checked here, not through the
// sidebar's reason: a session its owner launched never rises there.
export function stateOf(entry, session, latest = true) {
  if (latest && entry.waits === "error" && session?.state === "error") return { text: entry.word, tone: "red" };
  if (latest && entry.waits === "question" && asksNow(session, entry.askId)) return { text: "Needs your answer", tone: "yellow" };
  return { text: entry.word, tone: "" };
}

function asksNow(session, askId) {
  if (!session || !askId) return false;
  return !!session.questionIds?.includes(askId) || (session.pendingAsk?.id === askId && asksUser(session.pendingAsk));
}

function Prose({ text }) {
  return <div class="rpt-prose zl-prose" dangerouslySetInnerHTML={{ __html: renderMarkdown(text) }} />;
}

function ReportDetail({ entry, session, resolving = false, onOpenSession }) {
  const [original, setOriginal] = useState(false);
  const body = entry.said.map((piece, i) => (i === entry.said.length - 1 ? reportBody(piece) : piece)).filter((t) => t.trim());
  const canOpen = !!onOpenSession && (!!session || resolving);
  const handleOpen = () => {
    if (!onOpenSession || !entry.id) return;
    if (session) onOpenSession(entry.id);
    else ensureSession(entry.id).then((loaded) => { if (loaded) onOpenSession(entry.id); });
  };
  return (
    <div class="rpt-detail">
      {entry.question && <p class="rpt-label">{entry.question}</p>}
      {entry.user && <Prose text={entry.user} />}
      {entry.asking && <><p class="rpt-label">Question</p><Prose text={entry.asking} /></>}
      {entry.approval && <><p class="rpt-label">Approval</p><Prose text={entry.approval} /></>}
      {(entry.asking || entry.approval) && body.length > 0 && <p class="rpt-label">Report</p>}
      {body.map((piece, i) => (
        <div key={i}>
          {i > 0 && <p class="rpt-cut">Part of the report is only in the session</p>}
          <Prose text={piece} />
        </div>
      ))}
      {entry.sessions?.length > 0 && (
        <div class="rpt-sessions">
          {entry.sessions.map((s) => <SessionChip key={s.id} sessionId={s.id} title={s.title} onOpen={onOpenSession} />)}
        </div>
      )}
      <div class="rpt-foot">
        {canOpen && (
          <button type="button" class="rpt-act is-open" onClick={handleOpen}>
            Open session <ArrowUpRight size={14} aria-hidden="true" />
          </button>
        )}
        <button type="button" class="rpt-act" aria-expanded={original} onClick={() => setOriginal((v) => !v)}>
          {original ? "Hide original text" : "Original text"}
        </button>
      </div>
      {original && <div class="rpt-raw"><CodeBlock className="flush" code={entry.raw} showHeader={false} /></div>}
    </div>
  );
}

function ReportRow({ entry, latest, age, onOpenSession, onExpand }) {
  const [open, setOpen] = useState(false);
  const rowRef = useRef(null);
  useEnsureSession(entry.id);
  const session = useStore((state) => (entry.id ? state.sessions?.[entry.id] || null : null));
  const resolving = useStore((state) => (entry.id ? isSessionResolving(entry.id, state) : false));
  const state = stateOf(entry, session, latest);
  const title = (session?.title || "").trim() || entry.title || "Session";
  useLayoutEffect(() => {
    if (open && rowRef.current && onExpand) onExpand(rowRef.current);
  }, [open]);
  return (
    <div class={`rpt${open ? " is-open" : ""}${state.tone ? ` is-${state.tone}` : ""}`}>
      <button type="button" class="rpt-row" ref={rowRef} aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        <span class="rpt-glyph" aria-hidden="true"><Import size={13} /></span>
        <span class="rpt-id">
          <span class="rpt-top">
            <span class="rpt-title">{title}</span>
            {age && <span class="rpt-age">{age}</span>}
          </span>
          <span class="rpt-line">
            <span class="rpt-state">{state.text}</span>
            {entry.lead && <span class="rpt-lead"> · {entry.lead}</span>}
          </span>
        </span>
        <span class="rpt-chev" aria-hidden="true"><ChevronRight size={14} /></span>
      </button>
      {open && <ReportDetail entry={entry} session={session} resolving={resolving} onOpenSession={onOpenSession} />}
    </div>
  );
}

export function ReportRows({ reports = [], latest = [], time, onOpenSession, onExpand }) {
  const age = eventAge(time);
  return (
    <section class="rpts" aria-label={reports.length > 1 ? `${reports.length} session reports` : "Session report"}>
      {reports.map((entry, i) => (
        <ReportRow key={i} entry={entry} latest={!!latest[i]} age={i === 0 ? age : ""} onOpenSession={onOpenSession} onExpand={onExpand} />
      ))}
    </section>
  );
}
