import { useState, useRef, useCallback, useLayoutEffect } from 'preact/hooks';
import { VoiceCaptureController } from '../data/voice-capture.js';

/**
 * useVoice is the Preact adapter for VoiceCaptureController. Capture ownership,
 * microphone arbitration, recorder callbacks, and transcription live in the
 * controller so they can be tested without rendering a component.
 */
export function useVoice({ onTranscript, onError, onTranscribing, onComplete, onPreview, onAudio }) {
  const [recording, setRecording] = useState(false);
  const [transcribing, setTranscribing] = useState(false);
  const callbacksRef = useRef({});
  callbacksRef.current = { onTranscript, onError, onTranscribing, onComplete, onPreview, onAudio };

  const controllerRef = useRef(null);
  if (!controllerRef.current) {
    controllerRef.current = new VoiceCaptureController({
      onState: ({ recording: nextRecording, transcribing: nextTranscribing }) => {
        setRecording(nextRecording);
        setTranscribing(nextTranscribing);
        if (nextTranscribing) callbacksRef.current.onTranscribing?.();
      },
      onTranscript: (text) => callbacksRef.current.onTranscript?.(text),
      onError: (message) => {
        if (callbacksRef.current.onError) callbacksRef.current.onError(message);
        else console.error('Voice:', message);
      },
      onComplete: () => callbacksRef.current.onComplete?.(),
      onPreview: (text) => callbacksRef.current.onPreview?.(text),
      onAudio: (audio) => callbacksRef.current.onAudio?.(audio),
    });
  }

  const start = useCallback((prepareMeter, options) => controllerRef.current.start(prepareMeter, options), []);
  const stop = useCallback((options) => controllerRef.current.stop(options), []);
  const cancel = useCallback(() => controllerRef.current.cancel(), []);
  const getStream = useCallback(() => controllerRef.current.currentStream(), []);
  const toggle = useCallback(() => {
    if (recording) stop();
    else start();
  }, [recording, start, stop]);

  useLayoutEffect(() => () => {
    // Do not let an unmounted composer receive a late recorder/fetch callback.
    callbacksRef.current = {};
    controllerRef.current.dispose();
  }, []);

  const supported = typeof MediaRecorder !== 'undefined'
    && !!globalThis.navigator?.mediaDevices?.getUserMedia;
  return { recording, transcribing, start, stop, cancel, toggle, supported, getStream, meter: controllerRef.current.currentMeter() };
}
