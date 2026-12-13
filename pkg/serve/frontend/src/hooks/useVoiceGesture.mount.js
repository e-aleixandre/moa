import { expect } from 'bun:test';
import { h, render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../testing/mini-dom.js';
import { prepareDictationMeter } from '../layout/Composer/DictationStrip.jsx';
import { useVoiceGesture } from './useVoiceGesture.js';

installMiniDom();
const root = document.createElement('div');
const drafts = { A: 'first', B: 'second' };
let now = 0, recorder, voice, request;
Date.now = () => now;
const contexts = [], events = [];
globalThis.AudioContext = class {
  constructor() { contexts.push(this); events.push('create'); this.closes = 0; }
  resume() { events.push('resume'); return new Promise(() => {}); }
  close() { this.closes++; return Promise.resolve(); }
};
navigator.mediaDevices = { getUserMedia: async () => {
  const track = { stop() { this.stopped = true; } };
  return { track, getTracks: () => [track] };
} };
globalThis.MediaRecorder = class {
  constructor(stream) { this.stream = stream; recorder = this; }
  start() { this.state = 'recording'; }
  stop() { this.state = 'inactive'; }
};
// Deliberately resolve even after abort to exercise stale response handling.
globalThis.fetch = (_, { signal }) => new Promise(resolve => {
  request = { signal, resolve: () => resolve(Response.json({ text: ' from A' })) };
});
function Host({ sessionId }) {
  voice = useVoiceGesture({ sessionId, prepareMeter: prepareDictationMeter, onTranscript: text => { drafts[sessionId] += ` ${text}`; } });
  return null;
}
const show = sessionId => act(() => render(h(Host, { sessionId }), root));
const tap = () => act(async () => { voice.handlers.onClick(); });
const idle = () => expect([voice.recording, voice.transcribing, voice.finishing]).toEqual([false, false, false]);
const scenario = process.argv[2];
show('A');
if (scenario.startsWith('opening:')) {
  const getMic = navigator.mediaDevices.getUserMedia;
  let resolve, reject;
  navigator.mediaDevices.getUserMedia = () => {
    events.push('getUserMedia');
    return new Promise((ok, fail) => { resolve = ok; reject = fail; });
  };
  act(() => {
    voice.handlers.onClick();
    expect(events).toEqual(['create', 'resume', 'getUserMedia']);
  });
  expect(voice.capturing).toBe(false);
  expect(voice.getStream()).toBeNull();
  const first = contexts[0];
  expect(first.closes).toBe(0);
  if (scenario === 'opening: denied') {
    await act(async () => {
      reject(new DOMException('Denied', 'NotAllowedError'));
      await new Promise(resolve => setImmediate(resolve)); // permission query
    });
    idle();
  } else {
    if (scenario === 'opening: cancel') act(() => voice.cancel());
    if (scenario === 'opening: confirm') await tap();
    if (scenario === 'opening: switch') show('B');
    if (scenario === 'opening: unmount') act(() => render(null, root));
    expect(first.closes).toBe(1);
    if (scenario !== 'opening: unmount') {
      idle();
      navigator.mediaDevices.getUserMedia = getMic;
      await tap();
      expect(voice.meter.context).toBe(contexts[1]);
    }
    const stale = await getMic();
    await act(async () => { resolve(stale); });
    expect(stale.track.stopped).toBe(true);
    if (contexts[1]) expect(contexts[1].closes).toBe(0);
  }
  act(() => render(null, root));
  for (const ctx of contexts) expect(ctx.closes).toBe(1);
  process.exit(0);
}
await tap();
expect(voice.capturing).toBe(true);
expect(voice.meter.context).toBe(contexts[0]);
const first = recorder;
expect(voice.getStream()).toBe(first.stream);
if (scenario !== 'external stop without audio') {
  now += 800;
  first.ondataavailable({ data: new Blob([new Uint8Array(512)], { type: 'audio/webm' }) });
}
if (scenario === 'switch while recording') {
  show('B');
  idle();
  expect(first.state).toBe('inactive');
  expect(first.stream.track.stopped).toBe(true);
  await act(() => first.onstop());
  expect(request).toBeUndefined();
} else {
  if (scenario === 'switch while transcribing') {
    await tap();
    expect(contexts[0].closes).toBe(1); // before onstop
  }
  else first.stop(); // Browser interruption, no second gesture.
  let done;
  act(() => { done = first.onstop(); });
  expect(first.stream.track.stopped).toBe(true);
  if (scenario !== 'external stop without audio') {
    expect(voice.recording).toBe(false);
    expect(voice.transcribing).toBe(true);
    expect(contexts[0].closes).toBe(1);
    if (scenario === 'switch while transcribing') {
      show('B');
      idle();
      expect(request.signal.aborted).toBe(true);
    }
    await act(async () => { request.resolve(); await done; });
  } else expect(request).toBeUndefined();
}
idle();
expect(contexts[0].closes).toBe(1);
expect(drafts.B).toBe('second');
expect(drafts.A).toBe(scenario === 'external stop' ? 'first from A' : 'first');
await tap();
expect(recorder).not.toBe(first);
expect(voice.getStream()).toBe(recorder.stream);
act(() => render(null, root));
expect(contexts[1].closes).toBe(1);
