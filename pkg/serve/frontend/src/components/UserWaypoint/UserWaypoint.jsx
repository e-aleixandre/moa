import { useRef, useState, useLayoutEffect } from "preact/hooks";
import { RotateCcw, ChevronRight, Reply } from "lucide-preact";
import { sanitizeHtml } from "../../util/sanitize.js";
import { clockHHMM, clockFull } from "../../data/util/clock.js";
import { Sheet } from "../Sheet/Sheet.jsx";
import { WaypointAttachments, attachmentImageSrc, attachmentLabel } from "./WaypointAttachments.jsx";
import { PreviewReference } from "./PreviewReference.jsx";
import { QuoteInMessage } from "../Quote/Quote.jsx";
import "./UserWaypoint.css";

// UserWaypoint — the user's message. Markup and CSS are the catalogue's
// (catalog/zones-lab.jsx `UserMessage`, zones-lab.css `.zl-user`), MOVED here
// rather than imitated: the peach edge is the identity, and the one place in
// the product peach is allowed. There is no card and no "YOU" header — the
// bar is the speaker. The catalogue imports this component now, which is
// what makes one definition rather than two.
//
// What is NOT the catalogue's is everything the prototype never had, grafted
// on top: rewind, attachments, the live-preview reference, a parent-session
// accent, and the confirmation sheet. Ordinary messages show none of that.

// The lightbox keeps the attachment it is closing. Sheet animates its own
// exit, but it can only do that while it is still rendered: mounting it
// conditionally on `openAttachment` and passing a hard `open` meant the
// parent tore the whole thing out on the frame of the close, and the exit
// never ran. So `open` is the real state here, and the last attachment is
// held just long enough for the sheet to leave with something to show.
// The picture, or why there is none. A blob that was pruned answers 404 and an
// <img> would otherwise sit there as an empty dialog with nothing to read.
export function LightboxBody({ src, label, failed, onError }) {
  return (
    <div class="wp-image-lightbox-body">
      {failed ? (
        <p class="wp-image-lightbox-error" role="status">Image unavailable</p>
      ) : (
        <img src={src} alt={label} onError={onError} />
      )}
    </div>
  );
}

// Each opening is its own attempt: a 404 is remembered for the opening that saw
// it, so a blob that answers later is tried again on the next open (one request
// per opening, no retry loop). Pure so the rule is checkable without a DOM.
export function nextOpening(prev, isOpen) {
  return { open: isOpen, seq: isOpen && !prev.open ? prev.seq + 1 : prev.seq };
}

export function lightboxFailed(failure, src, seq) {
  return !!failure && failure.src === src && failure.seq === seq;
}

export function ImageLightbox({ attachment, sessionId, onClose }) {
  const shown = useRef(attachment);
  const opening = useRef({ open: false, seq: 0 });
  const [failure, setFailure] = useState(null);
  if (attachment) shown.current = attachment;
  opening.current = nextOpening(opening.current, !!attachment);
  const seq = opening.current.seq;
  const src = attachmentImageSrc(shown.current, sessionId);
  if (!src) return null;
  const label = attachmentLabel(shown.current, "Image");

  return (
    <Sheet open={!!attachment} onClose={onClose} title={label} ariaLabel={`Preview ${label}`} class="wp-image-lightbox">
      <LightboxBody src={src} label={label} failed={lightboxFailed(failure, src, seq)} onError={() => setFailure({ src, seq })} />
    </Sheet>
  );
}

