import { PendingReports, reportCount } from "./PendingReports.jsx";
import { Dot } from "../SessionRow/SessionRow.jsx";
import { ownerSignal, ownerState } from "../../data/owners-model.js";
import { OwnerAvatarFor } from "./OwnerAvatar.jsx";
import { PhoneCall } from "lucide-preact";
import "./OwnerAvatar.css";
import "./OwnerRow.css";

/* OwnerRow and the sidebar's collapsible section heading.

   WHAT THE OWNER DECIDED (iteration 3). Owners is not the third mode of the
   segmented: the segmented says ORDER (Recent · By project), not "which list".
   So:

     · In Recent, OWNERS is a SECTION above everything else:
       OWNERS · NEEDS ATTENTION · ACTIVE · SAVED.
     · In By project, the owner is the FIRST ROW of its group. There is no
       Owners section there, because a row printed in a section and again
       inside its folder is the same row twice.
     · Owners, Active and Saved collapse; Needs attention does not. Collapsing
       is for a list you keep; Needs attention is a PROMOTION — it is empty
       when nothing is wrong, and hiding it would hide the one thing that
       cannot wait.
     · An owner NEVER rises into Needs attention (data/util/project-sessions.js
       attentionKind). Its state is painted on its own row instead, because an
       owner is not a piece of work that finishes: it is standing, and a row
       that leaves its section to appear in another one is a row you then have
       to find again. */

/* ── Chevron: the project group's, so the two mechanics cannot drift ───── */
function ChevronIcon() {
  return (
    <svg class="zl-proj-chev" viewBox="0 0 16 16" aria-hidden="true">
      <path d="M6 3.5L10.5 8 6 12.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

/* ── OwnerRow ────────────────────────────────────────────────────────────
   A distinct row, on purpose. A session row is a piece of work with an age and
   a project; an owner is a standing thing with a face and a headcount. Same
   height rhythm and the same two-line grammar, so the column keeps its beat,
   but the avatar and the missing age say "this is not one of the sessions
   below" before you have read a word. */
// The signal's tone is painted by the dot classes the session rows already
// use: amber is "permission", blue "running", mauve "unseen".
const SIGNAL_DOT = { yellow: "permission", blue: "running", mauve: "unseen" };

// `call` is "here" while a voice call runs with this owner: the row wears a small
// green phone beside its name; tapping the row opens the conversation, where the
// call bar is. Starting a call lives in the owner's ⋯ menu.
//
// Two lines at most and the same height on every row: the name, and ONE clause
// picked by priority (ownerSignal: waiting on you > unread > working). The dot
// at the right says the same thing in the same colour and sits in the same
// slot on every row. The avatar still carries the owner's own state.
export function OwnerRow({ owner, project = false, active = false, onOpen, call = "" }) {
  const signal = ownerSignal(owner);
  const state = ownerState(owner);
  const reports = signal?.reports;
  const label = `${owner.name}, project owner${call === "here" ? ", on a call" : ""}`
    + (signal?.text ? `. ${signal.text}` : "")
    + (reports ? `. ${reportCount(reports.count)} pending` : "");
  return (
    <span class="zl-row-slot">
      <button
        type="button"
        class={`zl-row ow-orow${active ? " is-current" : ""}`}
        onClick={() => onOpen?.(owner)}
        aria-current={active ? "true" : undefined}
        aria-label={label}
      >
        <OwnerAvatarFor owner={owner} state={state} size={32} />
        <span class="zl-row-main ow-orow-main">
          <span class="zl-row-l1">
            <span class="ow-orow-name" aria-hidden="true">{owner.name}</span>
            {/* The word "owner" earns its place only where the row sits among
                sessions — inside a project group. Under the OWNERS heading it
                would be the heading repeated on every row. */}
            {project && <span class="ow-orow-kind zl-data" aria-hidden="true">owner</span>}
            {call === "here" && <PhoneCall class="ow-orow-live" size={13} aria-hidden="true" />}
          </span>
          {signal && (
            <span class="zl-row-l2">
              <span class={`zl-row-brief ow-orow-brief tone-${signal.tone}`} aria-hidden="true">
                {signal.text}
                {reports && signal.text && " · "}
                {reports && <PendingReports batch={reports} />}
              </span>
            </span>
          )}
        </span>
        <span class="zl-row-meta ow-orow-slot">
          {SIGNAL_DOT[signal?.tone] && <Dot state={SIGNAL_DOT[signal.tone]} />}
        </span>
      </button>
    </span>
  );
}

/* ── Section heading ─────────────────────────────────────────────────────
   The project group's mechanics, verbatim: a <button> with aria-expanded, the
   chevron that rotates 90° when open, and the count that stays visible either
   way — a collapsed section whose count disappeared would be a section you
   have to open to find out whether it was worth opening.

   `attn` is the one that is NOT a button (Needs attention). It keeps the same
   typography and loses only the chevron, so the column does not look like two
   kinds of list stacked. */
export function SectionHead({ label, n, attn = false, dot = null, open = true, onToggle, action = null }) {
  if (attn) {
    return (
      <div class="zl-group is-attn">
        <span>{label}</span>
        <span class="zl-group-n zl-data">{n}</span>
      </div>
    );
  }
  const head = (
    <button
      type="button"
      class={`zl-group ow-sec${open ? " is-open" : ""}`}
      aria-expanded={open}
      aria-label={`${label}, ${n}`}
      onClick={onToggle}
    >
      <ChevronIcon />
      <span>{label}</span>
      {/* The collapsed section's one mark: the most urgent thing inside it.
          Drawn only when collapsed — open, the rows say it themselves. */}
      {!open && dot && <Dot state={dot} />}
      <span class="zl-group-n zl-data">{n}</span>
    </button>
  );
  // The action sits BESIDE the toggle, never inside it: a button cannot nest
  // in a button, and tapping "+" must not fold the section.
  if (!action) return head;
  return (
    <div class="ow-sec-wrap">
      {head}
      {action}
    </div>
  );
}
