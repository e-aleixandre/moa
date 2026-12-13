// The API is in log order, not display order. Resolve current position and
// continuations once, before sorting, searching or paging the timeline.
export function normalizeBranchPoint(raw) {
  const ts = typeof raw.timestamp === 'number' ? raw.timestamp : 0;
  const timestampMs = ts > 1e12 ? ts : ts * 1000;
  const role = raw.role === 'assistant' ? 'assistant' : 'user';
  const source = typeof raw.source === 'string' ? raw.source : '';
  return {
    entryId: raw.entry_id,
    label: raw.label || '',
    role,
    source,
    // Only what the user typed comes back to the composer (an invoked skill
    // comes back as the /command they typed); a message the owner
    // or the parent agent injected keeps the inclusive branch, as in the
    // transcript.
    editable: role === 'user' && (source === '' || source === 'skill'),
    timestampMs,
    parentId: raw.parent_id,
    midTurn: !!raw.mid_turn,
    isCurrentPath: !!raw.is_current_path,
  };
}

export function foldSearch(text) {
  return text.normalize('NFD').replace(/\p{Mn}/gu, '').toLowerCase().replaceAll('\u00a0', ' ');
}

// branch_count counts *raw* children (including tools). Only continuations
// backed by actual navigable points belong in a selector. A legacy response
// without edges still supports every point, but can't advertise a fork.
export function normalizeBranchPoints(list) {
  if (!Array.isArray(list)) return [];
  // Older servers omit parent_id on *every* point. The current API always
  // sends mid_turn, even for an unanswered root with no edges at all.
  const hasAncestry = list.some(raw => 'parent_id' in raw || 'mid_turn' in raw);
  const points = list.map((raw) => ({
    isRoot: hasAncestry && !raw.parent_id,
    ...normalizeBranchPoint(raw),
    search: foldSearch(raw.label || ''),
    children: [],
    endId: raw.entry_id,
  }));
  const byId = new Map(points.map(p => [p.entryId, p]));
  for (const p of points) byId.get(p.parentId)?.children.push(p);
  // Bottom up, follow the last continuation through nested forks. Switching
  // resumes that branch at its tip, even if the tip is a user message.
  for (let i = points.length - 1; i >= 0; i--) {
    const p = points[i];
    if (p.children.length) p.endId = p.children.at(-1).endId;
  }
  return points;
}

export function matchingPoints(points, filter, query, newest) {
  const matches = points.filter(p =>
    (filter !== 'You' || p.editable) && (filter !== 'Forked' || p.children.length > 1) &&
    (!query || p.search.includes(query)));
  // Stable sort then reverse also puts the later log entry first on ties.
  matches.sort((a, b) => a.timestampMs - b.timestampMs);
  return newest ? matches.reverse() : matches;
}

export function groupDays(points, now = Date.now()) {
  const today = new Date(now);
  today.setHours(0, 0, 0, 0);
  const yesterday = new Date(today);
  yesterday.setDate(today.getDate() - 1);
  const days = [];
  for (const p of points) {
    const date = new Date(p.timestampMs);
    const day = date.setHours(0, 0, 0, 0);
    if (days.at(-1)?.day !== day) {
      const title = !p.timestampMs ? 'Undated' : day === +today ? 'Today' : day === +yesterday ? 'Yesterday'
        : date.toLocaleDateString('en-US', { month: 'short', day: 'numeric',
          year: date.getFullYear() === today.getFullYear() ? undefined : 'numeric' });
      days.push({ day, title, points: [] });
    }
    days.at(-1).points.push(p);
  }
  return days;
}

// currentPathTipId returns the entryId of the point that is both on the
// current path AND has no other current-path point after it — i.e. the tip
// ("you are here"). Points are assumed to come from the backend in tree order
// (oldest to newest); the tip is the LAST point with isCurrentPath true.
export function currentPathTipId(points) {
  let tip = null;
  for (const p of points) {
    if (p.isCurrentPath) tip = p.entryId;
  }
  return tip;
}

// isJumpable tells whether a point can be rewound to: an assistant turn must
// not be the current tip (rewinding there would be a no-op) — everything else,
// including earlier points on the current path, is a valid jump target since it
// starts a new branch. One of your own messages is always a target, even as the
// tip: rewinding it goes to just before it, which is the way to take back the
// message the provider just rejected.
export function isJumpable(point, tipId) {
  return point.editable === true || point.entryId !== tipId;
}
