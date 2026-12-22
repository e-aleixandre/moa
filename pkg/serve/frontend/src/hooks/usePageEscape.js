import { useEffect, useRef } from "preact/hooks";
import { hasBlockingOverlay } from "../data/overlays.js";
import { hasOpenLayer } from "../data/overlay-layers.js";

// usePageEscape — Escape goes back one page, unless a sheet, a viewer or a
// menu is open over it: then the key is theirs and the page stays.
export function usePageEscape(active, onBack) {
  const ref = useRef(onBack);
  ref.current = onBack;
  useEffect(() => {
    if (!active) return undefined;
    const onKey = (e) => {
      if (e.key !== "Escape" || e.defaultPrevented || hasOpenLayer() || hasBlockingOverlay()) return;
      e.preventDefault();
      e.stopPropagation();
      ref.current();
    };
    document.addEventListener("keydown", onKey, true);
    return () => document.removeEventListener("keydown", onKey, true);
  }, [active]);
}
