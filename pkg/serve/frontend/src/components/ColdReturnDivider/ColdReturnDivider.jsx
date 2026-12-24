import { useLayoutEffect, useRef } from "preact/hooks";
import { useColdReturn } from "../../hooks/useColdReturn.js";
import "../UnreadDivider/UnreadDivider.css";
import "./ColdReturnDivider.css";

// The draft keeps the focus, and the phone its keyboard.
const keepFocus = (e) => e.preventDefault();

// ColdReturnDivider — the line at the end of a conversation whose cache has
// expired: what sending will clear, and the one tap that keeps it.
export function ColdReturnDivider({ session }) {
  const { visible, keep, pending, toggle } = useColdReturn(session);
  const line = useRef(null);
  const offered = visible && !keep && !pending;
  useLayoutEffect(() => {
    const el = line.current;
    if (!el || !offered || typeof requestAnimationFrame !== "function") return;
    // Never opt into clearing on the frame that first inserts the line.
    let frame = requestAnimationFrame(() => {
      frame = requestAnimationFrame(() => { el.dataset.coldOffer = session.id; });
    });
    return () => { cancelAnimationFrame(frame); delete el.dataset.coldOffer; };
  }, [offered, session?.id]);
  if (!visible) return null;
  return (
    <div class="ud crd" ref={line}>
      <div class="ud-line">
        <span class="ud-label" role="status">
          {keep ? "Keeping old tool output" : "Old tool output clears when you send"}
        </span>
        <button type="button" class="ud-action" disabled={pending} onMouseDown={keepFocus} onClick={toggle}>
          {keep ? "Undo" : "Keep it"}
        </button>
      </div>
      {!keep && <p class="crd-note">Every message stays</p>}
    </div>
  );
}
