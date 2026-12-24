import { useColdReturn } from "../../hooks/useColdReturn.js";
import "../UnreadDivider/UnreadDivider.css";
import "./ColdReturnDivider.css";

// The draft keeps the focus, and the phone its keyboard.
const keepFocus = (e) => e.preventDefault();

// ColdReturnDivider — the line at the end of a conversation whose cache has
// expired: what sending will clear, and the one tap that keeps it.
export function ColdReturnDivider({ session }) {
  const { visible, keep, pending, toggle } = useColdReturn(session);
  if (!visible) return null;
  return (
    <div class="ud crd">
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
