// bubble-gesture.js — the touch gestures on a chat bubble, free of the DOM so
// they can be tested: a swipe to the right replies, a still long press opens
// the bubble's menu. One finger, one decision: the first 10px of travel say
// whether this is a swipe, a scroll or a drag nobody asked for, and a press
// that moves is not a press.

export const SWIPE_COMMIT = 64; // px to the right that count as "reply"
export const EDGE_GUARD = 32; // a touch this close to the left edge belongs to the drawer
export const LONG_PRESS_MS = 420;
export const SLOP = 10; // travel after which the direction is judged and a press is off
const MAX_PULL = 88;

// pullOffset — how far the bubble follows the finger: 1:1 up to the commit
// distance, then a stretch that tightens (the spring pulling back).
export function pullOffset(dx) {
  if (dx <= 0) return 0;
  if (dx <= SWIPE_COMMIT) return dx;
  return Math.min(MAX_PULL, SWIPE_COMMIT + (dx - SWIPE_COMMIT) * 0.25);
}

// createBubbleGesture — a small state machine. Feed it start/move/end/cancel;
// it answers through the callbacks:
//   onLongPress()       the press held still for LONG_PRESS_MS
//   onSwipe(dx, armed)  the swipe follows the finger; armed once dx >= commit
//   onRelease(commit)   the finger left after a swipe; commit = reply
export function createBubbleGesture({ onLongPress, onSwipe, onRelease, setTimer = setTimeout, clearTimer = clearTimeout }) {
  let phase = "idle"; // idle | pending | swiping | held | dead
  let x0 = 0;
  let y0 = 0;
  let timer = null;
  let dx = 0;

  const stopTimer = () => {
    if (timer != null) clearTimer(timer);
    timer = null;
  };

  return {
    get phase() { return phase; },
    start(x, y) {
      stopTimer();
      dx = 0;
      if (x < EDGE_GUARD) { phase = "dead"; return; }
      phase = "pending";
      x0 = x;
      y0 = y;
      timer = setTimer(() => {
        timer = null;
        if (phase === "pending") { phase = "held"; onLongPress?.(); }
      }, LONG_PRESS_MS);
    },
    move(x, y) {
      if (phase !== "pending" && phase !== "swiping") return;
      dx = x - x0;
      const dy = y - y0;
      if (phase === "pending") {
        if (Math.hypot(dx, dy) < SLOP) return;
        stopTimer();
        // To the right and mostly horizontal is a swipe; anything else is the
        // transcript's scroll (or a drag) and is left alone for good.
        if (dx > 0 && dx >= Math.abs(dy)) phase = "swiping";
        else { phase = "dead"; return; }
      }
      // The finger turned into a scroll: give the gesture up and spring back.
      if (Math.abs(dy) > Math.max(dx, 0)) {
        phase = "dead";
        onRelease?.(false);
        return;
      }
      onSwipe?.(dx, dx >= SWIPE_COMMIT);
    },
    end() {
      stopTimer();
      const was = phase;
      phase = "idle";
      if (was === "swiping") onRelease?.(dx >= SWIPE_COMMIT);
      return was;
    },
    cancel() {
      stopTimer();
      const was = phase;
      phase = "idle";
      if (was === "swiping") onRelease?.(false);
    },
  };
}

// What can be reacted to and replied to: a final answer of moa or a message
// with an id. The stream's block says which; this keeps the rule testable.
// The text is a getter: it is only needed when an action runs, and a turn
// re-renders on every streaming frame.
export function bubbleTarget(block, { waypointText, finalText, finalId, ids }) {
  if (block.kind === "waypoint") {
    if (!block.msgId) return null;
    return { kind: "waypoint", msgId: block.msgId, ids: [block.msgId], getText: () => waypointText(block) };
  }
  if (block.kind === "document") {
    const id = finalId(block.blocks);
    if (!id) return null;
    return { kind: "document", msgId: id, ids: ids(block.blocks, id), getText: () => finalText(block.blocks) };
  }
  return null;
}

export const QUICK_REACTIONS = ["👍", "✅", "❤️", "👀", "👎"];

// groupReactions — [{target_msg_id, emoji, from}] → pills for the given ids:
// one per emoji, with how many said it, whether you did, and whether moa did.
export function groupReactions(reactions, ids) {
  if (!Array.isArray(reactions) || !reactions.length || !ids?.length) return [];
  const set = new Set(ids);
  const byEmoji = new Map();
  for (const r of reactions) {
    if (!r || !set.has(r.target_msg_id) || !r.emoji) continue;
    let g = byEmoji.get(r.emoji);
    if (!g) byEmoji.set(r.emoji, (g = { emoji: r.emoji, count: 0, user: false, assistant: false }));
    if (r.from === "user" ? !g.user : !g.assistant) g.count += 1;
    if (r.from === "user") g.user = true;
    else g.assistant = true;
  }
  return [...byEmoji.values()];
}
