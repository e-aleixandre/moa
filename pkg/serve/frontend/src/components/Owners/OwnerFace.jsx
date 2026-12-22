import { useLayoutEffect, useMemo, useRef } from "preact/hooks";
import { AVATAR_SHAPES, SHAPE_PATHS, bodyOklch, eyeStateFor } from "./avatar-identity.js";
import { facePersonality, faceMotion } from "./faceMotion.js";
import "./OwnerAvatar.css";
import "./OwnerFace.css";

// Pliegue. Each cut has its own optical centre, room for the eyes, and
// crease through x=16 (height and angle). The fold should catch one corner,
// not skim the outline or cut across the far eye as it looks down to work.
// All distances in the paper's 32-unit viewBox.
const CUTS = {
  //          cx    cy    scale   y   angle
  circle:   [16,   15.6,  1,    28,   -25],
  squircle: [16,   15.6,  1,    28,   -24],
  blob:     [16,   14.6,  1,    26,   -23],
  hexagon:  [16,   15.6,  1,    27,   -24],
  drop:     [16,   18,    1,    28,   -22],
  pill:     [16,   15,    1,    25,   -15],
  triangle: [16,   17.7,  0.94, 28,   -22],
  cloud:    [16,   18,    0.94, 27,   -19],
  flower:   [16,   15.7,  0.94, 28,   -22],
  ghost:    [16,   14.6,  1,    27,   -24],
  bean:     [16,   14.6,  0.94, 24.7, -22],
  diamond:  [16,   15.7,  0.96, 25.6, -24],
  shield:   [16,   14.4,  1,    26,   -24],
  bell:     [16,   17.2,  1,    27,   -24],
};

export function faceBodyColor(color, tone) {
  return `oklch(${bodyOklch(color, tone).join(" ")})`;
}

const round = (n) => Math.round(n * 1000) / 1000;
const limit = (n) => Math.max(-1, Math.min(1, n));

export function combineGaze(eyes, gx, gy) {
  if (eyes === "working") return [limit(0.59 + gx), limit(0.48 + gy)];
  if (eyes === "idle") return [limit(gx), limit(gy)];
  return [0, 0];
}

// Foreshorten the far eye and let the paper lean into the glance.
export function poseVars(gx, gy) {
  return {
    "--gx": round(3.1 * gx), "--gy": round(2.25 * gy),
    "--ls": round(1 + gx * 0.125), "--rs": round(1 - gx * 0.125),
    "--turn": `${round(gx * 4)}deg`,
  };
}

// The clock writes behind Preact's back. Reset even when the rendered
// style is identical (e.g. idle looking away → asks), before the next paint.
export function syncPose(el, vars) {
  for (const k in vars) el.style.setProperty(k, String(vars[k]));
}

function useFaceMotion(ref, p, eyes, follow, gaze) {
  const pose = (x, y) => poseVars(...combineGaze(eyes, x, y));
  const rest = pose(gaze?.[0] || 0, gaze?.[1] || 0);
  useLayoutEffect(() => {
    const el = ref.current;
    syncPose(el, rest);
    if (gaze) return;
    const motion = faceMotion();
    if (!motion) return;
    const off = motion.register({
      el, personality: p, mode: eyes, follow: follow && eyes === "idle",
      apply(ev) {
        if ("live" in ev) {
          if (ev.live) el.setAttribute("data-live", "");
          else el.removeAttribute("data-live");
        } else if ("blink" in ev) el.classList.toggle("is-blink", ev.blink);
        else if ("nudge" in ev) el.classList.toggle("is-nudge", ev.nudge);
        else syncPose(el, pose(ev.gx, ev.gy));
      },
    });
    return () => {
      off();
      el.classList.remove("is-blink", "is-nudge");
    };
  }, [p, eyes, follow, !!gaze]);
  return rest;
}

let faceSeq = 0;

export function OwnerFace({
  shape, color, tone, seedKey, state = "idle", size = 32, follow = false, gaze, muted = false, title,
}) {
  const cut = AVATAR_SHAPES.includes(shape) ? shape : "circle";
  const [cx, cy, scale, fold, angle] = CUTS[cut];
  const eyes = eyeStateFor(state);
  const key = seedKey ?? `${cut}:${color}`;
  const p = useMemo(() => facePersonality(key), [key]);
  const id = useMemo(() => `paper${++faceSeq}`, []);
  const ref = useRef(null);
  const rest = useFaceMotion(ref, p, eyes, follow, gaze);
  const [l, c, h] = muted ? [0.69, 0.022, 266] : bodyOklch(color, tone);
  const tiny = size <= 18;
  const back = `oklch(${0.947 + (l - 0.81) * 0.49} ${c * 0.5} ${h + 9})`;
  const width = tiny ? 4.48 : size <= 32 ? 4.12 : 3.68;
  const style = {
    width: `${size}px`, height: `${size}px`,
    "--u": `${size / 32}px`, "--cx": cx, "--cy": cy, "--eye-scale": scale,
    "--eye-width": width, "--eye-height": tiny ? 7.55 : 6.68, "--fold": `${fold}px`, "--angle": `${angle}deg`,
    "--blanket": `${cy + 4.65}px`,
    ...rest,
  };
  return (
    <span ref={ref} class={`of ow-av is-${size} is-${eyes}`} style={style}
      role={title ? "img" : undefined} aria-label={title} aria-hidden={title ? undefined : "true"}>
      <svg class="of-svg" viewBox="0 0 32 32" width={size} height={size} aria-hidden="true">
        <defs>
          <linearGradient id={id} x1=".2" y1="0" x2=".72" y2="1">
            <stop stop-color={`oklch(${l + 0.05} ${c * 0.88} ${h + 6})`} />
            <stop offset="1" stop-color={`oklch(${l - 0.05} ${c * 1.12} ${h - 8})`} />
          </linearGradient>
          {size > 32 && (
            <linearGradient id={`${id}back`} gradientUnits="userSpaceOnUse" x1="0" y1="-2" x2="0" y2="9">
              <stop stop-color={back} />
              <stop offset="1" stop-color={`oklch(${l + 0.048} ${c * 0.82} ${h})`} />
            </linearGradient>
          )}
          <clipPath id={`${id}cut`}><path d={SHAPE_PATHS[cut]} /></clipPath>
        </defs>
        <g clip-path={`url(#${id}cut)`}>
          <rect width="32" height="32" fill={`url(#${id})`} />
          <path class="of-fold" d="M-24 3 Q-7 3 0 0 T24 1 V30 H-24Z"
            fill={size > 32 ? `url(#${id}back)` : back} />
        </g>
        <g transform={`translate(${cx} ${cy}) scale(${scale})`} fill="none" stroke="currentColor"
          stroke-linejoin="round" stroke-linecap="round" stroke-width={tiny ? 2.5 : size <= 32 ? 2.2 : 1.93}>
          <path class="of-pinch" d={tiny
            ? "M-7.5 -2.9 -3 0 -7.5 2.9 M7.5 -2.9 3 0 7.5 2.9"
            : "M-6.8 -2 -3.4 0 -6.8 2 M6.8 -2 3.4 0 6.8 2"} />
          <path class="of-shut" d="M-7 -0.5q2.1 2 4.2 0 M7 -0.5q-2.1 2 -4.2 0" />
        </g>
      </svg>
      <span class="of-eye of-left" />
      <span class="of-eye of-right" />
    </span>
  );
}
