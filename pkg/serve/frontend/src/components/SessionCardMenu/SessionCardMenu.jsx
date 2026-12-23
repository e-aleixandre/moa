import { Archive, ArchiveRestore, Copy, MoreHorizontal, PhoneCall, Trash2 } from "lucide-preact";
import { useCallback, useEffect, useRef, useState } from "preact/hooks";
import { ActionMenu } from "../ActionMenu/ActionMenu.jsx";
import { copyToClipboard } from "../../data/util/format.js";
import "./SessionCardMenu.css";

// cardMenuActions — the actions of the ⋯ menu as data, so the phone's
// long-press sheet (layout/Sidebar) lists exactly the same ones. Delete is
// two steps: "Delete…" asks (onAskDelete, which keeps the menu open), and only
// the confirmed label deletes.
export function cardMenuActions({
  session, owner = false, onClose, onReopen, onDelete, onCall, callState = "",
  confirmingDelete = false, onAskDelete,
}) {
  const noun = owner ? "owner" : "session";
  return [
    ...(owner && onCall && !session.saved && callState !== "here"
      ? [{
          id: "call",
          icon: PhoneCall,
          label: "Call",
          disabled: callState === "elsewhere",
          title: callState === "elsewhere" ? "Hang up your other call first" : undefined,
          onClick: () => onCall(),
        }]
      : []),
    session.saved
      ? { id: "reopen", icon: ArchiveRestore, label: `Reopen ${noun}`, onClick: () => onReopen?.(session.id) }
      : { id: "close", icon: Archive, label: `Close ${noun}`, onClick: () => onClose?.(session.id) },
    { id: "copy", icon: Copy, label: `Copy ${noun} ID`, onClick: () => copyToClipboard(session.id) },
    ...(owner ? [] : [confirmingDelete
      ? { id: "delete", icon: Trash2, label: "Delete — this cannot be undone", danger: true, onClick: () => onDelete?.(session.id) }
      : { id: "delete", icon: Trash2, label: "Delete…", danger: true, closeOnClick: false, onClick: () => onAskDelete?.() }]),
  ];
}

// SessionCardMenu keeps session lifecycle actions with the session card while
// leaving card selection to the caller. It owns the popup lifecycle so mobile
// and desktop retain identical click-outside, Escape, and keyboard behavior.
export function SessionCardMenu({
  session,
  onClose,
  onReopen,
  onDelete,
  scrollContainerSelector,
  // An owner row uses this same menu and gesture. Its "session" is the owner
  // (`saved` = closed), the wording says so, and Delete is not offered: it
  // would leave the owner's sessions without an owner.
  owner = false,
  // An open owner can be called from here. `callState` is "" (free), "here"
  // (already on a call with it: nothing to offer, the row opens the call bar)
  // or "elsewhere" (another call runs: shown, but resting).
  onCall,
  callState = "",
}) {
  const [open, setOpen] = useState(false);
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const rootRef = useRef(null);

  // The menu leaves with the item that has the focus in it, so the row takes
  // the focus back first.
  const onOpenChange = useCallback((next) => {
    const active = document.activeElement;
    if (!next && active?.closest?.(".action-menu-list") && rootRef.current?.contains(active)) {
      rootRef.current.querySelector(".session-card-menu-button")?.focus({ preventScroll: true });
    }
    setOpen(next);
  }, []);

  useEffect(() => {
    if (!open) setConfirmingDelete(false);
  }, [open]);

  const stop = (event) => event.stopPropagation();

  const actions = cardMenuActions({
    session, owner, onClose, onReopen, onDelete, onCall, callState,
    confirmingDelete, onAskDelete: () => setConfirmingDelete(true),
  });

  return (
    <div class="session-card-menu" ref={rootRef} onClick={stop}>
      <ActionMenu
        actions={actions}
        open={open}
        onOpenChange={onOpenChange}
        icon={MoreHorizontal}
        label={owner ? "Owner actions" : "Session actions"}
        triggerClass="session-card-menu-button"
        triggerSize={16}
        placement="auto"
        align="end"
        scrollContainerSelector={scrollContainerSelector}
      />
    </div>
  );
}
