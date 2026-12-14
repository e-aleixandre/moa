import { test, expect, beforeEach } from 'bun:test';

beforeEach(() => { FakeRecorder.instances = []; });

let importCounter = 0;
async function freshModule() {
  importCounter++;
  return import(`./voice-capture.js?t=${importCounter}`);
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

function stream() {
  const track = { stopped: false, stop() { this.stopped = true; } };
  return { track, getTracks: () => [track] };
}

class FakeRecorder {
  static instances = [];
  static isTypeSupported(type) { return type.startsWith('audio/webm'); }

  constructor(stream, options) {
    this.stream = stream;
    this.mimeType = options.mimeType || 'audio/webm';
    this.state = 'inactive';
    FakeRecorder.instances.push(this);
  }

  start() { this.state = 'recording'; }
  stop() { this.state = 'inactive'; }
  data(size = 300, type = 'audio/webm') { this.ondataavailable?.({ data: { size, type } }); }
  stopped() { return this.onstop?.(); }
  error(message = 'broken') { this.onerror?.({ error: { message } }); }
}

class FakeBlob {
  constructor(chunks, options = {}) {
    this.size = chunks.reduce((total, chunk) => total + chunk.size, 0);
    this.type = options.type || '';
  }
}

class FakeFormData {
  append() {}
}

function controllerOptions(overrides = {}) {
  return {
    MediaRecorder: FakeRecorder,
    Blob: FakeBlob,
    FormData: FakeFormData,
    fetch: async () => ({ ok: true, json: async () => ({ text: 'hello' }) }),
    now: () => 1000,
    isAppleWebKit: false,
    claimWakeLock: () => () => {},
    ...overrides,
  };
}

test('a stale getUserMedia resolution is stopped and cannot create a recorder for a newer attempt', async () => {
  const { VoiceCaptureController } = await freshModule();
  const first = deferred();
  const second = deferred();
  const requests = [first, second];
  const states = [];
  const controller = new VoiceCaptureController(controllerOptions({
    getUserMedia: () => requests.shift().promise,
    onState: (state) => states.push(state),
  }));

  controller.start();
  controller.cancel();
  controller.start();
  const newerStream = stream();
  second.resolve(newerStream);
  await Promise.resolve();
  await Promise.resolve();
  expect(FakeRecorder.instances).toHaveLength(1);

  const staleStream = stream();
  first.resolve(staleStream);
  await Promise.resolve();
  await Promise.resolve();
  expect(staleStream.track.stopped).toBe(true);
  expect(FakeRecorder.instances).toHaveLength(1);
  expect(states.at(-1)).toEqual({ recording: true, transcribing: false });
  controller.cancel();
  await FakeRecorder.instances[0].stopped();
});

test('a stale getUserMedia rejection cannot report an error into a newer attempt', async () => {
  const { VoiceCaptureController } = await freshModule();
  const first = deferred();
  const second = deferred();
  const errors = [];
  const controller = new VoiceCaptureController(controllerOptions({
    getUserMedia: () => [first, second].shift().promise,
    onError: (message) => errors.push(message),
  }));
  // Keep the queue outside the callback's array literal, which is recreated on each call.
  const requests = [first, second];
  controller.getUserMedia = () => requests.shift().promise;

  controller.start();
  controller.cancel();
  controller.start();
  second.resolve(stream());
  await Promise.resolve();
  await Promise.resolve();
  first.reject(new Error('old denial'));
  await Promise.resolve();
  await Promise.resolve();
  expect(errors).toEqual([]);
  controller.cancel();
  await FakeRecorder.instances.at(-1).stopped();
});

test('stale recorder callbacks cannot alter a later controller that owns the microphone', async () => {
  const { VoiceCaptureController } = await freshModule();
  const firstStates = [];
  const secondStates = [];
  const first = new VoiceCaptureController(controllerOptions({
    getUserMedia: async () => stream(), onState: (state) => firstStates.push(state),
  }));
  first.start();
  await Promise.resolve();
  await Promise.resolve();
  const oldRecorder = FakeRecorder.instances.at(-1);
  first.stop();
  await oldRecorder.stopped();

  const second = new VoiceCaptureController(controllerOptions({
    getUserMedia: async () => stream(), onState: (state) => secondStates.push(state),
  }));
  second.start();
  await Promise.resolve();
  await Promise.resolve();
  oldRecorder.error('late failure');
  expect(secondStates.at(-1)).toEqual({ recording: true, transcribing: false });
  expect(firstStates.at(-1)).toEqual({ recording: false, transcribing: false });
  second.cancel();
  await FakeRecorder.instances.at(-1).stopped();
});

test('cancelling after stop discards final audio and never transcribes it', async () => {
  const { VoiceCaptureController } = await freshModule();
  let transcriptions = 0;
  let fetches = 0;
  const controller = new VoiceCaptureController(controllerOptions({
    getUserMedia: async () => stream(),
    fetch: async () => { fetches++; return { ok: true, json: async () => ({ text: 'nope' }) }; },
    onTranscript: () => transcriptions++,
  }));
  controller.start();
  await Promise.resolve();
  await Promise.resolve();
  const recorder = FakeRecorder.instances.at(-1);
  recorder.data();
  controller.stop();
  controller.cancel();
  await recorder.stopped();
  expect(fetches).toBe(0);
  expect(transcriptions).toBe(0);
});

test('disposing after stop discards an in-flight transcription', async () => {
  const { VoiceCaptureController } = await freshModule();
  const response = deferred();
  let transcriptions = 0;
  let clock = 0;
  const controller = new VoiceCaptureController(controllerOptions({
    getUserMedia: async () => stream(),
    fetch: () => response.promise,
    now: () => clock,
    onTranscript: () => transcriptions++,
  }));
  controller.start();
  await Promise.resolve();
  await Promise.resolve();
  const recorder = FakeRecorder.instances.at(-1);
  recorder.data();
  clock = 500;
  controller.stop();
  const stopping = recorder.stopped();
  await Promise.resolve();
  controller.dispose();
  response.resolve({ ok: true, json: async () => ({ text: 'discarded' }) });
  await stopping;
  expect(transcriptions).toBe(0);
});

test('onstop releases only its microphone lease so another controller can record while transcription runs', async () => {
  const { VoiceCaptureController, __microphoneLeaseForTests } = await freshModule();
  const transcription = deferred();
  const firstStates = [];
  let clock = 0;
  const first = new VoiceCaptureController(controllerOptions({
    getUserMedia: async () => stream(),
    fetch: () => transcription.promise,
    now: () => clock,
    onState: (state) => firstStates.push(state),
  }));
  first.start();
  await Promise.resolve();
  await Promise.resolve();
  const recorder = FakeRecorder.instances.at(-1);
  recorder.data();
  clock = 500;
  first.stop();
  const stopping = recorder.stopped();
  await Promise.resolve();
  expect(__microphoneLeaseForTests()).toBe(null);
  expect(firstStates.at(-1)).toEqual({ recording: false, transcribing: true });

  const secondStates = [];
  const second = new VoiceCaptureController(controllerOptions({
    getUserMedia: async () => stream(), onState: (state) => secondStates.push(state),
  }));
  second.start();
  await Promise.resolve();
  await Promise.resolve();
  expect(secondStates.at(-1)).toEqual({ recording: true, transcribing: false });

  transcription.resolve({ ok: true, json: async () => ({ text: 'first' }) });
  await stopping;
  expect(secondStates.at(-1)).toEqual({ recording: true, transcribing: false });
  second.cancel();
  await FakeRecorder.instances.at(-1).stopped();
});

test('meter failure cannot prevent capture and a competing mic never prepares a meter', async () => {
  const { VoiceCaptureController } = await freshModule();
  const options = controllerOptions({ getUserMedia: async () => stream() });
  const first = new VoiceCaptureController(options);
  const second = new VoiceCaptureController(options);
  let attempts = 0;
  const unavailable = () => { attempts++; throw new Error('analysis unavailable'); };
  first.start(unavailable);
  second.start(unavailable);
  await Promise.resolve();
  expect(attempts).toBe(1);
  expect(first.currentStream()).not.toBeNull();
  expect(first.currentMeter()).toBeNull();
  expect(second.currentStream()).toBeNull();
  first.cancel();
});

// --- Live preview and send-now ---------------------------------------------

function fakeTimers() {
  const pending = new Map();
  let next = 0;
  return {
    pending,
    setTimeout: (fn, ms) => { const id = ++next; pending.set(id, { fn, ms }); return id; },
    clearTimeout: (id) => { pending.delete(id); },
    fire() {
      const [[id, timer]] = pending;
      pending.delete(id);
      timer.fn();
      return timer.ms;
    },
  };
}

class RecordingFormData {
  static entries = [];
  append(name, value, filename) { RecordingFormData.entries.push({ name, value, filename }); }
}

async function recordingWithPreview(overrides = {}) {
  const { VoiceCaptureController, PREVIEW_INTERVAL_MS } = await freshModule();
  RecordingFormData.entries = [];
  const timers = fakeTimers();
  const events = { previews: [], transcripts: [], errors: [], audio: [], completes: 0 };
  let clock = 0;
  const controller = new VoiceCaptureController(controllerOptions({
    getUserMedia: async () => stream(),
    FormData: RecordingFormData,
    now: () => clock,
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    onPreview: (text) => events.previews.push(text),
    onTranscript: (text) => events.transcripts.push(text),
    onError: (message) => events.errors.push(message),
    onAudio: (audio) => events.audio.push(audio),
    onComplete: () => { events.completes++; },
    ...overrides,
  }));
  controller.start(undefined, { preview: true });
  await Promise.resolve();
  await Promise.resolve();
  const recorder = FakeRecorder.instances.at(-1);
  return { controller, recorder, timers, events, PREVIEW_INTERVAL_MS, tick: (ms) => { clock += ms; } };
}

test('the live preview sends the accumulated audio as one blob, one request at a time', async () => {
  const requests = [];
  const { controller, recorder, timers, events, PREVIEW_INTERVAL_MS, tick } = await recordingWithPreview({
    fetch: (url, init) => { const d = deferred(); requests.push({ url, init, d }); return d.promise; },
  });
  expect(timers.pending.size).toBe(1);
  recorder.data(300);
  recorder.data(300);
  tick(PREVIEW_INTERVAL_MS);
  expect(timers.fire()).toBe(PREVIEW_INTERVAL_MS);
  expect(requests).toHaveLength(1);
  expect(requests[0].url).toBe('/api/transcribe');
  expect(RecordingFormData.entries[0].value.size).toBe(600);
  expect(RecordingFormData.entries[0].filename).toBe('recording.webm');
  // In flight: no second tick is armed, so there is never a second request.
  expect(timers.pending.size).toBe(0);
  requests[0].d.resolve({ ok: true, status: 200, json: async () => ({ text: ' hola qué ' }) });
  await new Promise((r) => setTimeout(r, 0));
  expect(events.previews).toEqual(['hola qué']);
  expect(timers.pending.size).toBe(1);

  recorder.data(300);
  timers.fire();
  expect(requests).toHaveLength(2);
  expect(RecordingFormData.entries.at(-1).value.size).toBe(900);
  controller.cancel();
  expect(requests[1].init.signal.aborted).toBe(true);
  expect(timers.pending.size).toBe(0);
});

test('a failed preview is silent and keeps recording; a 429 backs off', async () => {
  let answer = () => Promise.reject(new Error('offline'));
  const { controller, recorder, timers, events, PREVIEW_INTERVAL_MS, tick } = await recordingWithPreview({
    fetch: () => answer(),
  });
  recorder.data(300);
  tick(PREVIEW_INTERVAL_MS);
  timers.fire();
  await new Promise((r) => setTimeout(r, 0));
  expect(events.errors).toEqual([]);
  expect([...timers.pending.values()][0].ms).toBe(PREVIEW_INTERVAL_MS);

  answer = async () => ({ ok: false, status: 429, json: async () => ({}) });
  timers.fire();
  await new Promise((r) => setTimeout(r, 0));
  expect([...timers.pending.values()][0].ms).toBe(PREVIEW_INTERVAL_MS * 2);
  expect(events.errors).toEqual([]);
  expect(events.previews).toEqual([]);
  expect(controller.currentStream()).not.toBeNull();
  controller.cancel();
});

test('stopping aborts the preview in flight and the whole recording replaces it', async () => {
  const requests = [];
  const { controller, recorder, timers, events, PREVIEW_INTERVAL_MS, tick } = await recordingWithPreview({
    fetch: (url, init) => { const d = deferred(); requests.push({ init, d }); return d.promise; },
  });
  recorder.data(300);
  tick(PREVIEW_INTERVAL_MS);
  timers.fire();
  recorder.data(300);
  controller.stop();
  expect(requests[0].init.signal.aborted).toBe(true);
  expect(timers.pending.size).toBe(0);
  const stopping = recorder.stopped();
  await Promise.resolve();
  // The aborted preview resolving late shows nothing.
  requests[0].d.resolve({ ok: true, status: 200, json: async () => ({ text: 'stale' }) });
  expect(requests).toHaveLength(2);
  expect(RecordingFormData.entries.at(-1).value.size).toBe(600);
  requests[1].d.resolve({ ok: true, status: 200, json: async () => ({ text: 'final text' }) });
  await stopping;
  expect(events.previews).toEqual([]);
  expect(events.transcripts).toEqual(['final text']);
});

test('send-now hands the whole recording over instead of transcribing it here', async () => {
  let fetches = 0;
  const { controller, recorder, timers, events, tick } = await recordingWithPreview({
    fetch: async () => { fetches++; return { ok: true, status: 200, json: async () => ({ text: 'x' }) }; },
  });
  recorder.data(300);
  recorder.data(300);
  tick(500);
  controller.stop({ send: true });
  expect(timers.pending.size).toBe(0);
  await recorder.stopped();
  expect(fetches).toBe(0);
  expect(events.audio).toHaveLength(1);
  expect(events.audio[0].blob.size).toBe(600);
  expect(events.audio[0].filename).toBe('recording.webm');
  expect(events.transcripts).toEqual([]);
  expect(events.completes).toBe(1);
});

test('a recorder that stops by itself ends the preview and still transcribes what it heard', async () => {
  const requests = [];
  const { recorder, timers, events, PREVIEW_INTERVAL_MS, tick } = await recordingWithPreview({
    fetch: (url, init) => { const d = deferred(); requests.push({ init, d }); return d.promise; },
  });
  recorder.data(300);
  tick(PREVIEW_INTERVAL_MS);
  timers.fire();
  recorder.state = 'inactive';
  const stopping = recorder.stopped();
  expect(requests[0].init.signal.aborted).toBe(true);
  expect(timers.pending.size).toBe(0);
  await Promise.resolve();
  requests[1].d.resolve({ ok: true, status: 200, json: async () => ({ text: 'interrupted' }) });
  await stopping;
  expect(events.transcripts).toEqual(['interrupted']);
});

test('dispose clears the preview timer; without the option nothing previews', async () => {
  const { controller, timers } = await recordingWithPreview();
  expect(timers.pending.size).toBe(1);
  controller.dispose();
  expect(timers.pending.size).toBe(0);

  const { VoiceCaptureController } = await freshModule();
  const plain = fakeTimers();
  const quiet = new VoiceCaptureController(controllerOptions({
    getUserMedia: async () => stream(), setTimeout: plain.setTimeout, clearTimeout: plain.clearTimeout,
    onPreview: () => { throw new Error('no preview expected'); },
  }));
  quiet.start();
  await Promise.resolve();
  await Promise.resolve();
  expect(plain.pending.size).toBe(0);
  quiet.cancel();
});
