import { useRef } from "preact/hooks";
import { tap } from "../../../data/haptics.js";
import { Search } from "lucide-preact";
import { SessionForYouButton } from "../../../components/ForYou/SessionForYou.jsx";
import {
  mobileSessionsDoorLabel,
  mobileTitleChipPresentation,
  nextMobileTitleRipple,
} from "../MobileConversationScreen/attention-model.js";
import { MobileTitleChip } from "../MobileTitleChip/MobileTitleChip.jsx";
import "./MobileChrome.css";

// MobileChrome — the phone's header: three capsules floating over the top of
// the transcript. Markup and CSS are the catalogue's (catalog/zones-lab.jsx
// `Phone` chrome, zones-lab.css the `.zl-chrome` / `.zl-cap` / `.zl-burger` /
// `.zl-cap-badge` block), MOVED here rather than imitated: the classes
// travelled with the rules, so the row IS the accepted design instead of a
// translation of it. The catalogue imports this component now, which is what
// makes one definition rather than two.
//
// What is NOT the catalogue's is everything the prototype never had, grafted
// on top: the sessions door opens the SessionDrawer that already exists, the
// right capsule opens that drawer on its create step, the middle capsule
// opens THIS session's panel (the dossier the desktop opens from its crumb),
// and the attention badge is conditional — yellow / red / mauve by the
// session that wants you, re-keyed by arrival so a new arrival restarts its
// finite ripple without looping. The catalogue always painted a yellow dot;
// production only mounts it when another session actually needs you.
//
// The badge lives on the sessions door: it says "another session wants you",
// so it belongs on the button that goes to them rather than on the name of
// the one you are already reading.

export function MobileChrome({
  title,
  attention = {},
  open = false,
  onToggle,
  panelOpen = false,
  onPanel,
  forYouOpen = false,
  inboxCount = 0,
  // alert — THIS session's alarm, on the capsule that opens this session's
  // panel. Distinct from `attention`, which is about the OTHER sessions and
  // lives on the left capsule.
  alert = "",
  // owner — set only in an OWNER's own conversation: its face goes in the
  // title capsule, left of the name.
  owner = null,
  // below — a quiet row under the three capsules. Today that is the Owner
  // chip: it belongs with the header (it is about this conversation) but not
  // INSIDE the capsule row, which already does three jobs (CRITERIO §3).
  below,
  // forYou — For you OF THIS conversation (an owner's includes its sessions):
  // how much waits on you and how much News is unread. Always there, top
  // right, quiet when empty; one tap opens the sheet with its items.
  forYouCount = 0,
  forYouNews = 0,
  onForYou,
  // onSearch — search inside this conversation; the bar takes this row's place.
  onSearch,
}) {
  const base = mobileTitleChipPresentation(attention);
  // Events are global and wait in the drawer behind ☰, so they light its dot
  // too (calm blue unless other sessions are already more urgent).
  const presentation = inboxCount > 0 && !base.hasAttention
    ? { ...base, hasAttention: true, tone: "unseen" }
    : base;
  const doorPointer = useRef(null);
  const arrivalRef = useRef(0);
  const rippleRef = useRef(0);
  const nextRipple = nextMobileTitleRipple(arrivalRef.current, rippleRef.current, attention);
  arrivalRef.current = nextRipple.arrival;
  rippleRef.current = nextRipple.ripple;
  return (
    <header class="zl-chrome" data-below={below ? "true" : undefined}>
      <button
        type="button"
        class={`zl-cap zl-cap-left${presentation.hasAttention ? ` has-attention zl-cap-attention-${presentation.tone}` : ""}`}
        onPointerDown={(e) => { doorPointer.current = e.pointerType; }}
        onClick={(e) => {
          // Older WebKit sends a MouseEvent for a touch click.
          const pointer = e.pointerType || (e.detail > 0 && doorPointer.current);
          doorPointer.current = null;
          if (!open && pointer === "touch") tap("impact");
          onToggle?.(!open);
        }}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-label={mobileSessionsDoorLabel(attention, inboxCount)}
      >
        <span class="zl-burger" aria-hidden="true" />
        {presentation.hasAttention && (
          <span key={rippleRef.current} class="zl-cap-badge" aria-hidden="true" />
        )}
      </button>
      <MobileTitleChip
        title={title}
        open={panelOpen}
        onToggle={onPanel}
        alert={alert}
        owner={owner}
      />
      {onSearch && (
        <button type="button" class="zl-cap zl-cap-search" onClick={onSearch} aria-label="Search this conversation">
          <Search aria-hidden="true" />
        </button>
      )}
      {onForYou && (
        <SessionForYouButton phone waiting={forYouCount} unread={forYouNews} open={forYouOpen} onClick={onForYou} />
      )}
      {below && <div class="zl-chrome-below">{below}</div>}
    </header>
  );
}
