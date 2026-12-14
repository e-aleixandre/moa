import { claimWakeLock } from './wake-lock.js';

export const MIN_RECORDING_MS = 400;
export const MIN_BLOB_BYTES = 256;
// Live preview: while recording, the audio so far is transcribed every few
// seconds, one request at a time, so the words show up as they are spoken.
// The final transcription always uses the whole recording and replaces it.
export const PREVIEW_INTERVAL_MS = 4000;
// Under this much audio there is nothing worth showing yet.
export const PREVIEW_MIN_MS = 1500;
// Each preview re-sends the whole recording; past this a long dictation
// stops previewing rather than uploading ever larger blobs.
export const PREVIEW_MAX_MS = 180000;
// A 429 doubles the wait, up to this.
export const PREVIEW_MAX_BACKOFF_MS = 16000;

let microphoneLease = null;
let microphoneGeneration = 0;

function claimMicrophone(owner) {
  if (microphoneLease) return null;
  const lease = { owner, generation: ++microphoneGeneration };
  microphoneLease = lease;
  return lease;
}

function ownsMicrophone(lease) {
  return microphoneLease === lease;
}

function releaseMicrophone(lease) {
  if (ownsMicrophone(lease)) microphoneLease = null;
}

function stopTracks(stream) {
  stream?.getTracks?.().forEach((track) => track.stop());
}

function isUsableMime(type) {
  if (!type) return false;
  const value = type.toLowerCase();
  return !/codecs=\s*$/.test(value) && /^(audio|video)\//.test(value);
}

function extForType(type) {
  const value = (type || '').toLowerCase();
  if (value.includes('webm')) return 'webm';
  if (value.includes('ogg')) return 'ogg';
  if (value.includes('wav')) return 'wav';
  if (value.includes('mp4') || value.includes('m4a') || value.includes('aac') || value.includes('mpeg') || value.includes('mpga')) return 'mp4';
  return '';
}

function defaultAppleWebKit() {
  if (typeof navigator === 'undefined') return false;
  const userAgent = navigator.userAgent || '';
  return /iP(hone|ad|od)/.test(userAgent)
    || /^((?!chrome|android|crios|fxios).)*safari/i.test(userAgent);
}

function preferredTypes(isAppleWebKit) {
  return isAppleWebKit
    ? ['audio/mp4;codecs=mp4a.40.2', 'audio/mp4', 'audio/aac', 'audio/webm;codecs=opus', 'audio/webm']
    : ['audio/webm;codecs=opus', 'audio/webm', 'audio/ogg;codecs=opus', 'audio/mp4;codecs=mp4a.40.2', 'audio/mp4'];
}

async function microphoneError(error) {
  const name = error?.name || '';
  if (name === 'NotAllowedError' || name === 'SecurityError') {
    let denied = false;
    try {
      const permission = await globalThis.navigator?.permissions?.query?.({ name: 'microphone' });
      denied = permission?.state === 'denied';
    } catch { /* permission state is best effort */ }
    if (denied) return 'Microphone access denied. Allow it in your browser settings.';
    return 'Microphone unavailable right now. Try again in a moment.';
  }
  if (name === 'NotFoundError') return 'No microphone found.';
  return 'Could not start recording: ' + (error?.message || String(error));
}

/**
 * A per-hook voice capture state machine. Each start creates an attempt with a
 * unique identity; callbacks may only mutate the attempt that installed them.
 * The physical microphone lease is module-global because multiple composers can
 * exist in one page, while UI/transcription state remains local to this object.
 */
export class VoiceCaptureController {
  constructor(options = {}) {
    this.getUserMedia = options.getUserMedia || ((constraints) => navigator.mediaDevices.getUserMedia(constraints));
    this.MediaRecorder = options.MediaRecorder || globalThis.MediaRecorder;
    // WebKit's Window.fetch requires Window as its receiver. Keep injected
    // test fakes untouched, but call the platform fetch through globalThis.
    this.fetch = options.fetch || ((...args) => globalThis.fetch(...args));
    this.FormData = options.FormData || globalThis.FormData;
    this.Blob = options.Blob || globalThis.Blob;
    this.now = options.now || Date.now;
    this.isAppleWebKit = options.isAppleWebKit ?? defaultAppleWebKit();
    this.claimWakeLock = options.claimWakeLock || claimWakeLock;
    this.setTimeout = options.setTimeout || ((fn, ms) => globalThis.setTimeout(fn, ms));
    this.clearTimeout = options.clearTimeout || ((id) => globalThis.clearTimeout(id));
    this.callbacks = {};
    this.setCallbacks(options);
    this.attempt = null;
    this.nextAttempt = 0;
    this.disposed = false;
  }

