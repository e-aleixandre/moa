import { mobileTitleChipLabel } from "../MobileConversationScreen/attention-model.js";
import { OwnerAvatarFor } from "../../../components/Owners/OwnerAvatar.jsx";
import "./MobileTitleChip.css";

// MobileTitleChip — the session's name, the middle capsule of the phone's
// header (MobileChrome). Markup and CSS are the catalogue's (catalog/zones-lab.jsx
// `Phone` the `.zl-cap.zl-chip` button, zones-lab.css `.zl-chip` / `.zl-chip-name`
// / `.zl-chev`), MOVED here rather than imitated. The catalogue imports
// MobileChrome now, so this is the only title chip in the product.
//
// What is NOT the catalogue's is everything the prototype never had, grafted
// on top: it is a door to THIS session's panel (the dossier), not to the
// session list; the accessible name says so. Events are global, so they do not
// live here: the ☰ door carries their attention dot and the drawer their count.

// owner — in an owner's own conversation, the owner's face sits left of the
// name, alive and in its real state: this conversation IS that owner. It is
// a fixed 20px and never shrinks; the name is what gives way (ellipsis), so
// the capsule keeps its width and never pushes ☰ or +.
export function MobileTitleChip({ title, open = false, onToggle, alert = "", owner = null }) {
  return (
    <button
      type="button"
      class={`zl-cap zl-chip${open ? " is-open" : ""}`}
      onClick={() => onToggle?.(!open)}
      aria-haspopup="dialog"
      aria-expanded={open}
      aria-label={alert
        ? `${mobileTitleChipLabel(title)}; ${alert}`
        : mobileTitleChipLabel(title)}
    >
      {owner && (
        <span class="zl-chip-face" aria-hidden="true">
          <OwnerAvatarFor owner={owner} state={owner.state} size={20} />
        </span>
      )}
      <span class="zl-chip-name">{title}</span>
      {/* This session's own alarm (the cache streak), on this session's own
          door. Yellow, and a dot rather than a number: the capsule is 44px of
          name and the count belongs in the sentence behind it. */}
      {alert && <span class="zl-chip-alert" aria-hidden="true" />}
      <svg class="zl-chev" viewBox="0 0 16 16" aria-hidden="true">
        <path d="M4.5 6.5L8 10l3.5-3.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
      </svg>
    </button>
  );
}
