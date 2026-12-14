// composer-queue.js — pure helpers for the composer's queue/steer semantics.
//
// The Composer (src/layout/Composer/Composer.jsx) carries a lot of DOM-bound
// state (textarea ref, history, drafts) that isn't worth unit-testing, but the
// two delicate, race-prone decisions — "does this message get sent now or
// enqueued as a steer?" and "how does the queue collapse back into the input on
// recall/abort?" — are extracted here as pure functions so they can be tested
// in isolation. These mirror the logic ported from the old SPA's InputBar.jsx
// (handleSendInner's idle check and queue recall/abort text merge) and
// session-actions' sendMessage (the isIdle branch that mints a steer chip).

// willEnqueue decides whether a normal message will be sent immediately (starts
// a run) or enqueued as a steer chip. Mirrors sendMessage's `isIdle` gate: an
// idle or errored session runs the message now; anything else (running,
// permission, …) queues it. A missing session sends nothing, so it can't queue.
export function willEnqueue(session) {
  if (!session) return false;
  const state = session.state;
  return !(state === 'idle' || state === 'error');
}

// combineQueueText merges the queued steer texts back into the textarea value
// on recall (Alt+↑ / chip click) or abort (Esc). Ported verbatim from
// InputBar.handleDequeueSteers / handleStop: the chips are joined with newlines
// and appended after the current draft (with a separating newline when the
// draft is non-empty). Command chips carry their full "/command" text and
// message chips their text, so a plain `.text` join is faithful.
export function combineQueueText(currentValue, pendingSteers) {
  const steers = (pendingSteers || []).filter(Boolean);
  const combined = steers.map((s) => s.text).join('\n');
  const current = currentValue || '';
  if (!combined) return current;
  return current ? current + '\n' + combined : combined;
}

// droppedImageCount sums the images queued across all chips. Queued images
// can't be pulled back into the input (their base64 was never tracked
// client-side, only the count), so recall/abort warn with this number. Mirrors
// InputBar's `reduce((n, s) => n + (s.images || 0), 0)`.
export function droppedImageCount(pendingSteers) {
  return (pendingSteers || []).reduce((n, s) => n + (s.images || 0), 0);
}

// recallActivates decides whether a click on a queue recall control is a real
// recall or an inherited one.
//
// A recall cancels queued messages server-side, so an inherited click cannot
// count: the control must receive the pointerdown belonging to its click. The
// pointer ID makes that a property of one gesture rather than a timing window.
// Pointerleave intentionally does not disarm it — touch taps leave before their
// click — while pointercancel still does. Keyboard and assistive activations
// have no pointer and are always honoured.
export function recallActivates({ armedPointerId, pointerId, detail, fromKeyboard }) {
  if (fromKeyboard) return true;
  if (detail === 0) return true; // synthesised activation (screen reader, .click())
  if (armedPointerId == null || armedPointerId === false) return false;
  if (armedPointerId === true) return true; // no pointerId available (older engines)
  return armedPointerId === pointerId;
}

// sendMayClear decides whether a send that has just been accepted is still
// entitled to empty the composer.
//
// An ordinary message waits for the server before clearing, so a rejected send
// leaves the text there to retry. That wait is also a window in which the box
// can legitimately acquire text this send never owned: a queue recall restoring
// the messages it cancels, or an abort dumping them back. Clearing blindly then
// destroys text the user never sent — the queued message vanishes from the
// server AND the screen at once.
//
// Comparing the text is not enough: a recall restores the very message that was
// just sent, so the two are equal by value. Only a counter bumped by every
// foreign write distinguishes them.
export function sendMayClear(sendEpoch, currentEpoch) {
  return sendEpoch === currentEpoch;
}

// isIncomingSteer says whether a queued item arrived for the agent on its own —
// an Events webhook, a scheduled run, another owner's message, a report (the
// server's `system`) — rather than words the owner wrote. It is listed apart,
// never brought back to the input and never redirected
// (decisions/la-cola-no-se-gestiona.md, 14/12).
export function isIncomingSteer(s) {
  return !!s?.system;
}

// ownQueue is the part of a queue the owner wrote: what Bring back, Alt+↑ and
// the "N queued" marker act on.
export function ownQueue(queue) {
  return (queue || []).filter((s) => s && !isIncomingSteer(s));
}

// incomingSummary folds the incoming items into display rows: identical
// labels become one row with a count, in first-arrival order, and past
// `limit` rows the rest is one "+N more" (N counts items, not rows), so
// thirteen webhooks never take over a phone screen.
export function incomingSummary(queue, limit = 4) {
  const rows = [];
  const byLabel = new Map();
  for (const s of queue || []) {
    if (!isIncomingSteer(s)) continue;
    const label = s.label || s.text || "Incoming";
    const row = byLabel.get(label);
    if (row) row.count++;
    else {
      const fresh = { id: s.id, label, count: 1 };
      byLabel.set(label, fresh);
      rows.push(fresh);
    }
  }
  if (rows.length <= limit) return { rows, more: 0 };
  const shown = rows.slice(0, limit - 1);
  const more = rows.slice(limit - 1).reduce((n, r) => n + r.count, 0);
  return { rows: shown, more };
}

// canRedirectSteer says whether a queued item is one the owner said and a
// redirect can act on. Slash-command barriers, task notices and automatic
// notices (the server's `automatic`: events, schedules, reports) are never
// marked server-side, so they neither count toward "redirecting" nor keep the
// offer to redirect alive.
export function canRedirectSteer(s) {
  return !!s && !s.command && !s.non_recallable && !s.automatic && !s.system;
}

// queueRedirectState reads the queue for the marker and the composer. The queue
// is redirected as a whole, so there are only two honest states: every
// instruction in it is marked ("redirecting"), or at least one is not (the
// redirect can still be asked for). A queue with nothing a redirect can act on
// — only commands and notices — is neither.
export function queueRedirectState(queue) {
  const marks = (queue || []).filter(canRedirectSteer);
  const marked = marks.filter((s) => s.redirect).length;
  return {
    redirecting: marks.length > 0 && marked === marks.length,
    canRedirect: marked < marks.length,
  };
}
