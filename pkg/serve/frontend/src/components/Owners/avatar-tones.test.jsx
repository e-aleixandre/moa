// avatar-tones.test.jsx — the six added shapes, the tone axis and New owner's
// proposal of a face nobody has.
//
// Faces are rendered as plain vnode trees (no DOM), with the hooks stubbed the
// way ActivityLedger.test.jsx does it: spread the real module first, because
// bun's mock.module is process-wide.

import { expect, mock, test } from "bun:test";
import { readFileSync } from "node:fs";

const realHooks = await import("preact/hooks");
mock.module("preact/hooks", () => ({
  ...realHooks,
  useLayoutEffect() {},
  useEffect() {},
  useState(initial) { return [initial, () => {}]; },
  useRef(initial) { return { current: initial }; },
  useMemo(factory) { return factory(); },
}));

const {
  AVATAR_COLORS, AVATAR_SHAPES, AVATAR_TONES, DEFAULT_AVATAR_SHAPES, SHAPE_PATHS, AVATAR_EYE_STATES,
  defaultAvatar, ownerAvatar, proposeAvatar, storedAvatar,
} = await import("./avatar-identity.js");
const { OwnerFace, faceBodyColor } = await import("./OwnerFace.jsx");

function nodes(node, out = []) {
  if (node == null || typeof node !== "object") return out;
  if (Array.isArray(node)) {
    for (const child of node) nodes(child, out);
    return out;
  }
  out.push(node);
  nodes(node.props?.children, out);
  return out;
}

const { OwnerAvatarFor } = await import("./OwnerAvatar.jsx");
const { OwnerIdentityPicker } = await import("./OwnerIdentityPicker.jsx");

test("all stored cuts render and stay selected under their new names", () => {
  const paths = new Set();
  for (const shape of AVATAR_SHAPES) {
    const stored = { shape, color: "sky", tone: "dark" };
    const av = ownerAvatar({ avatar: stored });
    expect(storedAvatar(av)).toEqual(stored);
    const tree = OwnerFace({ ...av, gaze: [0, 0] });
    const clip = nodes(tree).find((n) => n.type === "clipPath");
    expect(clip.props.children.props.d).toBe(SHAPE_PATHS[shape]);
    paths.add(clip.props.children.props.d);
    for (const tabbed of [false, true]) {
      const picker = OwnerIdentityPicker({ ...av, tabbed });
      const buttons = nodes(picker).filter((n) => n.props?.role === "radio" && n.props.children?.type === OwnerFace);
      expect(buttons.length).toBe(14);
      const selected = buttons.filter((n) => n.props["aria-checked"]);
      expect(selected.map((n) => n.props.children.props.shape)).toEqual([shape]);
      const label = { blob: "speech bubble", bean: "heart", bell: "cat" }[shape] || shape;
      expect(selected[0].props["aria-label"]).toBe(label);
    }
  }
  expect(paths.size).toBe(14);
});

test("every tone uses the full set of expressions, even at chip size", () => {
  for (const tone of AVATAR_TONES) {
    for (const state of AVATAR_EYE_STATES) {
      const tree = OwnerFace({ shape: "ghost", color: "peach", tone, state, size: 14, gaze: [0, 0] });
      expect(tree.props.class).toContain(`is-${state}`);
      const all = nodes(tree);
      for (const mark of ["of-pinch", "of-shut", "of-fold"]) {
        expect(all.find((n) => n.props.class === mark)?.props.d).toStartWith("M");
      }
      expect(all.filter((n) => n.props.class?.startsWith("of-eye ")).length).toBe(2);
    }
  }
});

test("only an owner's own error splits the row's shared asks state; calls override it", () => {
  const expr = (session_state, state) => OwnerAvatarFor({ owner: { session_state }, state }).props.state;
  expect(expr("error", undefined)).toBe("error");
  expect(expr("permission", "asks")).toBe("asks");
  expect(expr("error", "asks")).toBe("error");
  expect(expr("error", "idle")).toBe("idle");
  expect(expr("error", "working")).toBe("working");
});

