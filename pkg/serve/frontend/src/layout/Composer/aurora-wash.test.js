// aurora-wash.test.js — run with `bun test`.
//
// The composer's voice wash: a loop that follows the microphone's level, that
// must stop whenever nobody can see it, leave nothing running when the
// composer leaves the voice state, never touch the tracks it reads, and do
// nothing at all under reduced motion.
import { expect, test } from "bun:test";
import { prepareLevelContext, startAuroraWash } from "./aurora-wash.js";
import { startDictation } from './DictationStrip.jsx';

function classes() {
  const set = new Set();
  return {
    add: (c) => set.add(c),
    remove: (c) => set.delete(c),
    toggle: (c, on) => (on ? set.add(c) : set.delete(c)),
    contains: (c) => set.has(c),
  };
}

function harness({ amplitude = 0 } = {}) {
  const frames = new Map();
  let nextId = 1;
  const docListeners = new Map();
  const observers = [];
  const contexts = [];
  const stoppedTracks = [];
  const node = () => ({
    connect(target) { this.target = target; },
    disconnect() { this.target = null; },
  });
  const env = {
    document: {
      hidden: false,
      addEventListener: (t, fn) => docListeners.set(t, fn),
      removeEventListener: (t, fn) => { if (docListeners.get(t) === fn) docListeners.delete(t); },
    },
    requestAnimationFrame: (fn) => { const id = nextId++; frames.set(id, fn); return id; },
    cancelAnimationFrame: (id) => frames.delete(id),
    IntersectionObserver: class {
      constructor(cb) { this.cb = cb; this.disconnected = false; observers.push(this); }
      observe() {}
      disconnect() { this.disconnected = true; }
    },
    AudioContext: class {
      state = 'running';
      resumes = 0;
      destination = {};
      constructor() { this.closed = false; contexts.push(this); }
      createMediaStreamSource(stream) { return this.source = { ...node(), stream }; }
      createGain() { return this.silent = { ...node(), gain: { value: 1 } }; }
      createAnalyser() {
        return this.analyser = {
          ...node(),
          getFloatTimeDomainData: (buf) => {
            if (this.state !== 'running' || this.silent.target !== this.destination) return buf.fill(0);
            for (let i = 0; i < buf.length; i++) buf[i] = i % 2 ? amplitude : -amplitude;
          },
        };
      }
      resume() { this.resumes++; return Promise.resolve(); }
      close() { this.closed = true; return Promise.resolve(); }
    },
  };
  const stream = { getTracks: () => [{ stop: () => stoppedTracks.push(1) }] };
  const el = { classList: classes() };
  const body = { style: {} };
  // Runs every pending frame at `now`, the way the browser would.
  const tick = (now) => {
    const pending = [...frames.values()];
    frames.clear();
    for (const fn of pending) fn(now);
  };
  const scale = () => Number(/scaleY\(([\d.]+)\)/.exec(body.style.transform)?.[1] ?? NaN);
  return { env, stream, el, body, frames, docListeners, observers, contexts, stoppedTracks, tick, scale };
}

test("the clouds rise with the voice: a loud mic lifts them higher than a quiet one", () => {
  const measure = (amplitude) => {
    const h = harness({ amplitude });
    const stop = startAuroraWash(h.el, h.body, { getStream: () => h.stream, env: h.env });
    for (let t = 0; t <= 1000; t += 34) h.tick(t);
    const s = h.scale();
    stop();
    return s;
  };
  const quiet = measure(0);
  const loud = measure(0.2);
  expect(quiet).toBeCloseTo(0.5, 2);
  expect(loud).toBeGreaterThan(1.1);
});

test("waits for the microphone: no stream yet is silence, not an error", () => {
  const h = harness({ amplitude: 0.2 });
  let stream = null;
  const stop = startAuroraWash(h.el, h.body, { getStream: () => stream, env: h.env });
  h.tick(0);
  expect(h.contexts).toHaveLength(0);
  expect(h.scale()).toBeCloseTo(0.5, 2);
  stream = h.stream;
  h.tick(40);
  expect(h.contexts).toHaveLength(1);
  stop();
});

test("follows the live microphone when it changes, closing the old meter", () => {
  const h = harness({ amplitude: 0.1 });
  const other = { getTracks: () => [] };
  let stream = h.stream;
  const stop = startAuroraWash(h.el, h.body, { getStream: () => stream, env: h.env });
  h.tick(0);
  stream = other;
  h.tick(40);
  expect(h.contexts).toHaveLength(2);
  expect(h.contexts[0].closed).toBe(true);
  expect(h.contexts[1].closed).toBe(false);
  stream = null;
  h.tick(80);
  expect(h.contexts[1].closed).toBe(true);
  stop();
});

