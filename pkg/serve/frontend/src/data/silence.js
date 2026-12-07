// silence.js — "no pulse": a run that has gone quiet.
//
// The server decides (SessionInfo.silent_since, pkg/serve/silence.go): the
// session runs, asks nothing of the user, has no background job and nothing has
// happened on its bus for half an hour. The roster carries only the time of
// the last sign of life, so the field stays still while the silence lasts and
// the roster memo is not disturbed. The client only re-checks that the session
// still runs — a socket may have seen it end since the last poll — and prints
// the minutes.

export function silentMinutes(sess, now = Date.now()) {
  if (!sess?.silentSince || sess.state !== 'running' || sess.backgroundJobs > 0) return 0;
  return Math.max(1, Math.floor((now - sess.silentSince) / 60000));
}

export function silenceAge(minutes) {
  if (minutes < 60) return `${minutes} min`;
  const h = Math.floor(minutes / 60);
  return h < 24 ? `${h} h` : `${Math.floor(h / 24)} d`;
}

// silentSessions lists the quiet runs, the longest quiet first.
export function silentSessions(sessions, now = Date.now()) {
  return Object.values(sessions || {})
    .filter((s) => silentMinutes(s, now) > 0)
    .sort((a, b) => a.silentSince - b.silentSince);
}
