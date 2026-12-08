import { MousePointerClick, X } from "lucide-preact";
import { useStore } from "../../hooks/useStore.js";
import { clearPreviewRef } from "../../data/preview-ref.js";
import { previewReferenceContext } from "../../data/util/preview-reference.js";
import "../Quote/Quote.css";

// PreviewRefTray — the element picked with Inspect, as a chip above the
// composer's field (same tray as a quote). It goes with the next message and
// is removed with its ✕.
export function PreviewRefTray({ sessionId, disabled }) {
  const ref = useStore((s) => s.previewRefs?.[sessionId]);
  if (!ref) return null;
  const label = ref.text || ref.tag || "Element";
  const context = previewReferenceContext(ref.ancestors);
  return (
    <div class="qt-tray" aria-label="Element picked in Live Preview">
      <div class="qt-chip">
        <MousePointerClick class="qt-chip-icon" size={14} aria-hidden="true" />
        <span class="qt-chip-main">
          <span class="qt-chip-head">
            <span class="qt-chip-who">{ref.tag || "element"}</span>
            <span class="qt-meta">{ref.path || "/"}{context ? ` · ${context}` : ""}</span>
          </span>
          <span class="qt-chip-text">{label}</span>
        </span>
        <button type="button" class="qt-chip-x" disabled={disabled} aria-label="Remove the picked element" onClick={() => clearPreviewRef(sessionId)}>
          <X size={14} />
        </button>
      </div>
    </div>
  );
}
