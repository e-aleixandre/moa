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

const touch = css.match(/@media \(pointer: coarse\)\s*\{([\s\S]*?)\n\}/)[1];

test("coarse pointers lock selection and the iOS callout up to the document root", () => {
  const [locked, allowed] = touch.split("}");
  expect(locked).toContain(":is(html, body, #root, .mconv):has(.zl-transcript-frame)");
  expect(locked).toContain(".zl-transcript,");
  expect(locked).toContain("[data-bubble]");
  expect(locked).toContain("-webkit-user-select: none;");
  expect(locked).toMatch(/\suser-select: none;/);
  expect(locked).toContain("-webkit-touch-callout: none;");
  expect(allowed).toContain(':is(input, textarea, [contenteditable="true"])');
  expect(allowed).toContain("[data-bubble].is-select-target :is(.zl-prose[data-q-id], .zl-user-body)");
  expect(allowed).toContain("-webkit-user-select: text;");
  expect(allowed).toMatch(/\suser-select: text;/);
  expect(allowed).toContain("-webkit-touch-callout: default;");
  expect(css).toContain("touch-action: pan-y");
});

test("the Artifacts reader keeps native selection while the touch chat locks the document", () => {
  const reader = touch.match(/html:has\(\.zl-transcript-frame\) \.af-document-body\b[^{]*\{([^}]*)\}/)?.[1];
  expect(reader).toBeDefined();
  expect(reader).toContain("-webkit-user-select: text;");
  expect(reader).toMatch(/\suser-select: text;/);
  expect(reader).toContain("-webkit-touch-callout: default;");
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
  for (const b of [...quick.props.children, ...rows.props.children.filter(Boolean)]) b.props.onClick();
  expect(actions).toEqual(["👍", "✅", "❤️", "👀", "👎", "reply", "copy", "select"]);
});

test("the touch menu docks above the home indicator, not over the pressed line", () => {
  const dock = css.match(/@media \(pointer: coarse\)\s*\{\s*\.ba-scrim[\s\S]*?\n\}/)[0];
  expect(dock).toContain(".ba-spotlight");
  expect(dock).toMatch(/\.ba-menu\s*\{[^}]*inset: auto [^;]*var\(--shell-bottom\)/);
  expect(dock).toMatch(/\.ba-acts\s*\{[^}]*flex-direction: row/);
});

for (const state of ["ba-held", "is-select-target"]) {
  test(`${state} lifts only the user body, never the full-width row`, () => {
    const rules = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)]
      .filter(([, selector]) => selector.includes(`.${state}`));
    const body = rules.find(([, selector]) =>
      selector.includes('[data-bubble="user"]') && selector.trim().endsWith(".zl-user-body::before"));
    expect(body).toBeDefined();
    expect(body[2]).toContain("background: var(--zl-hi)");
    expect(body[2]).toContain("box-shadow: var(--zl-rim-2)");
    expect(body[2]).toContain("border-radius: inherit");
    for (const [, selector, declarations] of rules) {
      if (selector.includes('[data-bubble="assistant"]') || selector.includes('.zl-user-body')) continue;
      expect(declarations).not.toMatch(/background(?:-color)?:|box-shadow:/);
    }
  });
}

test("touch hides only gesture-backed foot actions, not the timestamp or keyboard access", () => {
  const touchFoot = css.split("@media (pointer: coarse), (hover: none)")[1].split("\n}")[0];
  expect(touchFoot).toContain("[data-bubble] :is(.zl-user-sep, .zl-foot-sep) { display: none; }");
  expect(touchFoot).toMatch(/\[data-bubble\] :is\(\.zl-user-rail, \.zl-foot-acts\):not\(:focus-within\)[^}]*clip-path: inset\(50%\)/);
  expect(touchFoot).not.toMatch(/zl-foot-time|zl-user-hhmm|ba-pills/);
});
