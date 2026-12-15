import { test, expect, beforeEach, afterEach } from 'bun:test';
import { playNotificationBeep } from './notifications.js';

let ctxs, opts;
class FakeCtx {
  constructor() {
    this.state = opts.state || 'running';
    this.closed = 0;
    this.currentTime = 0;
    this.destination = {};
    ctxs.push(this);
    if (opts.throwOnCreate) throw new Error('boom');
  }
  resume() {
    if (opts.resume === 'reject') return Promise.reject(new Error('no'));
    if (opts.resume === 'hang') return new Promise(() => {});
    if (opts.resume === 'ok') this.state = 'running';
    return Promise.resolve();
  }
  createOscillator() {
    if (opts.throwOnNodes) throw new Error('nodes');
    const o = { frequency: {}, connect() {}, start() {}, stop() {} };
    this.osc = o;
    return o;
  }
  createGain() {
    const f = () => {};
    return { gain: { setValueAtTime: f, exponentialRampToValueAtTime: f }, connect: f };
  }
  close() { this.closed++; this.state = 'closed'; return Promise.resolve(); }
}

const realWindow = globalThis.window;
const tick = (ms = 0) => new Promise(r => setTimeout(r, ms));

beforeEach(() => {
  ctxs = [];
  opts = {};
  globalThis.window = { AudioContext: FakeCtx };
});
afterEach(async () => {
  await tick(1100); // let any safety timer clear the module's in-flight flag
  globalThis.window = realWindow;
});

test('normal beep closes its context when it ends', async () => {
  playNotificationBeep();
  await tick();
  expect(ctxs.length).toBe(1);
  expect(ctxs[0].closed).toBe(0);
  ctxs[0].osc.onended();
  expect(ctxs[0].closed).toBe(1);
});

test('closes via the safety timer when onended never fires', async () => {
  playNotificationBeep();
  await tick(1100);
  expect(ctxs[0].closed).toBe(1);
});

test('closes the context when node creation throws', async () => {
  opts.throwOnNodes = true;
  playNotificationBeep();
  await tick();
  expect(ctxs[0].closed).toBe(1);
});

test('closes the context when resume() rejects', async () => {
  opts.state = 'suspended';
  opts.resume = 'reject';
  playNotificationBeep();
  await tick();
  expect(ctxs[0].closed).toBe(1);
});

test('closes a context that stays suspended after resume()', async () => {
  opts.state = 'suspended';
  opts.resume = 'noop';
  playNotificationBeep();
  await tick();
  expect(ctxs[0].closed).toBe(1);
});

test('closes a context whose resume() never settles', async () => {
  opts.state = 'suspended';
  opts.resume = 'hang';
  playNotificationBeep();
  await tick(1100);
  expect(ctxs[0].closed).toBe(1);
});

test('a burst of calls opens one context at a time', async () => {
  playNotificationBeep();
  playNotificationBeep();
  playNotificationBeep();
  await tick();
  expect(ctxs.length).toBe(1);
  ctxs[0].osc.onended();
  playNotificationBeep();
  expect(ctxs.length).toBe(2);
  await tick();
  ctxs[1].osc.onended();
});