test("tone chips use the paper palette; an absent or unknown tone is deep", () => {
  const chips = new Set();
  for (const { id, hue } of AVATAR_COLORS) {
    expect(faceBodyColor(id)).toBe(`oklch(0.81 0.125 ${hue})`);
    expect(faceBodyColor(id, "deep")).toBe(faceBodyColor(id));
    expect(faceBodyColor(id, "neon")).toBe(faceBodyColor(id));
    for (const tone of AVATAR_TONES) chips.add(faceBodyColor(id, tone));
  }
  expect(chips.size).toBe(24);
  expect(ownerAvatar({ codebase_key: "g", avatar: { shape: "drop", color: "mauve" } }))
    .toEqual({ shape: "drop", color: "mauve", tone: "deep" });
  expect(ownerAvatar({ codebase_key: "g", avatar: { shape: "bell", color: "mauve", tone: "pale" } }).tone).toBe("pale");
  expect(ownerAvatar({ codebase_key: "g", avatar: { shape: "bell", color: "mauve", tone: "neon" } }).tone).toBe("deep");
  // Only a chosen tone is sent, so owner.json does not grow for the rest.
  expect(storedAvatar({ shape: "drop", color: "mauve", tone: "deep" })).toEqual({ shape: "drop", color: "mauve" });
  expect(storedAvatar({ shape: "drop", color: "mauve", tone: "dark" })).toEqual({ shape: "drop", color: "mauve", tone: "dark" });
});

// The seven owners the owner has today.
const TODAY = [
  { shape: "triangle", color: "sky" }, { shape: "drop", color: "mauve" }, { shape: "cloud", color: "azure" },
  { shape: "circle", color: "mint" }, { shape: "blob", color: "peach" }, { shape: "hexagon", color: "mauve" },
  { shape: "pill", color: "rose" },
];
const key = (a) => `${a.shape}:${a.color}:${a.tone || "deep"}`;

test("New owner proposes a face no owner wears, far from all of them, and stable", () => {
  const p = proposeAvatar(TODAY, "winerim-web");
  expect(TODAY.map(key)).not.toContain(key(p));
  expect(AVATAR_SHAPES).toContain(p.shape);
  expect(AVATAR_TONES).toContain(p.tone);
  // Far from everyone: a shape nobody has.
  expect(TODAY.map((a) => a.shape)).not.toContain(p.shape);
  expect(proposeAvatar(TODAY, "winerim-web")).toEqual(p);

  // Owner after owner, each proposal stays free.
  const all = [...TODAY];
  for (let i = 0; i < 40; i++) {
    const next = proposeAvatar(all, `p${i}`);
    expect(all.map(key)).not.toContain(key(next));
    all.push(next);
  }
});

test("with no owners, or every combination taken, it is today's default", () => {
  expect(proposeAvatar([], "facturas-api")).toEqual({ ...defaultAvatar("facturas-api"), tone: "deep" });
  const every = [];
  for (const shape of AVATAR_SHAPES) {
    for (const { id: color } of AVATAR_COLORS) for (const tone of AVATAR_TONES) every.push({ shape, color, tone });
  }
  expect(every.length).toBe(14 * 8 * 3);
  expect(proposeAvatar(every, "facturas-api")).toEqual({ ...defaultAvatar("facturas-api"), tone: "deep" });
  expect(DEFAULT_AVATAR_SHAPES).toContain(defaultAvatar("facturas-api").shape);
});

test("New owner seeds its picker from the proposal over the owners it has", () => {
  const src = readFileSync(new URL("./Owners.jsx", import.meta.url), "utf8");
  expect(src).toContain("proposeAvatar((ownerList || []).map(ownerAvatar), folderKey)");
  expect(src).toContain("avatar: storedAvatar(avatar)");
  expect(src).toContain("onTone={(tone) => setChosenAvatar({ ...avatar, tone })}");
});

test("raw owners outside the sidebar keep an unanswered question ahead of an error", () => {
  const owner = { session_state: "error", open_question_ids: ["q"] };
  for (const state of [undefined, "asks", "error"]) {
    expect(OwnerAvatarFor({ owner, state }).props.state).toBe("asks");
  }
  expect(OwnerAvatarFor({ owner, state: "working" }).props.state).toBe("working");
  expect(OwnerAvatarFor({ owner, state: "idle" }).props.state).toBe("idle");
});

test("raw error faces also see prompts held only by the live session", async () => {
  const { setState, store } = await import("../../data/store.js");
  const { sessions } = store.get();
  const owner = { session_id: "atlas", session_state: "error" };
  try {
    for (const prompt of [{ pendingPerm: {} }, { pendingAsk: {} }, { questionIds: ["q"] }]) {
      setState({ sessions: { ...sessions, atlas: { state: "error", ...prompt } } });
      expect(OwnerAvatarFor({ owner }).props.state).toBe("asks");
      expect(OwnerAvatarFor({ owner, state: "asks" }).props.state).toBe("asks");
    }
  } finally {
    setState({ sessions });
  }
});
