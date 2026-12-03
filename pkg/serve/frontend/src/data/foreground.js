// Foreground lifecycle: tells a short trip to the background (switching apps
// for a few seconds) from a long one. A short one leaves the sockets as they
// were — the caller checks they still carry traffic before trusting them — and
// a long one, or a page restored from the back/forward cache, rebuilds
// everything because its sockets may be closed or silently half-open.

export const SHORT_ABSENCE_MS = 10000;

// watchForeground calls onHide once when the page goes away (hidden or
// pagehide) and onReturn({ short }) once when it is visible again. Returns a
// function that stops watching.
export function watchForeground({
  onHide, onReturn,
  doc = globalThis.document, win = globalThis.window, now = () => Date.now(),
}) {
  if (!doc || !win) return () => {};
  // A page that starts hidden has no recent foreground to keep.
  let hiddenAt = doc.visibilityState === 'visible' ? null : -Infinity;
  const hide = () => {
    if (hiddenAt !== null) return;
    hiddenAt = now();
    onHide();
  };
  const show = ({ restored = false } = {}) => {
    if (doc.visibilityState !== 'visible' || hiddenAt === null) return;
    const short = !restored && now() - hiddenAt < SHORT_ABSENCE_MS;
    hiddenAt = null;
    onReturn({ short });
  };
  const onVisibility = () => {
    if (doc.visibilityState === 'visible') show();
    else hide();
  };
  // persisted: restored from the back/forward cache, whose sockets the browser
  // closed on the way in.
  const onPageShow = (e) => { if (e?.persisted) show({ restored: true }); };
  doc.addEventListener('visibilitychange', onVisibility);
  win.addEventListener('pagehide', hide);
  win.addEventListener('pageshow', onPageShow);
  return () => {
    doc.removeEventListener('visibilitychange', onVisibility);
    win.removeEventListener('pagehide', hide);
    win.removeEventListener('pageshow', onPageShow);
  };
}