test("stops while the composer is off screen or the tab is hidden, and resumes", () => {
  const h = harness();
  const stop = startAuroraWash(h.el, h.body, { getStream: () => h.stream, env: h.env });
  expect(h.frames.size).toBe(1);

  h.observers[0].cb([{ isIntersecting: false }]);
  expect(h.frames.size).toBe(0);
  expect(h.el.classList.contains("is-paused")).toBe(true);

  h.observers[0].cb([{ isIntersecting: true }]);
  expect(h.frames.size).toBe(1);
  expect(h.el.classList.contains("is-paused")).toBe(false);

  h.env.document.hidden = true;
  h.docListeners.get("visibilitychange")();
  expect(h.frames.size).toBe(0);
  expect(h.el.classList.contains("is-paused")).toBe(true);

  h.env.document.hidden = false;
  h.docListeners.get("visibilitychange")();
  expect(h.frames.size).toBe(1);
  stop();
});

test("teardown leaves nothing running and never stops the capture's tracks", () => {
  const h = harness({ amplitude: 0.1 });
  const stop = startAuroraWash(h.el, h.body, { getStream: () => h.stream, env: h.env });
  h.tick(0);
  expect(h.contexts).toHaveLength(1);
  const dispatched = [...h.frames.values()];
  stop();
  expect(h.frames.size).toBe(0);
  // A frame the browser had already queued must not reschedule itself.
  for (const fn of dispatched) fn(100);
  expect(h.frames.size).toBe(0);
  expect(h.observers[0].disconnected).toBe(true);
  expect(h.docListeners.has("visibilitychange")).toBe(false);
  expect(h.contexts[0].closed).toBe(true);
  expect(h.stoppedTracks).toHaveLength(0);
});

test("reduced motion is a still picture: no loop, no audio graph, no observers", () => {
  const h = harness({ amplitude: 0.2 });
  let asked = 0;
  const stop = startAuroraWash(h.el, h.body, { getStream: () => { asked++; return h.stream; }, reduced: true, env: h.env });
  expect(h.el.classList.contains("is-still")).toBe(true);
  expect(h.frames.size).toBe(0);
  expect(h.observers).toHaveLength(0);
  expect(h.contexts).toHaveLength(0);
  expect(asked).toBe(0);
  expect(h.body.style.transform).toBeUndefined();
  stop();
  expect(h.el.classList.contains("is-still")).toBe(false);
});

// The dictation strip uses the same visibility-aware level loop as the wash.

function dictate(amplitude, reduced = false) {
  const h = harness({ amplitude });
  let now = 0;
  const timers = new Map();
  h.env.performance = { now: () => now };
  h.env.setInterval = (fn, ms) => { timers.set(ms, fn); return ms; };
  h.env.clearInterval = id => timers.delete(id);
  const path = {};
  const svg = {
    ...h.el, clientWidth: 130, style: { setProperty() {} },
    firstElementChild: { setAttribute: (name, value) => { path[name] = value; } },
    lastElementChild: { setAttribute() {} },
  };
  const clock = {};
  let stream = h.stream;
  const meter = reduced ? null : prepareLevelContext(h.env.AudioContext);
  const stop = startDictation(svg, clock, () => stream, meter, h.env);
  function advance(ms) {
    now = ms;
    h.tick(ms);
    timers.get(1000)?.();
  }
  return { ...h, clock, timers, path, advance, stop, meter, setStream(next) { stream = next; } };
}

test('dictation writes a continuous trace from actual levels, with a bounded visible history', () => {
  for (const amplitude of [0, .12]) {
    const h = dictate(amplitude);
    for (let t = 0; t <= 4000; t += 40) h.advance(t);
    expect(h.clock.textContent).toBe('0:04');
    const points = h.path.d.slice(1).split('L');
    expect(points.length).toBeGreaterThan(100);
    expect(points.length).toBeLessThan(130);
    expect(hasInk(h.path)).toBe(amplitude > 0);
    h.stop();
    h.meter.dispose();
  }
});

test('leaving dictation disconnects the graph; only the recording attempt closes its context', () => {
  const h = dictate(.1);
  h.advance(500);
  const queued = [...h.frames.values()];
  expect(h.timers.size).toBe(1);
  expect(h.contexts[0].closed).toBe(false);
  h.stop();
  h.observers[0].cb([{ isIntersecting: true }]);
  for (const fn of queued) fn(550);
  expect(h.timers.size).toBe(0);
  expect(h.frames.size).toBe(0);
  expect(h.observers[0].disconnected).toBe(true);
  expect(h.docListeners.size).toBe(0);
  const [ctx] = h.contexts;
  expect([ctx.source.target, ctx.analyser.target, ctx.silent.target]).toEqual([null, null, null]);
  expect(ctx.closed).toBe(false);
  h.meter.dispose();
  expect(ctx.closed).toBe(true);
  expect(h.stoppedTracks).toHaveLength(0);
});

