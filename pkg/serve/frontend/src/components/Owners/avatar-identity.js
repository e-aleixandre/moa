// The identity contract is shared with pkg/owner/avatar.go. Only the client
// knows how the stored shape, colour and tone look.

// DEFAULT_AVATAR_SHAPES is the pool the deterministic default hashes over, and
// it must never change: the default is `hash % length`, so appending to it
// would silently re-face every owner that never chose one. Shapes added later
// are selectable only (AVATAR_SHAPES), never part of the pool. Both lists are
// pkg/owner/avatar.go's DefaultAvatarShapes / AvatarShapes, in that order.
export const DEFAULT_AVATAR_SHAPES = ["circle", "squircle", "blob", "hexagon", "drop", "pill"];
export const AVATAR_SHAPES = [
  ...DEFAULT_AVATAR_SHAPES, "triangle", "cloud", "flower", "ghost", "bean", "diamond", "shield", "bell",
];

// The paper colour is measured at the middle of the sheet. Use this same
// colour for the picker's chips and its distance between proposed faces.
// IDs (including the implicit deep) are the closed lists in pkg/owner/avatar.go.
export const AVATAR_COLORS = [
  { id: "peach", hue: 56 },
  { id: "mauve", hue: 314 },
  { id: "sage", hue: 124 },
  { id: "sky", hue: 198 },
  { id: "azure", hue: 242 },
  { id: "rose", hue: 345 },
  { id: "mint", hue: 163 },
  { id: "lilac", hue: 278 },
];

export const AVATAR_TONES = ["deep", "dark", "pale"];
const PAPER = { deep: [0.81, 0.125], dark: [0.716, 0.143], pale: [0.883, 0.083] };

export function avatarTone(tone) {
  return AVATAR_TONES.includes(tone) ? tone : "deep";
}

export function bodyOklch(colorId, tone) {
  return [...PAPER[avatarTone(tone)], avatarColor(colorId).hue];
}

// RENAMED_COLORS is pkg/owner/avatar.go's `renamedAvatarColors`: an id that
// left the list maps onto the surviving colour nearest the hue that owner
// already had, so its face changes as little as the change allows.
const RENAMED_COLORS = { sand: "sage" };

const COLOR_BY_ID = new Map(AVATAR_COLORS.map((c) => [c.id, c]));

// avatarColor is the palette entry for an id, falling back to the first so a
// drawing never has no colour.
export function avatarColor(id) {
  return COLOR_BY_ID.get(id) || AVATAR_COLORS[0];
}

// Pliegue's paper cuts. Stored IDs are stable, not names of SVG paths: in
// particular the old blob and bean now pick a bubble and a heart. One-to-one
// means no two existing identities collapse, even in an older client.
export const SHAPE_PATHS = {
  circle: "M16 1.5a14.5 14.5 0 1 1 0 29 14.5 14.5 0 0 1 0-29Z",
  squircle: "M16 1C27.5 1 31 4.5 31 16S27.5 31 16 31 1 27.5 1 16 4.5 1 16 1Z",
  blob: "M2 14C2 6 8 2 16 2S31 6 31 15 24 28 16 28Q13 28 10 27L4 30Q1 31 2 28L4 22Q2 19 2 14Z",
  hexagon: "M13 2.2Q16 .6 19 2.2L27.4 7Q30 8.5 30 11.6V20.4Q30 23.5 27.4 25L19 29.8Q16 31.4 13 29.8L4.6 25Q2 23.5 2 20.4V11.6Q2 8.5 4.6 7Z",
  drop: "M14 2Q16 0 18 2C23 7 29 10 29 18A13 13 0 0 1 3 18C3 10 9 7 14 2Z",
  pill: "M12 5h8a11 11 0 0 1 0 22h-8a11 11 0 0 1 0-22Z",
  triangle: "M10 5Q16 -1 22 5L30 20Q34 30 24 30H8Q-2 30 2 20Z",
  cloud: "M8 28A7 7 0 0 1 7 14 9 9 0 0 1 24.9 12.2 8 8 0 0 1 23 28Z",
  flower: "M9 6C11 -1 21 -1 23 6C31 4 35 14 29 19C33 26 24 33 16 28C8 33 -1 26 3 19C-3 14 1 4 9 6Z",
  ghost: "M16 2C24 2 29 8 29 16V27Q29 31 26 29L24 27.5Q22.5 26.4 21 27.6L18 30Q16 31.4 14 30L11 27.6Q9.5 26.4 8 27.5L6 29Q3 31 3 27V16C3 8 8 2 16 2Z",
  bean: "M16 7C8 -2 0 5 1 14Q2 21 13 29Q16 31 19 29Q30 21 31 14C32 5 24 -2 16 7Z",
  diamond: "M12 3Q16 -1 20 3L29 12Q33 16 29 20L20 29Q16 33 12 29L3 20Q-1 16 3 12Z",
  shield: "M3 9Q3 3 9 3H23Q29 3 29 9V15C29 22 23 28 16 31C9 28 3 22 3 15Z",
  bell: "M3 6Q3 0 7 3L12 7Q16 6 20 7L25 3Q29 0 29 6L30 18C30 26 24 30 16 30S2 26 2 18Z",
};

// The face complements the row's words. Unread is news, not an expression.
export const AVATAR_EYE_STATES = ["idle", "working", "asks", "error", "saved"];

