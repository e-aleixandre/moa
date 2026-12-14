// The live preview and send-now through the real hook, Preact effects and
// controller, with only the recorder, transport and the preview's timer faked.
import { expect } from 'bun:test';
import { h, render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../testing/mini-dom.js';
import { useVoiceGesture } from './useVoiceGesture.js';
import { PREVIEW_INTERVAL_MS } from '../data/voice-capture.js';

installMiniDom();
const root = document.createElement('div');
let now = 0, recorder, voice;
Date.now = () => now;
navigator.mediaDevices = { getUserMedia: async () => {
  const track = { stop() { this.stopped = true; } };
  return { track, getTracks: () => [track] };
} };
globalThis.MediaRecorder = class {
  constructor(stream) { this.stream = stream; recorder = this; }
  start() { this.state = 'recording'; }
  stop() { this.state = 'inactive'; }
};
// Only the preview's tick is held; everything else keeps real timers.
const ticks = new Map();
const realSetTimeout = globalThis.setTimeout, realClearTimeout = globalThis.clearTimeout;
globalThis.setTimeout = (fn, ms, ...rest) => {
  if (ms !== PREVIEW_INTERVAL_MS) return realSetTimeout(fn, ms, ...rest);
  const id = { preview: true };
  ticks.set(id, fn);
  return id;
};
globalThis.clearTimeout = (id) => (id?.preview ? ticks.delete(id) : realClearTimeout(id));
const requests = [];
// Answers even after abort, to prove a stale reply is ignored.
globalThis.fetch = (url, { signal, body }) => new Promise(resolve => {
  requests.push({ url, signal, body, resolve: (text) => resolve(Response.json({ text })) });
});
const seen = { previews: [], transcripts: [], audio: [] };
function Host({ sessionId }) {
  voice = useVoiceGesture({
    sessionId, preview: true,
    onPreview: text => seen.previews.push(`${sessionId}:${text}`),
    onTranscript: text => seen.transcripts.push(`${sessionId}:${text}`),
    onAudio: audio => seen.audio.push(audio),
  });
  return null;
}
const show = sessionId => act(() => render(h(Host, { sessionId }), root));
const idle = () => expect([voice.recording, voice.transcribing, voice.finishing]).toEqual([false, false, false]);
const fireTick = () => { const [[id, fn]] = ticks; ticks.delete(id); fn(); };
const flush = () => act(async () => { await new Promise(r => realSetTimeout(r, 0)); });

show('A');
await act(async () => { voice.handlers.onClick(); });
expect(voice.capturing).toBe(true);
expect(ticks.size).toBe(1);
now += 2000;
const first = recorder;
first.ondataavailable({ data: new Blob([new Uint8Array(512)], { type: 'audio/webm' }) });
fireTick();
expect(requests).toHaveLength(1);
expect(requests[0].url).toBe('/api/transcribe');
requests[0].resolve('hola');
await flush();
expect(seen.previews).toEqual(['A:hola']);
expect(ticks.size).toBe(1);
fireTick();
const preview = requests[1];
expect(ticks.size).toBe(0); // one in flight, nothing else armed

const scenario = process.argv[2];
if (scenario === 'send now') {
  act(() => voice.send());
  expect(preview.signal.aborted).toBe(true);
  await act(async () => { await first.onstop(); });
  expect(seen.audio).toHaveLength(1);
  expect(seen.audio[0].blob.size).toBe(512);
  expect(requests).toHaveLength(2); // the server transcribes, not this page
  expect(seen.transcripts).toEqual([]);
} else if (scenario === 'switch' || scenario === 'unmount') {
  if (scenario === 'switch') show('B');
  else act(() => render(null, root));
  expect(preview.signal.aborted).toBe(true);
  expect(first.state).toBe('inactive');
  expect(first.stream.track.stopped).toBe(true);
  expect(ticks.size).toBe(0);
  await act(async () => { await first.onstop(); });
  expect(requests).toHaveLength(2);
} else if (scenario === 'external stop') {
  first.stop();
  let done;
  act(() => { done = first.onstop(); });
  expect(preview.signal.aborted).toBe(true);
  expect(ticks.size).toBe(0);
  await flush();
  expect(requests).toHaveLength(3);
  requests[2].resolve('final');
  await act(async () => { await done; });
  expect(seen.transcripts).toEqual(['A:final']);
} else {
  throw new Error(`unknown scenario ${scenario}`);
}
preview.resolve('stale');
await flush();
expect(seen.previews).toEqual(['A:hola']);
if (scenario !== 'unmount') idle();
act(() => render(null, root));
process.exit(0);