// RewindConfirm — the gate between tapping a waypoint's rewind mark and
// actually branching. Rewinding is not destructive (the server starts a NEW
// branch and keeps everything), but it DOES replace what you are looking at, so
// it gets a confirmation rather than firing on a stray tap — this mark sits on
// every user message, well inside the thumb's path while scrolling.
//
// `onOpenTimeline`, when given, offers the full RewindTimeline from here: this
// mark can only target YOUR messages, while the timeline also lists assistant
// turns and shows which points already have branches. On mobile that link is
// the only way back to it, since the status line no longer carries Rewind.
export function RewindConfirm({ open, preview, edit, midTurn, onConfirm, onOpenTimeline, onClose }) {
  return (
    <Sheet open={open} onClose={onClose} title="Rewind here?" ariaLabel="Confirm rewind">
      <div class="wp-rewind-confirm">
        <p class="wp-rewind-lead">
          {edit
            ? "The conversation goes back to just before this message, and it returns to the composer:"
            : "The conversation goes back to this message:"}
        </p>
        <blockquote class="wp-rewind-quote">{preview}</blockquote>
        {edit && midTurn && (
          <p class="wp-rewind-note wp-rewind-midturn">
            Also goes back past moa's unfinished work in that turn.
          </p>
        )}
        <p class="wp-rewind-note">
          Nothing is deleted — rewinding starts a new branch, and the current one stays
          reachable from the full timeline.
        </p>
        <div class="wp-rewind-acts">
          <button type="button" class="wp-rewind-go" onClick={onConfirm}>
            <RotateCcw size={14} strokeWidth={1.75} aria-hidden="true" /> {edit ? "Rewind and edit" : "Rewind here"}
          </button>
          <button type="button" class="wp-rewind-cancel" onClick={onClose}>
            Cancel
          </button>
        </div>
        {onOpenTimeline && (
          <button
            type="button"
            class="wp-rewind-all"
            onClick={() => {
              onClose();
              onOpenTimeline();
            }}
          >
            See all points and branches
          </button>
        )}
      </div>
    </Sheet>
  );
}