export function eyeStateFor(state) {
  if (state === "running") return "working";
  if (state === "permission") return "asks";
  return AVATAR_EYE_STATES.includes(state) ? state : "idle";
}

/* ── Deterministic default ──────────────────────────────────────────────
   A new owner must already look like itself before anyone picks anything, and
   the same project must land on the same mark on every machine. Hashed from
   `codebase_key` (the backend's own identity for a project, shared by every
   worktree of a repository) rather than from the name, so renaming an owner
   does not change its face. Two independent hashes, or shape and colour would
   march in lockstep and the 48 combinations would collapse to 8.

   FNV-1a with a final avalanche, and it is pkg/owner/avatar.go's hash byte for
   byte: the server sends `avatar` on every owner, but this has to agree with
   it anyway, because a server of an older build sends none and both sides then
   compute the face themselves. The finalizer is not decoration — with the
   plain `h*31 + c` it replaced, "winerim-backend" and "winerim-web" (the exact
   pair the mark exists to tell apart) hashed to the same shape AND the same
   colour, because both axes read low bits that the seed barely reaches. */
export function hash(text, seed) {
  let h = seed >>> 0;
  const s = String(text || "");
  for (let i = 0; i < s.length; i++) {
    h = (h ^ s.charCodeAt(i)) >>> 0;
    h = Math.imul(h, 16777619) >>> 0;
  }
  h = (h ^ (h >>> 16)) >>> 0;
  h = Math.imul(h, 2246822507) >>> 0;
  h = (h ^ (h >>> 13)) >>> 0;
  return h;
}

export function defaultAvatar(codebaseKey) {
  return {
    shape: DEFAULT_AVATAR_SHAPES[hash(codebaseKey, 2166136261) % DEFAULT_AVATAR_SHAPES.length],
    color: AVATAR_COLORS[hash(codebaseKey, 5381) % AVATAR_COLORS.length].id,
  };
}

// ownerAvatar reads the owner's chosen `avatar:{shape,color}` (additive in
// owner.json) and falls back to the deterministic default. One function, so
// every surface that draws an owner agrees about its face.
export function ownerAvatar(owner) {
  const fallback = defaultAvatar(owner?.codebase_key || owner?.name);
  const shape = AVATAR_SHAPES.includes(owner?.avatar?.shape) ? owner.avatar.shape : fallback.shape;
  const stored = owner?.avatar?.color;
  const color = COLOR_BY_ID.has(stored)
    ? stored
    : (RENAMED_COLORS[stored] || fallback.color);
  return { shape, color, tone: avatarTone(owner?.avatar?.tone) };
}

// storedAvatar is what a client sends: the default tone is left out, so an
// owner.json only grows a `tone` when one was actually chosen.
export function storedAvatar({ shape, color, tone }) {
  return avatarTone(tone) === "deep" ? { shape, color } : { shape, color, tone };
}

/* ── New owner's proposal: a face nobody has yet ─────────────────────────
   The deterministic default is a hash, and a hash repeats: with a dozen
   owners it had already drawn three mauve drops. New owner therefore proposes
   a combination no existing owner uses, preferring the ones that stand
   furthest from ALL of them: for each candidate, its distance to the nearest
   existing face (a different shape counts 1; the body colours, tone
   included, count their OKLab distance, saturating at 1 from ΔE 0.12 — the
   gap between two hues nobody confuses). Highest nearest-distance wins; ties
   go to the one furthest from the rest in total, then to a hash of the
   folder, so the proposal is stable while the dialog is open and differs
   from one project to the next. It is only a proposal: the user can change
   any axis. With no owners yet, or with every combination taken, it is
   today's default. */
const bodyLab = (a) => {
  const [l, c, h] = bodyOklch(a.color, a.tone);
  const rad = (h * Math.PI) / 180;
  return [l, c * Math.cos(rad), c * Math.sin(rad)];
};
const faceDistance = (a, b) => {
  const la = bodyLab(a);
  const lb = bodyLab(b);
  const de = Math.hypot(la[0] - lb[0], la[1] - lb[1], la[2] - lb[2]);
  return (a.shape === b.shape ? 0 : 1) + Math.min(1, de / 0.12);
};
const faceKey = (a) => `${a.shape}:${a.color}:${avatarTone(a.tone)}`;

export function proposeAvatar(existing, seedKey) {
  const fallback = { ...defaultAvatar(seedKey), tone: "deep" };
  const taken = (existing || []).map((a) => ({ ...a, tone: avatarTone(a.tone) }));
  if (taken.length === 0) return fallback;
  const used = new Set(taken.map(faceKey));
  let best = null;
  for (const shape of AVATAR_SHAPES) {
    for (const { id: color } of AVATAR_COLORS) {
      for (const tone of AVATAR_TONES) {
        const c = { shape, color, tone };
        const key = faceKey(c);
        if (used.has(key)) continue;
        let near = Infinity;
        let sum = 0;
        for (const t of taken) {
          const d = faceDistance(c, t);
          near = Math.min(near, d);
          sum += d;
        }
        const score = [Math.round(near * 1000), Math.round(sum * 1000), hash(`${seedKey}|${key}`, 2166136261)];
        if (!best || score[0] > best.score[0]
          || (score[0] === best.score[0] && (score[1] > best.score[1]
            || (score[1] === best.score[1] && score[2] > best.score[2])))) {
          best = { c, score };
        }
      }
    }
  }
  return best ? best.c : fallback;
}

