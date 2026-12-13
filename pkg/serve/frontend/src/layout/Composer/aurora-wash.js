// aurora-wash.js — the ambient wash under the composer while the voice is
// live on a call. The DOM and the CSS are ComposerAurora's;
// this is the part that moves them, kept free of Preact so it can be tested
// with a fake environment.
//
// Cost rules, measured in the design lab (?view=composer-wave on
// design/composer-wave): the clouds drift on CSS keyframes, which the
// compositor runs; JavaScript only sets one transform and one opacity, at most
// 30 times a second. Everything stops while the tab is hidden or the composer
// is off screen, and reduced motion is a still picture with no loop and no
// audio graph at all.

const FRAME_MS = 1000 / 30;
// Speech RMS sits around 0.02-0.2; the square root lifts the quiet end.
const NOISE_FLOOR = 0.004;
const GAIN = 7;
const ATTACK_S = 0.05;
const RELEASE_S = 0.35;

function resume(ctx) {
  // Never wait on WebKit: resume can reject or stay pending through an interruption.
  try { ctx.resume()?.catch(() => {}); } catch { /* metering is optional */ }
}

export function prepareLevelContext(AudioContextCtor = globalThis.AudioContext || globalThis.webkitAudioContext) {
  if (!AudioContextCtor) return null;
  try {
    const context = new AudioContextCtor();
    resume(context);
    return {
      context,
      dispose() {
        try { context.close()?.catch(() => {}); } catch { /* already closed */ }
      },
    };
  } catch { return null; }
}

// Borrow the context and the mic. Replacing the stream must not close the
// context unlocked by the tap, or stop any of the recorder's tracks.
export function createLevelMeter(stream, ctx) {
  if (!stream || !ctx) return null;
  let source, analyser, silent;
  function dispose() {
    source?.disconnect();
    analyser?.disconnect();
    silent?.disconnect();
  }
  try {
    source = ctx.createMediaStreamSource(stream);
    analyser = ctx.createAnalyser();
    analyser.fftSize = 512;
    // Keep WebKit pulling samples after an interruption, without mic playback.
    silent = ctx.createGain();
    silent.gain.value = 0;
    source.connect(analyser);
    analyser.connect(silent);
    silent.connect(ctx.destination);
    const buf = new Float32Array(analyser.fftSize);
    let retries = 0, retryAt = 0;
    let previousState, rearmed = false;
    function resetRetries() {
      previousState = undefined;
      rearmed = false;
      retries = 0;
      retryAt = 0;
    }
    return {
      resetRetries,
      read(now) {
        const state = ctx.state;
        if (state !== 'running') {
          // WebKit can end an interruption in suspended without hiding the page.
          // Allow one more batch, not an endless loop if the states oscillate.
          if (!rearmed && previousState === 'interrupted' && state === 'suspended') {
            rearmed = true;
            retries = 0;
            retryAt = 0;
          }
          previousState = state;
          if (state !== 'closed' && retries < 3 && now >= retryAt) {
            resume(ctx);
            retries++;
            retryAt = now + 500 * retries;
          }
          return 0;
        }
        resetRetries();
        analyser.getFloatTimeDomainData(buf);
        let sum = 0;
        for (let i = 0; i < buf.length; i++) sum += buf[i] * buf[i];
        const rms = Math.sqrt(sum / buf.length);
        return Math.min(1, Math.sqrt(Math.max(0, rms - NOISE_FLOOR) * GAIN));
      },
      dispose,
    };
  } catch {
    dispose();
    return null;
  }
}

function defaultEnv() {
  const g = globalThis;
  return {
    document: g.document,
    requestAnimationFrame: g.requestAnimationFrame?.bind(g),
    cancelAnimationFrame: g.cancelAnimationFrame?.bind(g),
    IntersectionObserver: g.IntersectionObserver,
    AudioContext: g.AudioContext || g.webkitAudioContext,
  };
}

// startAuroraWash animates `el` (the wash) and its `body` (the clouds' parent)
// from the voice level of getStream()'s microphone. Returns the teardown.
export function startAuroraWash(el, body, { getStream, reduced = false, env = defaultEnv() } = {}) {
  if (reduced) {
    el.classList.add('is-still');
    return () => el.classList.remove('is-still');
  }

  return startLevelLoop(el, {
    getStream, env, attack: ATTACK_S, release: RELEASE_S,
    paint(level) {
      body.style.transform = `scaleY(${(0.5 + 0.8 * level).toFixed(3)})`;
      body.style.opacity = (0.5 + 0.5 * level).toFixed(3);
    },
  });
}

// Both the call wash and dictation ink follow the same live stream lifecycle.
export function startLevelLoop(el, { getStream, context, paint, attack, release, env = defaultEnv() }) {
  const { document: doc, requestAnimationFrame: raf, cancelAnimationFrame: caf } = env;
  let frame = 0;
  let lastDraw = -Infinity;
  let lastTick = 0;
  let level = 0;
  // Calls own a context per stream. Dictation lends us its prepared context.
  let owned = null;
  let meter = null;
  let meterStream = null;
  let onScreen = true;
  let stopped = false;

  const draw = (now) => {
    frame = 0;
    if (stopped) return;
    frame = raf(draw);
    if (now - lastDraw < FRAME_MS - 2) return;
    const dt = Math.min(0.1, lastTick ? (now - lastTick) / 1000 : FRAME_MS / 1000);
    lastDraw = lastTick = now;
    const stream = getStream?.() || null;
    if (stream !== meterStream) {
      meter?.dispose();
      owned?.dispose();
      owned = stream && !context ? prepareLevelContext(env.AudioContext) : null;
      meter = createLevelMeter(stream, context || owned?.context);
      meterStream = stream;
    }
    const target = meter ? meter.read(now) : 0;
    const k = 1 - Math.exp(-dt / (target > level ? attack : release));
    level += (target - level) * k;
    paint(level, now);
  };

  const running = () => frame !== 0;
  const sync = () => {
    if (stopped) return;
    const visible = onScreen && !doc?.hidden;
    el.classList.toggle('is-paused', !visible);
    if (visible && !running() && raf) {
      // A long interruption may have exhausted retries before we went hidden.
      meter?.resetRetries();
      lastTick = 0;
      frame = raf(draw);
    } else if (!visible && running()) {
      caf?.(frame);
      frame = 0;
    }
  };

  const io = env.IntersectionObserver
    ? new env.IntersectionObserver((entries) => {
      onScreen = entries[entries.length - 1].isIntersecting;
      sync();
    })
    : null;
  io?.observe(el);
  doc?.addEventListener?.('visibilitychange', sync);
  sync();

  return () => {
    stopped = true;
    if (frame) caf?.(frame);
    frame = 0;
    io?.disconnect();
    doc?.removeEventListener?.('visibilitychange', sync);
    meter?.dispose();
    owned?.dispose();
    meter = null;
  };
}
