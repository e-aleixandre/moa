import { hash } from "./avatar-identity.js";

// faceMotion — the one clock every animated owner face shares.
//
// WHY AN EVENT SCHEDULER AND NOT KEYFRAMES. A face spends >95% of its life
// holding still: it blinks for ~150 ms every few seconds and moves its gaze
// every couple of seconds. Infinite CSS keyframes would keep the compositor
// producing frames for every face all the time, and a per-frame rAF loop would
// wake the main thread 60 times a second for nothing. Here there is ONE
// setTimeout, armed to the next event due across every visible face; the event
// flips a class or a few custom properties and CSS transitions do the tween.
// Between events nothing animates and no frame is rendered.
//
// DETERMINISM. Everything is seeded from the owner's codebase_key through the
// avatar's own FNV hash (with a seed of its own, so personality does not march
// in lockstep with shape or colour). Same owner → same personality → the same
// sequence of blinks and glances on every load and every machine. Real time
// only decides WHEN the next step of that sequence plays.

const PERSONALITY_SEED = 0x2545f491;

export const BLINK_MS = 150;
// How long a "waiting for you" nudge holds before it springs back.
export const NUDGE_MS = 240;
// The gap between the two blinks of a double blink, counted from the moment
// the first one reopens.
export const DOUBLE_GAP_MS = 110;
// How long the pointer keeps a following face's attention after it stops
// moving; then the face goes back to its own script.
export const FOLLOW_HOLD_MS = 2000;
// Events due within this window of the one that woke the timer are played in
// the same task. Each event is a style invalidation; a page of faces firing
// them 5 ms apart paid one style recalc each. 48 ms early is invisible.
export const COALESCE_MS = 48;

