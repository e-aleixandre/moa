import { expect, test } from "bun:test";
import { ReactionPills } from "./BubbleActions.jsx";
const css = await Bun.file(new URL("./BubbleActions.css", import.meta.url)).text();

const texts = (node) => {
  if (node == null || node === false) return [];
  if (typeof node !== "object") return [String(node)];
  return [].concat(node.props?.children ?? []).flatMap(texts);
};
const pills = (vnode) => [].concat(vnode.props.children).flat().filter(Boolean);

test("no reactions, no pills", () => {
  expect(ReactionPills({ reactions: undefined, ids: ["a"] })).toBe(null);
  expect(ReactionPills({ reactions: [{ target_msg_id: "z", emoji: "👍", from: "user" }], ids: ["a"] })).toBe(null);
});

test("a pill names moa when only moa reacted, counts when several did, and marks yours", () => {
  const v = ReactionPills({
    ids: ["a"],
    reactions: [
      { target_msg_id: "a", emoji: "👀", from: "assistant" },
      { target_msg_id: "a", emoji: "👍", from: "user" },
      { target_msg_id: "a", emoji: "👍", from: "assistant" },
      { target_msg_id: "a", emoji: "❤️", from: "user" },
    ],
  });
  const [eyes, thumbs, heart] = pills(v);
  expect(texts(eyes)).toEqual(["👀", "moa"]);
  expect(eyes.props["aria-label"]).toBe("👀 from moa");
  expect(texts(thumbs)).toEqual(["👍", "2"]);
  expect(thumbs.props.class).toContain("is-mine");
  expect(thumbs.props["aria-label"]).toBe("👍 from You and moa");
  expect(texts(heart)).toEqual(["❤️"]);
});

test("touch screens cannot select a bubble's words until Select text, and swipes keep vertical scroll", () => {
  expect(css).toMatch(/@media \(pointer: coarse\)[\s\S]*user-select: none/);
  expect(css).toMatch(/\.is-select-target[\s\S]*user-select: text/);
  expect(css).toContain("touch-action: pan-y");
});

test("the desktop button only exists for a fine hovering pointer", () => {
  expect(css).toMatch(/@media \(hover: hover\) and \(pointer: fine\)\s*\{\s*\.ba-more \{ display: inline-flex/);
});

test("graphite: no accent bars or purple glows", () => {
  expect(css).not.toMatch(/border-left|--zl-unseen|#ceb8e2|rgba\(1[0-9]{2}, ?\d+, ?2\d\d/);
});

test("the long-press menu offers the five reactions, Reply, Copy and native selection", async () => {
  const { MenuActions } = await import("./BubbleActions.jsx");
  const actions = [];
  const [quick, rows] = MenuActions({ mine: new Set(), onReact: emoji => actions.push(emoji),
    onReply: () => actions.push("reply"), onCopy: () => actions.push("copy"), onSelect: () => actions.push("select"),
  }).props.children;
  expect(texts(rows)).toEqual(["Reply", "Copy", "Select text"]);
  for (const b of [...quick.props.children, ...rows.props.children]) b.props.onClick();
  expect(actions).toEqual(["👍", "✅", "❤️", "👀", "👎", "reply", "copy", "select"]);
});
