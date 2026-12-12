import { expect, test } from "bun:test";
import { createBubbleGesture, pullOffset, groupReactions, bubbleTarget, SWIPE_COMMIT, LONG_PRESS_MS } from "./bubble-gesture.js";

function rig() {
  const log = [];
  let pending = null;
  const g = createBubbleGesture({
    onLongPress: () => log.push("long"),
    onSwipe: (dx, armed) => log.push(["swipe", dx, armed]),
    onRelease: (c) => log.push(["release", c]),
    setTimer: (fn, ms) => { pending = { fn, ms }; return 1; },
    clearTimer: () => { pending = null; },
  });
  return { g, log, fire: () => { const p = pending; pending = null; p?.fn(); }, get armed() { return pending; } };
}

test("a rightward drag past 64px commits on release", () => {
  const r = rig();
  r.g.start(100, 300);
  r.g.move(120, 302);
  r.g.move(100 + SWIPE_COMMIT, 303);
  r.g.end();
  expect(r.log.at(-1)).toEqual(["release", true]);
  expect(r.log.some((e) => e[0] === "swipe" && e[2] === true)).toBe(true);
});

test("a short swipe springs back without replying", () => {
  const r = rig();
  r.g.start(100, 300);
  r.g.move(140, 300);
  r.g.end();
  expect(r.log.at(-1)).toEqual(["release", false]);
});

test("a vertical scroll is never a swipe, even if it drifts right later", () => {
  const r = rig();
  r.g.start(100, 300);
  r.g.move(104, 330);
  r.g.move(220, 335);
  r.g.end();
  expect(r.log).toEqual([]);
  expect(r.g.phase).toBe("idle");
});

test("leftward drag does nothing", () => {
  const r = rig();
  r.g.start(200, 300);
  r.g.move(150, 300);
  r.g.move(300, 300);
  r.g.end();
  expect(r.log).toEqual([]);
});

test("a touch starting inside the left edge belongs to the drawer", () => {
  const r = rig();
  r.g.start(20, 300);
  r.g.move(150, 300);
  r.g.end();
  expect(r.log).toEqual([]);
  expect(r.armed).toBe(null);
});

test("a still press holds ~420ms and opens the menu once", () => {
  const r = rig();
  r.g.start(100, 300);
  expect(r.armed.ms).toBe(LONG_PRESS_MS);
  r.g.move(103, 301);
  r.fire();
  expect(r.log).toEqual(["long"]);
  r.g.move(200, 301);
  expect(r.g.end()).toBe("held");
  expect(r.log).toEqual(["long"]);
});

test("moving cancels the long press; ending early cancels it too", () => {
  const a = rig();
  a.g.start(100, 300);
  a.g.move(100, 320);
  expect(a.armed).toBe(null);
  const b = rig();
  b.g.start(100, 300);
  b.g.end();
  expect(b.armed).toBe(null);
  b.fire();
  expect(b.log).toEqual([]);
});

test("a cancelled touch springs back", () => {
  const r = rig();
  r.g.start(100, 300);
  r.g.move(150, 300);
  r.g.cancel();
  expect(r.log.at(-1)).toEqual(["release", false]);
});

test("the pull is 1:1 to the commit distance, then tightens and caps", () => {
  expect(pullOffset(-5)).toBe(0);
  expect(pullOffset(30)).toBe(30);
  expect(pullOffset(64)).toBe(64);
  expect(pullOffset(100)).toBeGreaterThan(64);
  expect(pullOffset(100)).toBeLessThan(100);
  expect(pullOffset(1000)).toBe(88);
});

test("reactions group per emoji with count and authors, only for the bubble's ids", () => {
  const rs = [
    { target_msg_id: "a", emoji: "👍", from: "user" },
    { target_msg_id: "a", emoji: "👍", from: "assistant" },
    { target_msg_id: "a", emoji: "👀", from: "assistant" },
    { target_msg_id: "b", emoji: "❤️", from: "user" },
    { target_msg_id: "a", emoji: "👍", from: "user" },
  ];
  expect(groupReactions(rs, ["a"])).toEqual([
    { emoji: "👍", count: 2, user: true, assistant: true },
    { emoji: "👀", count: 1, user: false, assistant: true },
  ]);
  expect(groupReactions(undefined, ["a"])).toEqual([]);
  expect(groupReactions(rs, [])).toEqual([]);
});

test("only a message with an id, or a finished turn with a final answer, is a target", () => {
  const h = { waypointText: () => "hi", finalText: () => "answer", finalId: (b) => b?.id || "", ids: (_b, id) => [id, "x"] };
  const t = bubbleTarget({ kind: "waypoint", msgId: "m1" }, h);
  expect([t.kind, t.msgId, t.ids, t.getText()]).toEqual(["waypoint", "m1", ["m1"], "hi"]);
  expect(bubbleTarget({ kind: "waypoint" }, h)).toBe(null);
  const d = bubbleTarget({ kind: "document", blocks: { id: "m2" } }, h);
  expect([d.kind, d.msgId, d.ids, d.getText()]).toEqual(["document", "m2", ["m2", "x"], "answer"]);
  expect(bubbleTarget({ kind: "document", blocks: {} }, h)).toBe(null);
  expect(bubbleTarget({ kind: "streaming", blocks: { id: "m" } }, h)).toBe(null);
});

test("a swipe that turns into a vertical scroll is dropped and never replies", () => {
  const r = rig();
  r.g.start(100, 300);
  r.g.move(150, 302);
  r.g.move(160, 380);
  expect(r.log.at(-1)).toEqual(["release", false]);
  r.g.move(300, 380);
  r.g.end();
  expect(r.log.filter((e) => e[0] === "release")).toEqual([["release", false]]);
  expect(r.g.phase).toBe("idle");
});
