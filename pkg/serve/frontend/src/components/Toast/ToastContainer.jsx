import { useState, useEffect, useCallback } from "preact/hooks";
import { usePresenceList } from "../../hooks/usePresence.js";
import { useFlip } from "../../hooks/useFlip.js";
import { getToasts, subscribeToasts, removeToast } from "../../data/notifications.js";
import { openOrLoadSession } from "../../data/session-actions.js";
import { Toast } from "./Toast.jsx";
import "./ToastContainer.css";

// TONE maps the notification `type` carried on a toast (attention / done /
// success / error / info — set by notifications.js) to the Toast primitive's
// tone (attention / success / error / info). `done` → success is the only rename.
const TONE = {
  attention: "attention",
  done: "success",
  success: "success",
  error: "error",
  info: "info",
};

// ToastContainer — global toast stack. Subscribes to the shared toast
// queue (notifications.js) and renders each entry via the Toast primitive.
// Mounted ONCE in app.jsx so it's global to desktop and mobile. Clicking a
// toast that carries a sessionId brings that session into view (openSession
// handles both layouts) and dismisses it; `onOpen` is that same gesture for a
// destination that is not a session (wake-on-event's inbox).
export function ToastContainer() {
  const [toasts, setToasts] = useState(getToasts());
  useEffect(() => subscribeToasts(setToasts), []);
  // A dismissed toast leaves the way it came (motion language, rule 2), and
  // the ones below it close the gap by moving rather than jumping (rule 4).
  const shown = usePresenceList(toasts, (t) => t.id);
  const stackRef = useFlip([shown.map((s) => `${s.item.id}${s.leaving ? "-" : ""}`).join("\n")]);

  const handleClick = useCallback((toast) => {
    if (toast.onOpen) toast.onOpen();
    else if (toast.sessionId) openOrLoadSession(toast.sessionId);
    removeToast(toast.id);
  }, []);

  if (shown.length === 0) return null;

  return (
    <div class={`toast-stack${shown.some((s) => s.item.sticky) ? " has-sticky" : ""}`} ref={stackRef}>
      {shown.map(({ item: t, leaving }) => (
        <Toast
          key={t.id}
          data-flip={t.id}
          class={leaving ? "is-leaving" : undefined}
          aria-hidden={leaving || undefined}
          tone={TONE[t.type] || "info"}
          title={t.title}
          detail={t.detail}
          scrollDetail={t.scrollDetail}
          action={t.action ? {
            ...t.action,
            onClick: (event) => {
              t.action.onClick?.(event);
              removeToast(t.id);
            },
          } : undefined}
          onDismiss={() => { t.onDismiss?.(); removeToast(t.id); }}
          onClick={t.sessionId || t.onOpen ? () => handleClick(t) : undefined}
          style={t.sessionId || t.onOpen ? "cursor:pointer" : undefined}
        />
      ))}
    </div>
  );
}
