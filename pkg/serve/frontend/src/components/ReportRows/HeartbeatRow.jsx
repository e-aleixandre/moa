// HeartbeatRow — nobody was talking to the owner and something in the project
// had been left waiting, so moa woke it. The row says what, in the reports' own
// grammar; opened, one line per thing, and the text the owner received one step
// further.
import { useLayoutEffect, useRef, useState } from "preact/hooks";
import { ArrowUpRight, ChevronRight, Clock3 } from "lucide-preact";
import { useStore } from "../../hooks/useStore.js";
import { useEnsureSession } from "../../hooks/useEnsureSession.js";
import { ensureSession, isSessionResolving } from "../../data/session-actions.js";
import { factState } from "../../data/util/heartbeat.js";
import { CodeBlock } from "../CodeBlock/CodeBlock.jsx";
import { eventAge } from "../EventBlock/EventBlock.jsx";
import "./ReportRows.css";

const nameOf = (fact, sessions) => (fact.id && (sessions[fact.id]?.title || "").trim()) || fact.title;

function Fact({ fact, sessions, onOpenSession }) {
  const resolving = useStore((s) => (fact.id ? isSessionResolving(fact.id, s) : false));
  const door = fact.id && (sessions[fact.id] || resolving) && onOpenSession;
  const open = () => {
    if (!onOpenSession || !fact.id) return;
    if (sessions[fact.id]) onOpenSession(fact.id);
    else ensureSession(fact.id).then((loaded) => { if (loaded) onOpenSession(fact.id); });
  };
  const body = (
    <>
      <span class="rpt-title">{nameOf(fact, sessions)}</span>
      <span class="rpt-line">{factState(fact)}{fact.lead && ` · ${fact.lead}`}</span>
    </>
  );
  if (!door) return <div class="rpt-fact"><span class="rpt-id">{body}</span></div>;
  return (
    <button type="button" class="rpt-fact" onClick={open}>
      <span class="rpt-id">{body}</span>
      <ArrowUpRight size={14} aria-hidden="true" />
    </button>
  );
}

export function HeartbeatRow({ facts = [], count = 0, body = "", time, onOpenSession, onExpand }) {
  const [open, setOpen] = useState(false);
  const [original, setOriginal] = useState(false);
  const rowRef = useRef(null);
  useEnsureSession(facts.map((f) => f.id).filter(Boolean));
  const sessions = useStore((state) => state.sessions) || {};
  const age = eventAge(time);
  useLayoutEffect(() => {
    if (open && rowRef.current && onExpand) onExpand(rowRef.current);
  }, [open]);

  const one = facts.length === 1 ? facts[0] : null;
  const title = one ? nameOf(one, sessions) : count > 1 ? `${count} things left waiting` : "Something left waiting";
  const line = one
    ? [factState(one), one.lead].filter(Boolean).join(" · ")
    : facts.map((f) => nameOf(f, sessions)).join(", ") || "Your owner took a look at the project";
  const raw = <div class="rpt-raw"><CodeBlock className="flush" code={body} showHeader={false} /></div>;
  return (
    <section class="rpts" aria-label="The owner checked the project on its own">
      <div class={`rpt${open ? " is-open" : ""}`}>
        <button type="button" class="rpt-row" ref={rowRef} aria-expanded={open} onClick={() => setOpen((v) => !v)}>
          <span class="rpt-glyph" aria-hidden="true"><Clock3 size={13} /></span>
          <span class="rpt-id">
            <span class="rpt-top">
              <span class="rpt-title">{title}</span>
              {age && <span class="rpt-age">{age}</span>}
            </span>
            {/* Open, the list below says it whole. */}
            {(!open || !facts.length) && <span class="rpt-line">{line}</span>}
          </span>
          <span class="rpt-chev" aria-hidden="true"><ChevronRight size={14} /></span>
        </button>
        {open && (
          <div class="rpt-detail">
            <p class="rpt-label">Nobody was talking to the owner, so moa asked it to look at this.</p>
            {facts.map((fact, i) => <Fact key={i} fact={fact} sessions={sessions} onOpenSession={onOpenSession} />)}
            {facts.length > 0 && (
              <div class="rpt-foot">
                <button type="button" class="rpt-act" aria-expanded={original} onClick={() => setOriginal((v) => !v)}>
                  {original ? "Hide original text" : "Original text"}
                </button>
              </div>
            )}
            {/* Text in no known shape is shown as it came. */}
            {(original || facts.length === 0) && raw}
          </div>
        )}
      </div>
    </section>
  );
}