export function UserWaypoint({
  time,
  children,
  html,
  label,
  tone = "user",
  accent,
  className = "",
  attachments,
  sessionId,
  // The element pointed at in the Live Preview, parsed off this message's own
  // feedback block (data/util/preview-reference.js). Painted as a tag tied to
  // the message's spine instead of the raw block.
  reference,
  onRewind,
  onQuote,
  reactionButton,
  reactionPills,
  quotes,
  rewindOpen,
  onRewindOpenChange,
  // Rewinding this message returns it to the composer (your own messages), and
  // whether it was sent mid-turn (so the way back also drops unfinished work).
  rewindEdit = false,
  rewindMidTurn = false,
  onOpenTimeline,
  rewindDisabled = false,
  // Plain text of this message, for the confirmation to quote back. Passed in
  // rather than read off `children`/`html`, which may be a rendered VNode or
  // sanitized markup — the caller already holds the source string.
  rewindPreview = "",
  // A folded message: the label row becomes its disclosure and `summary` is
  // what stands in for the body until someone opens it. Used by the owner's
  // assignments, which are long by nature (see data/util/owner-message.js).
  collapsible = false,
  summary = "",
  // Called with the disclosure's own node right after the body mounts, so the
  // transcript can keep what was just opened where the reader tapped it
  // instead of letting the growth pin the tail (see stream-scroll.js).
  onExpand,
  ...rest
}) {
  const [openAttachment, setOpenAttachment] = useState(null);
  const [localRewind, setLocalRewind] = useState(false);
  const setConfirmRewind = onRewindOpenChange ?? setLocalRewind;
  const [open, setOpen] = useState(false);
  const discRef = useRef(null);
  const folded = collapsible && !open;
  useLayoutEffect(() => {
    if (open && discRef.current && onExpand) onExpand(discRef.current);
  }, [open]);
  // The attachments skirt is the card's own foot: it bleeds to the edges and
  // closes the bottom corners, so the card gives up its bottom padding.
  // Folded, the skirt is not rendered, so the cell must keep the bottom
  // padding the skirt would otherwise have replaced.
  const hasSkirt = !folded && Array.isArray(attachments) && attachments.filter(Boolean).length > 0;
  // Ordinary messages have no label: the peach edge is the identity. Steer and
  // parent-session messages still name their source, because that is not "you".
  const showLabel = label && label !== "You";
  // `time` arrives as the server's epoch seconds, not as text. A pre-formatted
  // string (the catalogue's fixtures, "10:12") passes through untouched, and
  // then carries no day of its own.
  const preformatted = typeof time === "string" && !/^\d+$/.test(time);
  const hhmm = preformatted ? time : clockHHMM(time);
  // The foot shows the hour and nothing else. A transcript is read inside one
  // conversation, where the day rarely changes -- so the date is revealed on
  // demand instead, by hovering or tapping the hour, and is the accessible
  // name either way.
  const full = preformatted ? "" : clockFull(time);

  return (
    <>
      <div
        class={`zl-user${tone === "parent" ? " is-parent" : ""}${hasSkirt ? " has-skirt" : ""}${className ? ` ${className}` : ""}`}
        style={accent ? { "--waypoint-accent": `var(--${accent})` } : undefined}
        {...rest}
      >
        <div class="zl-user-cell">
          {/* Folded, the label row is the control: the same label, with the
              summary under it and a chevron at the end — EventBlock's and the
              voice call's disclosure, worn by a message rather than by a
              margin note. The dot and the cell do not move, so what the block
              IS reads the same open or shut. */}
          {collapsible ? (
            <button
              type="button"
              class="zl-user-disc"
              ref={discRef}
              aria-expanded={open}
              onClick={() => setOpen((value) => !value)}
            >
              <span class="zl-user-disc-id">
                {showLabel && <span class="zl-user-label">{label}</span>}
                {folded && summary && <span class="zl-user-sum">{summary}</span>}
              </span>
              <span class="zl-user-chev" aria-hidden="true"><ChevronRight size={14} /></span>
            </button>
          ) : (
            showLabel && <div class="zl-user-label">{label}</div>
          )}
          {!folded && (
            <>
              <div class="zl-user-body">
                {quotes?.map((q, i) => <QuoteInMessage key={i} quote={q} />)}
                {reference && <PreviewReference reference={reference} />}
                {html != null ? <div dangerouslySetInnerHTML={{ __html: sanitizeHtml(html) }} /> : children}
              </div>
              <WaypointAttachments attachments={attachments} sessionId={sessionId} onOpenImage={setOpenAttachment} />
            </>
          )}
        </div>
        <div class="zl-user-foot">
          {reactionPills}
          {(onRewind || onQuote) && (
            <span class="zl-user-rail">
              {reactionButton}
              {onQuote && (
                <button type="button" class="wp-rewind" onClick={onQuote} aria-label="Quote this message" title="Quote">
                  <Reply size={14} strokeWidth={1.75} aria-hidden="true" />
                </button>
              )}
              {onRewind && (
                <button
                  type="button"
                  class="wp-rewind"
                  disabled={rewindDisabled}
                  onClick={() => setConfirmRewind(true)}
                  aria-label="Rewind the conversation to this message"
                  title="Rewind here"
                >
                  <RotateCcw size={14} strokeWidth={1.75} aria-hidden="true" />
                </button>
              )}
            </span>
          )}
          {hhmm && (onRewind || onQuote) && <span class="zl-user-sep" aria-hidden="true" />}
          {hhmm && (
            <time class="zl-user-hhmm zl-data" title={full || undefined} aria-label={full || undefined} tabIndex={full ? 0 : undefined}>
              {hhmm}
            </time>
          )}
        </div>
      </div>
      <ImageLightbox attachment={openAttachment} sessionId={sessionId} onClose={() => setOpenAttachment(null)} />
      {/* Rendered unconditionally, `open` carrying the state: see ImageLightbox.
          A conditional mount removes the sheet before it can leave. */}
      <RewindConfirm
          open={(rewindOpen ?? localRewind) && !rewindDisabled}
          preview={rewindPreview}
          edit={rewindEdit}
          midTurn={rewindMidTurn}
          onConfirm={() => {
            setConfirmRewind(false);
            onRewind();
          }}
          onOpenTimeline={onOpenTimeline}
          onClose={() => setConfirmRewind(false)}
        />
    </>
  );
}