  setCallbacks({ onState, onTranscript, onError, onComplete, onPreview, onAudio } = {}) {
    this.callbacks = { onState, onTranscript, onError, onComplete, onPreview, onAudio };
  }

  isCurrent(attempt) {
    return !this.disposed && this.attempt === attempt;
  }

  notifyState(attempt, state) {
    if (this.isCurrent(attempt)) this.callbacks.onState?.(state);
  }

  reportError(attempt, message) {
    if (this.isCurrent(attempt)) this.callbacks.onError?.(message);
  }

  complete(attempt) {
    if (!this.isCurrent(attempt)) return;
    attempt.phase = 'complete';
    this.attempt = null;
    this.callbacks.onComplete?.();
  }

  releaseMeter(attempt) {
    attempt.meter?.dispose();
    attempt.meter = null;
  }

  releaseLease(attempt) {
    this.releaseMeter(attempt);
    if (attempt.lease) {
      releaseMicrophone(attempt.lease);
      attempt.lease = null;
    }
  }

  // Ends the live preview of an attempt: no further ticks, and a preview in
  // flight is aborted so it can neither land late nor hold an upload slot the
  // final transcription needs.
  stopPreview(attempt) {
    if (attempt.previewTimer != null) {
      this.clearTimeout(attempt.previewTimer);
      attempt.previewTimer = null;
    }
    attempt.previewUpload?.abort();
    attempt.previewUpload = null;
    attempt.preview = false;
  }

  schedulePreview(attempt, delay) {
    if (!attempt.preview) return;
    attempt.previewTimer = this.setTimeout(() => {
      attempt.previewTimer = null;
      this.runPreview(attempt);
    }, delay);
  }

  // One preview: the chunks so far as one Blob. The first chunk carries the
  // container header, so the accumulated Blob is a valid file in every
  // browser (a lone later chunk is not, notably in iOS Safari). Every failure
  // is silent: the recording, and the final transcription, are what count.
  async runPreview(attempt) {
    if (!this.isCurrent(attempt) || attempt.phase !== 'recording' || !attempt.preview) return;
    const elapsed = this.now() - attempt.startedAt;
    if (elapsed > PREVIEW_MAX_MS) {
      this.stopPreview(attempt);
      return;
    }
    const type = this.blobType(attempt);
    const blob = attempt.chunks.length > 0 && elapsed >= PREVIEW_MIN_MS
      ? new this.Blob(attempt.chunks.slice(), type ? { type } : {})
      : null;
    const extension = blob && extForType(type || blob.type);
    if (!blob || blob.size < MIN_BLOB_BYTES || !extension) {
      this.schedulePreview(attempt, PREVIEW_INTERVAL_MS);
      return;
    }
    const upload = new AbortController();
    attempt.previewUpload = upload;
    const startedAt = this.now();
    let delay = PREVIEW_INTERVAL_MS;
    try {
      const form = new this.FormData();
      form.append('audio', blob, `recording.${extension}`);
      const response = await this.fetch('/api/transcribe', {
        method: 'POST', headers: { 'X-Moa-Request': '1' }, body: form, signal: upload.signal,
      });
      if (response.status === 429) {
        attempt.previewBackoff = Math.min(PREVIEW_MAX_BACKOFF_MS, (attempt.previewBackoff || PREVIEW_INTERVAL_MS) * 2);
        delay = attempt.previewBackoff;
      } else if (response.ok) {
        attempt.previewBackoff = 0;
        const data = await response.json();
        const text = (data?.text || '').trim();
        if (text && attempt.previewUpload === upload && this.isCurrent(attempt) && attempt.phase === 'recording') {
          this.callbacks.onPreview?.(text);
        }
      }
    } catch { /* silent: aborted, offline or too short */ }
    if (attempt.previewUpload !== upload) return;
    attempt.previewUpload = null;
    this.schedulePreview(attempt, Math.max(0, delay - (this.now() - startedAt)));
  }

  blobType(attempt, requestedMime = '') {
    const chunkType = attempt.chunks.find((chunk) => isUsableMime(chunk.type))?.type || '';
    const reportedType = isUsableMime(attempt.recorder?.mimeType) ? attempt.recorder.mimeType : '';
    return chunkType || reportedType || (isUsableMime(requestedMime) ? requestedMime : '');
  }

