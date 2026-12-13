import { expect } from 'bun:test';
import { h, render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../testing/mini-dom.js';
import { useVoiceGesture } from './useVoiceGesture.js';

installMiniDom();
const root = document.createElement('div');
const drafts = { A: 'first', B: 'second' };
let now = 0, recorder, voice, request;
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
// Deliberately resolve even after abort to exercise stale response handling.
globalThis.fetch = (_, { signal }) => new Promise(resolve => {
  request = { signal, resolve: () => resolve(Response.json({ text: ' from A' })) };
});
function Host({ sessionId }) {
  voice = useVoiceGesture({ sessionId, onTranscript: text => { drafts[sessionId] += ` ${text}`; } });
  return null;
}
const show = sessionId => act(() => render(h(Host, { sessionId }), root));
const tap = () => act(async () => { voice.handlers.onClick(); });
const idle = () => expect([voice.recording, voice.transcribing, voice.finishing]).toEqual([false, false, false]);
const scenario = process.argv[2];
show('A');
await tap();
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
  if (scenario === 'switch while transcribing') await tap();
  else first.stop(); // Browser interruption, no second gesture.
  let done;
  act(() => { done = first.onstop(); });
  expect(first.stream.track.stopped).toBe(true);
  if (scenario !== 'external stop without audio') {
    expect(voice.recording).toBe(false);
    expect(voice.transcribing).toBe(true);
    if (scenario === 'switch while transcribing') {
      show('B');
      idle();
      expect(request.signal.aborted).toBe(true);
    }
    await act(async () => { request.resolve(); await done; });
  } else expect(request).toBeUndefined();
}
idle();
expect(drafts.B).toBe('second');
expect(drafts.A).toBe(scenario === 'external stop' ? 'first from A' : 'first');
await tap();
expect(recorder).not.toBe(first);
expect(voice.getStream()).toBe(recorder.stream);
act(() => render(null, root));
