import { useRef } from "preact/hooks";
import { createPortal } from "preact/compat";
import { MobileSheet } from "../mobile/MobileSheet/MobileSheet.jsx";

// PlusSheet — the phone's `+`: a sheet of actions instead of the desktop's
// floating popover (decisions/hojas-en-movil). The trigger wears `.zl-attach`
// like the plain file picker; the sheet is portalled into the conversation
// screen (`.mconv`), where every other sheet lives. An action is
// { id, icon?, label, onClick, active?, disabled? }.
export function PlusSheet({ actions, open, onOpenChange, icon: TriggerIcon, label, disabled }) {
  const triggerRef = useRef(null);
  const host = open ? triggerRef.current?.closest(".mconv") : null;
  const run = (action) => {
    onOpenChange(false);
    action.onClick?.();
  };
  return (
    <>
      <button
        type="button"
        ref={triggerRef}
        class={`zl-attach zl-attach-plus${open ? " is-open" : ""}`}
        aria-label={label}
        title={label}
        aria-haspopup="dialog"
        aria-expanded={open}
        disabled={disabled}
        onClick={() => onOpenChange(!open)}
      >
        <TriggerIcon size={18} aria-hidden="true" />
      </button>
      {host && createPortal(
        <MobileSheet open={open} onClose={() => onOpenChange(false)} title={label}>
          <div class="plus-sheet-list">
            {actions.map((action) => {
              const Icon = action.icon;
              return (
                <button
                  key={action.id}
                  type="button"
                  class={`plus-sheet-item${action.active ? " is-active" : ""}`}
                  aria-pressed={action.active || undefined}
                  disabled={action.disabled || undefined}
                  onClick={() => run(action)}
                >
                  {Icon && <Icon size={18} aria-hidden="true" />}
                  <span>{action.label}</span>
                </button>
              );
            })}
          </div>
        </MobileSheet>,
        host,
      )}
    </>
  );
}
