// onViewportSettled — calls `sync` now and whenever the viewport may have
// changed. Safari can report its final visual-viewport height a frame or two
// after it sends the event, especially when an installed PWA returns to the
// foreground, so each change is sampled immediately and again once it settles.
// Returns the function that stops it.
export function onViewportSettled(sync) {
  const vv = window.visualViewport;
  let frame = null;
  let timer = null;
  const cancel = () => {
    if (frame !== null) cancelAnimationFrame(frame);
    if (timer !== null) clearTimeout(timer);
  };
  const schedule = () => {
    sync();
    cancel();
    frame = requestAnimationFrame(sync);
    timer = setTimeout(sync, 180);
  };
  const onVisibility = () => {
    if (document.visibilityState === "visible") schedule();
  };
  vv.addEventListener("resize", schedule);
  vv.addEventListener("scroll", schedule);
  window.addEventListener("resize", schedule);
  window.addEventListener("orientationchange", schedule);
  document.addEventListener("visibilitychange", onVisibility);
  schedule();
  return () => {
    vv.removeEventListener("resize", schedule);
    vv.removeEventListener("scroll", schedule);
    window.removeEventListener("resize", schedule);
    window.removeEventListener("orientationchange", schedule);
    document.removeEventListener("visibilitychange", onVisibility);
    cancel();
  };
}
