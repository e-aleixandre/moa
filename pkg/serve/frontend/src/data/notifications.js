// notifications.js — toasts, sound, browser notifications, vibration

let toasts = [];
let toastListeners = new Set();

export function getToasts() { return toasts; }
export function subscribeToasts(fn) {
  toastListeners.add(fn);
  return () => toastListeners.delete(fn);
}

function notifyToastListeners() {
  toastListeners.forEach(fn => fn(toasts));
}

// addToast returns the id it assigned so a caller that has to REPLACE its own
// toast (wake-on-event coalesces a burst of arrivals into a single count) can
// remove the previous one instead of stacking a second.
export function addToast(toast) {
  // A caller that owns a toast by identity passes its own id and the same toast
  // raised again replaces itself. Anyone else gets a generated one that never
  // replaces anything, as before.
  const own = toast.id !== undefined;
  const id = own ? toast.id : Date.now() + Math.random();
  toasts = [...(own ? toasts.filter((t) => t.id !== id) : toasts), { ...toast, id }];
  notifyToastListeners();
  if (!toast.sticky) setTimeout(() => removeToast(id), toast.duration ?? 5000);
  return id;
}

// addSessionToast raises a toast for an event of a session, and is the one
// place that decides whether that session speaks to the user at all: a session
// an owner launched (origin "owner", not the owner's own conversation) reports
// to its owner instead, unless the user detached it. Returns null when nothing was raised.
export function addSessionToast(session, toast) {
  if (session?.origin === 'owner' && session?.kind !== 'owner' && !session?.detachedOwnerId) return null;
  return addToast(toast);
}

export function removeToast(id) {
  toasts = toasts.filter(t => t.id !== id);
  notifyToastListeners();
}

const BEEP_SECONDS = 0.15;
const BEEP_SAFETY_MS = 1000;
let beepActive = false;

// playNotificationBeep plays a short tone on a throwaway AudioContext. The
// context is always closed when the tone ends, on failure, or after a safety
// timeout: an idle context keeps an iOS audio session alive in the background
// and later breaks calls. A beep already in flight absorbs concurrent calls.
export function playNotificationBeep() {
  if (beepActive) return;
  const Ctx = window.AudioContext || window.webkitAudioContext;
  if (!Ctx) return;
  beepActive = true;
  let ctx = null;
  let timer = null;
  const finish = () => {
    clearTimeout(timer);
    beepActive = false;
    try { ctx?.close()?.catch?.(() => {}); } catch (_) { /* ignore */ }
  };
  try {
    ctx = new Ctx();
    timer = setTimeout(finish, BEEP_SAFETY_MS);
    const start = () => {
      try {
        if (ctx.state !== 'running') return finish();
        const osc = ctx.createOscillator();
        const gain = ctx.createGain();
        const t = ctx.currentTime;
        osc.frequency.value = 880;
        gain.gain.setValueAtTime(0.0001, t);
        gain.gain.exponentialRampToValueAtTime(0.2, t + 0.02);
        gain.gain.exponentialRampToValueAtTime(0.0001, t + BEEP_SECONDS);
        osc.connect(gain);
        gain.connect(ctx.destination);
        osc.onended = finish;
        osc.start(t);
        osc.stop(t + BEEP_SECONDS);
      } catch (_) { finish(); }
    };
    if (ctx.state === 'running') start();
    else Promise.resolve(ctx.resume()).then(start, finish);
  } catch (_) { finish(); }
}

function browserNotify(title, body) {
  if (!document.hidden) return;
  if ('Notification' in window && Notification.permission === 'granted') {
    new Notification(title, { body });
  }
}

// alertAway adds what a toast alone does not: a session the user is not
// looking at reached a point that matters. Toasts that answer the user's own
// action never come through here.
export function alertAway(title, body, soundEnabled) {
  if (soundEnabled) playNotificationBeep();
  browserNotify(title, body);
  // Chromium blocks vibration until the page has had a tap; skip rather than log.
  if (navigator.vibrate && navigator.userActivation?.hasBeenActive !== false) navigator.vibrate(200);
}

// Question/permission — called for non-visible sessions. `detail` says what
// the session waits on; without one the toast only says it needs attention.
export function triggerAttention(session, detail, soundEnabled) {
  const title = session.title || 'Untitled';
  detail ||= 'needs attention';
  if (addSessionToast(session, { sessionId: session.id, title, detail, type: 'attention' }) === null) return;
  alertAway(title, detail, soundEnabled);
}

// A run of a non-visible session failed: one Failed toast that names the
// session, with the same alert as a question.
export function triggerFailed(session, detail, soundEnabled) {
  const title = session.title || 'Untitled';
  detail ||= 'Run failed';
  if (addSessionToast(session, { sessionId: session.id, title, detail, type: 'error' }) === null) return;
  alertAway(title, detail, soundEnabled);
}

// Turn done — called from state.js when a non-visible session finishes.
// Always shows a toast (the session isn't on screen). Sound/browser
// notifications only fire when the tab is hidden (background use).
export function triggerDone(session, soundEnabled) {
  const title = session.title || 'Untitled';

  if (addSessionToast(session, { sessionId: session.id, title, type: 'done' }) === null) return;

  if (document.hidden) {
    if (soundEnabled) playNotificationBeep();
    browserNotify(title, 'Turn finished');
    if (navigator.vibrate) navigator.vibrate(100);
  }
}
