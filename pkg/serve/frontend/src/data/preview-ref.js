// preview-ref.js — the element picked with Inspect, waiting in the real
// composer as a chip (desktop split). One per session, replaced by the next
// pick, and sent with the message as the same reference block the transcript
// already knows how to paint (util/preview-reference.js).

import { setState, store, updateSession } from './store.js';

export function setPreviewRef(sessionId, element) {
  if (!sessionId || !element) return;
  setState((s) => ({ previewRefs: { ...(s.previewRefs || {}), [sessionId]: element } }));
}

export function clearPreviewRef(sessionId) {
  if (!store.get().previewRefs?.[sessionId]) return;
  setState((s) => {
    const next = { ...(s.previewRefs || {}) };
    delete next[sessionId];
    return { previewRefs: next };
  });
}

export const previewRefOf = (state, sessionId) => state.previewRefs?.[sessionId] || null;

// openLivePreview — the chat's way in: open the panel already pointing at an
// address. LivePreview takes the intent once it is mounted and open.
export function openLivePreview(sessionId, url) {
  if (!sessionId || !url) return;
  updateSession(sessionId, { previewOpen: true, previewIntent: { url, at: Date.now() } });
}
