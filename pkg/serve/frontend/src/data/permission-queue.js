// The permissions a session waits on, oldest first, in the order the server
// asks them. `pendingPerm` is the one every screen shows and answers: always the
// first, so a new one waits its turn instead of taking its place, and the next
// is there as soon as the first is answered, cancelled or gone.

function patch(pendingPerms) {
  return { pendingPerms, pendingPerm: pendingPerms[0] || null };
}

const queue = (session) => session?.pendingPerms || [];

// The server's own list, from a snapshot. `pending_permission` alone is a server
// that only tells the first.
export function snapshotPermissions(data) {
  return patch(data.pending_permissions || (data.pending_permission ? [data.pending_permission] : []));
}

export function withPermission(session, perm) {
  const waiting = queue(session);
  return waiting.some((p) => p.id === perm.id) ? patch(waiting) : patch([...waiting, perm]);
}

export function withoutPermission(session, id) {
  return patch(queue(session).filter((p) => p.id !== id));
}