test('reduced motion keeps accurate elapsed time without animation or audio analysis', () => {
  const h = dictate(.1, true);
  h.advance(64000);
  expect(h.clock.textContent).toBe('1:04');
  expect(h.frames.size).toBe(0);
  expect(h.contexts).toHaveLength(0);
  h.stop();
  expect(h.timers.size).toBe(0);
});

function hasInk(path) {
  return path.d.slice(1).split('L').some(p => Number(p.split(',')[1]) !== 17);
}

test('ink attaches to a late stream and follows replacements through one silent context', () => {
  const h = dictate(.12);
  const [ctx] = h.contexts;
  h.setStream(null);
  h.advance(500);
  expect(ctx.source).toBeUndefined();
  expect(hasInk(h.path)).toBe(false);
  h.setStream(h.stream);
  h.advance(540);
  const first = ctx.source;
  expect(first.stream).toBe(h.stream);
  expect(first.target).toBe(ctx.analyser);
  expect(ctx.analyser.target).toBe(ctx.silent);
  expect(ctx.silent.gain.value).toBe(0);
  expect(ctx.silent.target).toBe(ctx.destination);
  const other = {};
  h.setStream(other);
  h.advance(580);
  expect(first.target).toBeNull();
  expect(ctx.source.stream).toBe(other);
  expect(h.contexts).toHaveLength(1);
  expect(ctx.closed).toBe(false);
  expect(hasInk(h.path)).toBe(true);
  h.stop();
  h.meter.dispose();
});

for (const state of ['suspended', 'interrupted']) {
  test(`dictation recovers from ${state} without a second gesture or context`, () => {
    const h = dictate(.12);
    const [ctx] = h.contexts;
    ctx.state = state;
    ctx.resume = () => { ctx.state = 'running'; };
    for (let t = 0; t <= 10000; t += 40) h.advance(t);
    expect(h.clock.textContent).toBe('0:10');
    expect(hasInk(h.path)).toBe(true);
    expect(h.contexts).toHaveLength(1);
    h.stop();
    h.meter.dispose();
  });
}

test('a blocked context gets bounded retries, not one resume per frame', () => {
  const h = dictate(.12);
  const [ctx] = h.contexts;
  ctx.state = 'suspended';
  for (let t = 0; t <= 10000; t += 40) h.advance(t);
  expect(ctx.resumes).toBe(4); // tap plus three retries
  expect(hasInk(h.path)).toBe(false);
  ctx.state = 'running';
  h.advance(10040);
  ctx.state = 'interrupted';
  h.advance(10080);
  expect(ctx.resumes).toBe(5);
  h.stop();
  h.meter.dispose();
});

test('foregrounding gives a long interruption another bounded chance to resume', () => {
  const h = dictate(.12);
  const [ctx] = h.contexts;
  ctx.state = 'interrupted';
  ctx.resume = () => Promise.reject(new Error('interrupted'));
  for (let t = 0; t <= 3000; t += 40) h.advance(t);
  expect(hasInk(h.path)).toBe(false);
  h.env.document.hidden = true;
  h.docListeners.get('visibilitychange')();
  ctx.resume = () => { ctx.state = 'running'; };
  h.env.document.hidden = false;
  h.docListeners.get('visibilitychange')();
  for (let t = 9000; t <= 10000; t += 40) h.advance(t);
  expect(hasInk(h.path)).toBe(true);
  expect(h.contexts).toHaveLength(1);
  h.stop();
  h.meter.dispose();
});

test('visible dictation resumes when a long WebKit interruption ends in suspended', () => {
  const h = dictate(.12);
  const [ctx] = h.contexts;
  h.advance(0);
  ctx.state = 'interrupted';
  for (let t = 40; t <= 4000; t += 40) h.advance(t);
  expect(ctx.resumes).toBe(4); // tap and all three retries
  expect(hasInk(h.path)).toBe(false);
  ctx.state = 'suspended';
  ctx.resume = () => { ctx.resumes++; ctx.state = 'running'; };
  for (let t = 4040; t <= 10000; t += 40) h.advance(t);
  expect(ctx.resumes).toBe(5);
  expect(h.env.document.hidden).toBe(false);
  expect(hasInk(h.path)).toBe(true);
  h.stop();
  h.meter.dispose();
});

test('oscillating between interrupted and suspended cannot keep rearming retries', () => {
  const h = dictate(.12);
  const [ctx] = h.contexts;
  for (let t = 0; t <= 24000; t += 40) {
    ctx.state = Math.floor(t / 4000) % 2 ? 'suspended' : 'interrupted';
    h.advance(t);
  }
  expect(ctx.resumes).toBe(7); // tap plus at most two batches of three
  h.stop();
  h.meter.dispose();
});
