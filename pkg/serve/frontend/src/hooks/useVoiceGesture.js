import { useState, useRef, useCallback, useLayoutEffect } from "preact/hooks";
import { useVoice } from "./useVoice.js";
import {
  reduce, ev, INITIAL, isRecordingPhase, isTranscribingPhase,
} from "../data/voice-gestures.js";

/**
 * useVoiceGesture — the thin EFFECT wrapper around the pure tap-to-talk state
 * machine (data/voice-gestures.js) and useVoice (MediaRecorder → transcription).
 *
 * Voice is a toggle: tap to record, tap again to stop and transcribe. Because
 * there is no long press any more, this hook no longer needs pointer capture,
 * window fallback listeners, a hold timer, or the click-suppression guard that
 * existed to tell a tap apart from a hold. A plain `onClick` is the whole
 * pointer story — it fires for touch, mouse and keyboard alike, exactly once.
 *
 * The reducer owns every DECISION and is unit-tested; this hook maps its
 * ordered `actions` onto effects:
 *   "start"   → useVoice.start()   begin recording
 *   "stop"    → useVoice.stop()    stop + transcribe
 *   "discard" → useVoice.cancel()  stop and throw the audio away (Esc)
 *
 * Returns handlers for the mic button plus the derived UI flags (recording /
 * transcribing / supported), `cancel` for Esc, and toggleFromShortcut for
 * ⌘. / Alt+. — which is now the same action as a tap.
 */
export function useVoiceGesture({ sessionId, onTranscript, onError, onRecordingStart, prepareMeter, preview = false, onPreview, onAudio } = {}) {
  // The reducer state lives in a ref (read fresh inside handlers without stale
  // closures) mirrored by a state value that forces re-renders so the button
  // face follows the phase.
  const stateRef = useRef(INITIAL);
  const [uiState, setUiState] = useState(INITIAL);
  // Pointer down runs before the browser moves focus to the mic button. Keep
  // that element until the toggle decides whether this is actually a start.
  const pointerDownActiveElementRef = useRef(null);
  const previewRef = useRef(preview);
  previewRef.current = preview;

  // Recorder events can arrive without a stop gesture (e.g. audio interruption).
  // Fold them synchronously while the controller still owns this attempt,
  // not in a later effect which could reset the next session's recording.
  const {
    recording, transcribing, start: startVoice, stop: stopVoice,
    cancel: cancelVoice, supported, getStream, meter,
  } = useVoice({
    onTranscript,
    onPreview,
    onAudio,
    onError(msg) {
      dispatch(ev.reset());
      onError?.(msg);
    },
    onTranscribing: () => dispatch(ev.transcribeStarted()),
    onComplete: () => dispatch(isTranscribingPhase(stateRef.current) ? ev.transcribeDone() : ev.reset()),
  });

  // dispatch — the single choke point: fold an event through the pure reducer,
  // apply the resulting state (ref + mirror), then run the emitted actions.
  const dispatch = useCallback((event) => {
    const { state, actions } = reduce(stateRef.current, event);
    stateRef.current = state;
    setUiState(state);
    for (const a of actions) {
      switch (a.type) {
        case "start": {
          const activeElement = pointerDownActiveElementRef.current
            ?? (typeof document !== "undefined" ? document.activeElement : null);
          onRecordingStart?.(activeElement);
          startVoice(prepareMeter, { preview: previewRef.current });
          break;
        }
        case "stop": stopVoice(a.send ? { send: true } : undefined); break;
        case "discard": cancelVoice(); break;
        default: break;
      }
    }
  }, [startVoice, stopVoice, cancelVoice, onRecordingStart, prepareMeter]);

  // One handler for every activation — touch, mouse and keyboard all arrive
  // here as a click, so tap-to-start / tap-to-stop needs nothing else.
  const onPointerDown = useCallback(() => {
    pointerDownActiveElementRef.current = typeof document !== "undefined"
      ? document.activeElement
      : null;
  }, []);

  const onClick = useCallback(() => {
    dispatch(ev.toggle());
    pointerDownActiveElementRef.current = null;
  }, [dispatch]);

  // toggleFromShortcut — ⌘. / Alt+. is the same decision as a tap.
  const toggleFromShortcut = onClick;

  // send — the strip's ↑: stop and hand the audio to onAudio.
  const send = useCallback(() => {
    dispatch(ev.send());
  }, [dispatch]);

  // cancel — Esc while recording: stop the mic and throw the audio away, so an
  // abandoned recording never lands in the field.
  const cancel = useCallback(() => {
    dispatch(ev.cancel());
  }, [dispatch]);

  // A mounted composer can switch sessions. Cancel in the commit that
  // changes the draft owner, before the next paint or async response.
  useLayoutEffect(() => {
    pointerDownActiveElementRef.current = null;
    cancelVoice();
  }, [sessionId, cancelVoice]);

  return {
    handlers: { onPointerDown, onClick },
    recording: isRecordingPhase(uiState) || recording,
    transcribing,
    // Cover the gap between stop() and MediaRecorder.onstop: the composer
    // must not briefly re-enable and focus the mic before transcription.
    finishing: isTranscribingPhase(uiState),
    supported,
    cancel,
    send,
    toggleFromShortcut,
    // Real recorder state, unlike `recording` which includes the permission prompt.
    capturing: recording,
    getStream, meter,
  };
}