  releaseWakeClaim(attempt) {
    if (attempt.wakeClaim) {
      attempt.wakeClaim();
      attempt.wakeClaim = null;
    }
  }

  // start(prepareMeter, { preview }) — preview asks for live text through
  // onPreview while recording.
  start(prepareMeter, { preview = false } = {}) {
    if (this.disposed || this.attempt || !this.MediaRecorder || !this.getUserMedia) return;
    const attempt = {
      id: ++this.nextAttempt,
      lease: claimMicrophone(this),
      stream: null,
      recorder: null,
      chunks: [],
      startedAt: 0,
      discard: false,
      wakeClaim: null,
      phase: 'opening',
      // 'insert' transcribes into the composer; 'send' hands the audio over.
      mode: 'insert',
      preview: !!preview && !!this.callbacks.onPreview,
      previewTimer: null,
      previewUpload: null,
      previewBackoff: 0,
    };
    if (!attempt.lease) {
      this.callbacks.onError?.('Microphone is already in use by another recording.');
      return;
    }
    // WebKit requires Web Audio activation in the tap, before getUserMedia.
    // Only the lease holder prepares a meter; it belongs to this attempt,
    // even if permission outlives the composer that requested it.
    try { attempt.meter = prepareMeter?.(); } catch { /* never block recording on analysis */ }
    this.attempt = attempt;
    this.notifyState(attempt, { recording: false, transcribing: false });
    this.open(attempt);
  }

  async open(attempt) {
    let stream;
    try {
      stream = await this.getUserMedia({ audio: true });
    } catch (error) {
      if (!this.isCurrent(attempt)) return;
      this.releaseMeter(attempt);
      const message = await microphoneError(error);
      // Permission queries are asynchronous too. A cancellation or newer
      // attempt during that query must make this rejection a no-op.
      if (!this.isCurrent(attempt)) return;
      this.releaseLease(attempt);
      this.notifyState(attempt, { recording: false, transcribing: false });
      this.reportError(attempt, message);
      this.complete(attempt);
      return;
    }

    if (!this.isCurrent(attempt) || attempt.discard || !ownsMicrophone(attempt.lease)) {
      stopTracks(stream);
      this.releaseLease(attempt);
      return;
    }

    attempt.stream = stream;
    const requestedMime = preferredTypes(this.isAppleWebKit)
      .find((type) => this.MediaRecorder.isTypeSupported?.(type)) || '';
    let recorder;
    try {
      recorder = new this.MediaRecorder(stream, requestedMime ? { mimeType: requestedMime } : {});
    } catch (error) {
      stopTracks(stream);
      this.releaseLease(attempt);
      this.reportError(attempt, 'Could not start recording: ' + (error?.message || String(error)));
      this.complete(attempt);
      return;
    }

    attempt.recorder = recorder;
    attempt.startedAt = this.now();
    recorder.ondataavailable = (event) => {
      if (event.data?.size > 0) attempt.chunks.push(event.data);
    };
    recorder.onerror = (event) => {
      if (!this.isCurrent(attempt)) return;
      attempt.discard = true;
      this.stopPreview(attempt);
      this.releaseMeter(attempt);
      this.releaseWakeClaim(attempt);
      this.notifyState(attempt, { recording: false, transcribing: false });
      this.reportError(attempt, 'Recording failed: ' + (event.error?.message || 'unknown error'));
      if (recorder.state !== 'inactive') recorder.stop();
      else this.stopped(attempt, requestedMime);
    };
    recorder.onstop = () => this.stopped(attempt, requestedMime);

    try {
      recorder.start(1000);
    } catch (error) {
      stopTracks(stream);
      this.releaseLease(attempt);
      this.reportError(attempt, 'Could not start recording: ' + (error?.message || String(error)));
      this.complete(attempt);
      return;
    }
    if (!this.isCurrent(attempt) || attempt.discard) {
      if (recorder.state !== 'inactive') recorder.stop();
      return;
    }
    attempt.wakeClaim = this.claimWakeLock();
    attempt.phase = 'recording';
    this.notifyState(attempt, { recording: true, transcribing: false });
    this.schedulePreview(attempt, PREVIEW_INTERVAL_MS);
  }

  // The live microphone while a recording runs, for a level meter that reads
  // it alongside the recorder. Readers must not stop its tracks: the capture
  // owns them.
  currentStream() {
    const attempt = this.attempt;
    return attempt?.phase === 'recording' ? attempt.stream : null;
  }

  currentMeter() {
    return this.attempt?.meter ?? null;
  }

