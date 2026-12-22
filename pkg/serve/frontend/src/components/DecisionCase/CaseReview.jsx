import { useEffect, useRef, useState } from "preact/hooks";
import { Check } from "lucide-preact";
import { ownerState } from "../../data/owners-model.js";
import { OwnerAvatarFor } from "../Owners/OwnerAvatar.jsx";
import { BackIcon, Keycap } from "../Tasks/parts.jsx";
import { MOTION, prefersReducedMotion } from "../../hooks/motion.js";
import { hasBlockingOverlay } from "../../data/overlays.js";
import { hasOpenLayer } from "../../data/overlay-layers.js";
import { countReview, resumeReview, settleReview, startReview } from "../../data/decision-case.js";
import { DecisionCase } from "./DecisionCase.jsx";
import "./CaseReview.css";

const plural = (n, one, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

// CaseHead — the head of a case and of the review: whose it is, and the way
// back. The project is the title, so nothing under it needs to repeat it.
export function CaseHead({ owner, closed = false, project, onBack, backLabel = "Back", children }) {
  return (
    <header class="dc-head">
      {onBack && <button type="button" class="zi-back" onClick={onBack} aria-label={backLabel}><BackIcon /></button>}
      <span class="dc-head-t" key={project}>
        {owner && <OwnerAvatarFor owner={owner} state={closed ? "idle" : ownerState(owner)} size={22} />}
        <span>{project}</span>
      </span>
      {children}
    </header>
  );
}

// Progress — one mark per case; one left for later stays unfilled.
function Progress({ review }) {
  return (
    <div class="dc-progress" aria-hidden="true">
      {review.queue.map((q, i) => (
        <i key={q.id} class={`${i === review.at ? "is-now" : q.state === "done" || q.state === "gone" ? "is-done" : ""}`} />
      ))}
    </div>
  );
}

// CaseReview — One by one: the cases there were when it opened, project by
// project. Answering brings the next one; Later leaves it for the end; back
// leaves at any moment. What arrives meanwhile waits in the inbox.
//   cases      the cases to go through, taken once
//   live       (id) => the case as it is now, or null once it is closed
//   actions    (case) => the props DecisionCase needs to act on it
//   waiting    how many things wait in the inbox now, for the last page
export function CaseReview({ cases, live, actions, waiting, phone, onSettled, onExit }) {
  const [review, setReview] = useState(() => startReview(cases));
  const [leaving, setLeaving] = useState(false);
  const known = useRef(new Map(cases.map((c) => [c.id, c])));
  const timer = useRef(null);
  useEffect(() => () => clearTimeout(timer.current), []);

  const current = review.queue[review.at] || null;
  const data = current ? live(current.id) : null;
  if (data) known.current.set(current.id, data);
  const c = current ? data || known.current.get(current.id) : null;

  // The case on screen steps back, then the next one arrives.
  const advance = (next, after) => {
    if (leaving) return;
    const swap = () => { setLeaving(false); setReview(next); after?.(); };
    if (prefersReducedMotion()) { swap(); return; }
    setLeaving(true);
    timer.current = setTimeout(swap, MOTION.exitFast);
  };
  const later = () => { if (current) advance((r) => settleReview(r, "later")); };
  const settled = (how) => {
    const id = c.id;
    advance((r) => settleReview(r, how === "gone" ? "gone" : "done"), () => onSettled(id));
  };

  const keys = useRef({});
  keys.current = { later };
  useEffect(() => {
    if (phone) return undefined;
    const onKey = (e) => {
      if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || hasBlockingOverlay() || hasOpenLayer()) return;
      if (e.key.toLowerCase() !== "l" || e.target?.closest?.("input, textarea, select")) return;
      e.preventDefault();
      keys.current.later();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [phone]);

  const left = countReview(review, "later");
  const done = countReview(review, "done");
  const others = Math.max(0, waiting - left);
  return (
    <div class={`dc-review${phone ? " is-phone" : ""}`} data-review={current ? "open" : "over"}>
      {c ? (
        <CaseHead owner={c.owner} project={c.project} onBack={onExit} backLabel="Leave one by one">
          <span class="dc-count">{review.at + 1} of {review.queue.length}</span>
          <button type="button" class="dc-later" onClick={later}>Later{!phone && <Keycap>L</Keycap>}</button>
        </CaseHead>
      ) : (
        <CaseHead project="One by one" onBack={onExit} backLabel="Back to For you" />
      )}
      <Progress review={review} />
      {c ? (
        <div class={`dc-stage${leaving ? " is-leaving" : ""}`} key={current.id}>
          <DecisionCase data={data} initial={c} phone={phone} shortcuts={!phone} doneLabel="Next" {...actions(c)} onDone={settled} />
        </div>
      ) : (
        <div class="dc-over">
          {left === 0 && <span class="dc-over-ico"><Check size={22} aria-hidden="true" /></span>}
          <h1>{left > 0 ? `${plural(left, "decision")} left for later` : "That's all of them"}</h1>
          {done > 0 && <p>You closed {plural(done, "decision")}.</p>}
          <p>
            {others > 0 ? `${others} more ${others === 1 ? "is" : "are"} waiting in For you.` : "Nothing else is waiting on you."}
          </p>
          <div class="dc-over-acts">
            {left > 0 && <button type="button" class="dc-btn is-primary" onClick={() => setReview(resumeReview)}>Decide {left === 1 ? "it" : "them"} now</button>}
            <button type="button" class={`dc-btn${left > 0 ? "" : " is-primary"}`} onClick={onExit}>Back to For you</button>
          </div>
        </div>
      )}
    </div>
  );
}