// mulberry32 — tiny, fast and good enough to make a face look random; what
// matters is that it is seedable and identical on every engine.
export function mulberry32(seed) {
  let a = seed >>> 0;
  return function next() {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const round2 = (n) => Math.round(n * 100) / 100;

// A column should read as mostly still. Glances are short excursions
// followed by long rests, not a random walk; only the timing varies by owner.
export function facePersonality(seedKey) {
  const seed = hash(String(seedKey || ""), PERSONALITY_SEED);
  const r = mulberry32(seed);
  return {
    seed,
    blinkMean: Math.round(4600 + r() * 2300),
    doubleBlink: round2(0.04 + r() * 0.06),
    dwellMean: Math.round(6200 + r() * 4700),
    gazeRange: round2(0.52 + r() * 0.2),
    nudgeEvery: Math.round(8500 + r() * 3300),
  };
}

export function motionScript(p, { mode = "idle" } = {}) {
  const br = mulberry32(p.seed ^ 0xb1b1b1b1);
  const gr = mulberry32(p.seed ^ 0x6a2e1f37);
  const nr = mulberry32(p.seed ^ 0x3c6ef372);
  const working = mode === "working";
  let away = false;
  return {
    blink() {
      const delay = p.blinkMean * (working ? 1.5 : 1) * (0.55 + br());
      return { delay: Math.round(delay), double: br() < p.doubleBlink };
    },
    nudge() {
      return mode === "asks" ? Math.round(p.nudgeEvery * (0.7 + nr() * 0.6)) : null;
    },
    gaze() {
      if (mode === "asks") return null;
      away = !away;
      if (!away) return { delay: Math.round((working ? 250 : 550) + gr() * 350), gx: 0, gy: 0 };
      const delay = Math.round(p.dwellMean * (working ? 0.48 : 1) * (0.55 + gr()));
      if (working) {
        return { delay, gx: round2(gr() < 0.7 ? -0.39 : 0.21), gy: round2((gr() - 0.5) * 0.32) };
      }
      const angle = gr() * Math.PI * 2;
      return {
        delay, gx: round2(Math.cos(angle) * p.gazeRange), gy: round2(Math.sin(angle) * 0.42),
        blink: gr() < 0.3,
      };
    },
  };
}

// createFaceScheduler — the pure core, with the clock and the timer injected
// so tests can drive it without a DOM.
//
// env: { now(), setTimeout(fn, ms), clearTimeout(id), hidden?, reduced? }
export function createFaceScheduler(env) {
  const faces = new Set();
  let timer = null;
  let timerAt = Infinity;
  let frozen = false;
  let hidden = !!env.hidden;
  let systemReduced = !!env.reduced;
  let forcedReduced = false;

  const reduced = () => systemReduced || forcedReduced;
  const running = () => !frozen && !hidden && !reduced();
  const active = (f) => f.visible && running();

  // live gates CSS transitions (including going to sleep or waking up):
  // only while it is on screen and the clock is running.
  function setLive(f) {
    const v = active(f);
    if (f.live === v) return;
    f.live = v;
    f.apply({ live: v });
  }

  function endNudge(f) {
    f.nudgeEnd = Infinity;
    f.apply({ nudge: false });
  }

  function drawNudge(f, t) {
    const d = f.script.nudge();
    f.nextNudge = d == null ? Infinity : t + d;
  }

  function fireBlink(f, t, scripted) {
    f.blinking = true;
    f.blinkEnd = t + BLINK_MS;
    if (scripted) {
      f.bonus = f.nextIsDouble ? 1 : 0;
      f.nextBlink = Infinity;
    }
    f.apply({ blink: true });
  }

  function endBlink(f, t) {
    f.blinking = false;
    f.blinkEnd = Infinity;
    f.apply({ blink: false });
    if (f.bonus > 0) {
      f.bonus -= 1;
      f.nextBlink = t + DOUBLE_GAP_MS;
      f.nextIsDouble = false;
    } else if (f.nextBlink === Infinity) {
      drawBlink(f, t);
    }
  }

  function drawBlink(f, t) {
    const b = f.script.blink();
    f.nextBlink = t + b.delay;
    f.nextIsDouble = b.double;
  }

  function drawGaze(f, t) {
    const g = f.script.gaze();
    f.pending = g;
    f.nextGaze = g ? t + g.delay : Infinity;
  }

  function step(f, t, h = t) {
    if (f.blinkEnd <= h) endBlink(f, t);
    if (f.nextBlink <= h) {
      if (f.blinking) f.nextBlink = f.blinkEnd + 60;
      else fireBlink(f, t, true);
    }
    if (f.nudgeEnd <= h) endNudge(f);
    if (f.nextNudge <= h) {
      f.nudgeEnd = t + NUDGE_MS;
      f.apply({ nudge: true });
      drawNudge(f, t);
    }
    if (f.nextGaze <= h) {
      if (t < f.followUntil) {
        // The pointer has the face's attention; the script waits for it.
        f.nextGaze = f.followUntil;
      } else {
        const g = f.pending;
        f.apply({ gx: g.gx, gy: g.gy });
        if (g.blink && !f.blinking) fireBlink(f, t, false);
        drawGaze(f, t);
      }
    }
  }

  function due(f) {
    return Math.min(f.nextBlink, f.blinkEnd, f.nextGaze, f.nextNudge, f.nudgeEnd);
  }

  function clear() {
    if (timer !== null) env.clearTimeout(timer);
    timer = null;
    timerAt = Infinity;
  }

  function arm() {
    if (!running()) return clear();
    let next = Infinity;
    for (const f of faces) if (active(f)) next = Math.min(next, due(f));
    if (next === Infinity) return clear();
    if (next === timerAt && timer !== null) return;
    clear();
    timerAt = next;
    timer = env.setTimeout(run, Math.max(0, next - env.now()));
  }

  function run() {
    timer = null;
    timerAt = Infinity;
    const t = env.now();
    for (const f of faces) if (active(f)) step(f, t, t + COALESCE_MS);
    arm();
  }

  // wake resumes a face that was offscreen, paused or hidden. Whatever fell
  // due while it was away is NOT replayed — a burst of catch-up blinks on
  // scrolling back is exactly the twitch this is meant to avoid.
  function wake(f, t) {
    if (f.blinking) endBlink(f, t);
    if (f.nudgeEnd < Infinity) endNudge(f);
    if (f.nextBlink < t) drawBlink(f, t);
    // Never discard the return half of a glance. Otherwise we could hold
    // a sidelong look for an entire dwell after coming back to the app.
    if (f.nextGaze < t) {
      if (f.pending.gx === 0 && f.pending.gy === 0) f.nextGaze = t + 400;
      else drawGaze(f, t);
    }
    if (f.nextNudge < t) drawNudge(f, t);
  }

  function wakeAll() {
    const t = env.now();
    for (const f of faces) if (active(f)) wake(f, t);
    for (const f of faces) setLive(f);
    arm();
  }

  function settle(resetGaze) {
    for (const f of faces) {
      if (f.blinking) {
        f.blinking = false;
        f.blinkEnd = Infinity;
        f.apply({ blink: false });
      }
      if (f.nudgeEnd < Infinity) endNudge(f);
      setLive(f);
      if (resetGaze) f.apply({ gx: 0, gy: 0 });
    }
  }

  function setMode(change) {
    const wasRunning = running();
    const wasReduced = reduced();
    change();
    if (reduced() && !wasReduced) settle(true);
    if (!running() && wasRunning) {
      clear();
      if (!reduced()) settle(false);
    } else if (running() && !wasRunning) wakeAll();
  }

  return {
    // register takes { seedKey | personality, mode, follow, apply } and returns
    // the face's handle. A face starts invisible: the IntersectionObserver (or
    // the test) says when it is on screen.
    register(spec) {
      const personality = spec.personality || facePersonality(spec.seedKey);
      const f = {
        spec,
        personality,
        script: motionScript(personality, { mode: spec.mode }),
        apply: spec.apply,
        follow: !!spec.follow,
        visible: false,
        blinking: false,
        blinkEnd: Infinity,
        nextBlink: Infinity,
        nextIsDouble: false,
        bonus: 0,
        nextGaze: Infinity,
        pending: null,
        followUntil: -Infinity,
        nextNudge: Infinity,
        nudgeEnd: Infinity,
        live: false,
      };
      const t = env.now();
      // Closed eyes still observe visibility for CSS state transitions,
      // but have no scheduled events and never arm a timer.
      if (spec.mode !== "saved" && spec.mode !== "error") {
        drawBlink(f, t);
        drawGaze(f, t);
        drawNudge(f, t);
      }
      faces.add(f);
      const handle = {
        face: f,
        setVisible(v) {
          if (f.visible === !!v) return;
          f.visible = !!v;
          if (f.visible && running()) wake(f, env.now());
          if (!f.visible && f.nudgeEnd < Infinity) endNudge(f);
          setLive(f);
          arm();
        },
        // look points the face at something (the pointer) for FOLLOW_HOLD_MS.
        look(gx, gy) {
          if (!active(f) || !f.follow) return false;
          f.followUntil = env.now() + FOLLOW_HOLD_MS;
          f.apply({ gx, gy });
          arm();
          return true;
        },
        unregister() {
          faces.delete(f);
          arm();
        },
      };
      arm();
      return handle;
    },
    setFrozen(v) { setMode(() => { frozen = !!v; }); },
    setHidden(v) { setMode(() => { hidden = !!v; }); },
    setSystemReduced(v) { setMode(() => { systemReduced = !!v; }); },
    setForcedReduced(v) { setMode(() => { forcedReduced = !!v; }); },
    isRunning: running,
    isReduced: reduced,
    // followers are the faces the pointer may steer right now; the DOM glue
    // listens to the pointer only while there is at least one.
    followers() {
      const out = [];
      for (const f of faces) if (f.follow && active(f)) out.push(f);
      return out;
    },
    size: () => faces.size,
    timerArmed: () => timer !== null,
  };
}

/* ── The DOM glue ─────────────────────────────────────────────────────────
   One scheduler per document, created on first use, with ONE of each
   listener: an IntersectionObserver for every face, visibilitychange, the
   reduced-motion query, and a pointermove that only exists while a visible
   following face does. */

let shared = null;

// Tests build the DOM glue against a fake window; this lets each one start
// from a fresh singleton.
export function __resetFaceMotionForTests() {
  shared = null;
}

export function faceMotion() {
  if (shared) return shared;
  if (typeof window === "undefined") return null;

  const rm = window.matchMedia?.("(prefers-reduced-motion: reduce)");
  const fine = window.matchMedia?.("(pointer: fine)");
  const listeners = new Set();
  const core = createFaceScheduler({
    now: () => performance.now(),
    setTimeout: (fn, ms) => window.setTimeout(fn, ms),
    clearTimeout: (id) => window.clearTimeout(id),
    hidden: document.hidden,
    reduced: !!rm?.matches,
  });
  const notify = () => { for (const fn of listeners) fn(); syncPointer(); };

  // A hidden tab has no visible faces, so it has no reason to keep the
  // pointer listener either.
  document.addEventListener("visibilitychange", () => { core.setHidden(document.hidden); syncPointer(); });
  rm?.addEventListener?.("change", (e) => { core.setSystemReduced(e.matches); notify(); });

  const byEl = new Map();
  const io = typeof IntersectionObserver === "function"
    ? new IntersectionObserver((entries) => {
      for (const e of entries) byEl.get(e.target)?.setVisible(e.isIntersecting);
      syncPointer();
    })
    : null;

  let px = 0;
  let py = 0;
  let raf = 0;
  let listening = false;
  function frame() {
    raf = 0;
    for (const f of core.followers()) {
      const r = f.spec.el.getBoundingClientRect();
      const dx = px - (r.left + r.width / 2);
      const dy = py - (r.top + r.height / 2);
      const d = Math.hypot(dx, dy);
      // Full deflection a few face-widths away; close to the face the eyes
      // ease back towards you instead of snapping across it.
      const k = d < 1 ? 0 : Math.min(1, d / (r.width * 2 + 120));
      const handle = byEl.get(f.spec.el);
      handle?.look(d < 1 ? 0 : (dx / d) * k, d < 1 ? 0 : (dy / d) * k);
    }
  }
  function onMove(e) {
    px = e.clientX;
    py = e.clientY;
    if (!raf) raf = requestAnimationFrame(frame);
  }
  function syncPointer() {
    const want = !!fine?.matches && core.followers().length > 0;
    if (want && !listening) window.addEventListener("pointermove", onMove, { passive: true });
    if (!want && listening) window.removeEventListener("pointermove", onMove);
    listening = want;
  }

  shared = {
    core,
    register(spec) {
      const handle = core.register(spec);
      byEl.set(spec.el, handle);
      if (io) io.observe(spec.el);
      else handle.setVisible(true);
      return () => {
        io?.unobserve(spec.el);
        byEl.delete(spec.el);
        handle.unregister();
        syncPointer();
      };
    },
    setFrozen(v) { core.setFrozen(v); notify(); },
    setForcedReduced(v) { core.setForcedReduced(v); notify(); },
    isReduced: () => core.isReduced(),
    subscribe(fn) { listeners.add(fn); return () => listeners.delete(fn); },
  };
  return shared;
}