  // Discard synchronously, including after onstop has started an upload.
  // Invalidate the attempt before any queued recorder/fetch callback can
  // deliver a transcript to a composer now showing a different session.
  cancel() {
    const attempt = this.attempt;
    if (!attempt) return;
    attempt.discard = true;
    this.stopPreview(attempt);
    this.notifyState(attempt, { recording: false, transcribing: false });
    this.complete(attempt);
    attempt.upload?.abort();
    if (attempt.recorder && attempt.recorder.state !== 'inactive') attempt.recorder.stop();
    stopTracks(attempt.stream);
    this.releaseWakeClaim(attempt);
    this.releaseLease(attempt);
  }

  // stop({ send }) — finish the recording. By default the whole audio is
  // transcribed into onTranscript; with send it goes to onAudio instead, for
  // the server to transcribe and send.
  stop({ send = false } = {}) {
    const attempt = this.attempt;
    if (!attempt) return;
    if (send) attempt.mode = 'send';
    this.stopPreview(attempt);
    attempt.phase = attempt.recorder ? 'stopping' : 'cancelled';
    this.releaseMeter(attempt);
    this.releaseWakeClaim(attempt);
    this.notifyState(attempt, { recording: false, transcribing: false });
    if (!attempt.recorder) {
      // getUserMedia is still pending. It is now stale; its eventual stream is
      // stopped by open(), and releasing lets a new attempt claim the mic now.
      this.releaseLease(attempt);
      this.complete(attempt);
      return;
    }
    if (attempt.recorder.state !== 'inactive') attempt.recorder.stop();
  }

  async stopped(attempt, requestedMime) {
    if (!this.isCurrent(attempt)) return;
    // The recorder may stop on its own (an audio interruption): previews end
    // with it, and what was recorded is transcribed as usual.
    this.stopPreview(attempt);
    stopTracks(attempt.stream);
    this.releaseWakeClaim(attempt);
    this.releaseLease(attempt);
    this.notifyState(attempt, { recording: false, transcribing: false });

    const duration = this.now() - attempt.startedAt;
    if (attempt.discard || duration < MIN_RECORDING_MS || attempt.chunks.length === 0) {
      this.complete(attempt);
      return;
    }

    const effectiveType = this.blobType(attempt, requestedMime);
    const blob = new this.Blob(attempt.chunks, effectiveType ? { type: effectiveType } : {});
    if (blob.size < MIN_BLOB_BYTES) {
      this.reportError(attempt, 'No audio captured. Make sure the mic isn\'t in use by another app, then try again.');
      this.complete(attempt);
      return;
    }
    const extension = extForType(effectiveType || blob.type);
    if (!extension) {
      this.reportError(attempt, 'This browser produced an audio format we can\'t transcribe. Try a different browser.');
      this.complete(attempt);
      return;
    }

    if (attempt.mode === 'send') {
      this.callbacks.onAudio?.({ blob, filename: `recording.${extension}` });
      this.complete(attempt);
      return;
    }

    attempt.phase = 'transcribing';
    attempt.upload = new AbortController();
    this.notifyState(attempt, { recording: false, transcribing: true });
    try {
      const form = new this.FormData();
      form.append('audio', blob, `recording.${extension}`);
      const response = await this.fetch('/api/transcribe', {
        method: 'POST', headers: { 'X-Moa-Request': '1' }, body: form, signal: attempt.upload.signal,
      });
      if (!this.isCurrent(attempt) || attempt.discard) return;
      if (!response.ok) {
        const detail = (await response.text()).trim();
        if (!this.isCurrent(attempt) || attempt.discard) return;
        this.reportError(attempt, detail || `Transcription failed (HTTP ${response.status})`);
        return;
      }
      const data = await response.json();
      if (!this.isCurrent(attempt) || attempt.discard) return;
      const text = (data.text || '').trim();
      if (text) this.callbacks.onTranscript?.(text);
      else this.reportError(attempt, 'No speech detected. Try again a bit closer to the mic.');
    } catch (error) {
      this.reportError(attempt, 'Transcription error: ' + (error?.message || String(error)));
    } finally {
      if (this.isCurrent(attempt)) {
        this.notifyState(attempt, { recording: false, transcribing: false });
        this.complete(attempt);
      }
    }
  }

  dispose() {
    this.callbacks = {};
    this.cancel();
    this.disposed = true;
  }
}

export function __microphoneLeaseForTests() {
  return microphoneLease && { generation: microphoneLease.generation };
}
