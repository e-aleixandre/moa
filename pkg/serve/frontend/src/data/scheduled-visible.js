// scheduled-visible.js — what every scheduled task is doing, said in the
// user's terms (project, who set it, when it fires next, how long it has been
// running) instead of session ids. Pure decisions; the rows live in
// components/Tasks/ScheduledVisible.jsx.
import { isRepeat, isScheduled, stateOf, whenShort, inWords, clock, wall, WEEKDAY_NAMES, hhmm } from './schedule-model.js';
import { projectName } from './util/format.js';

// openTemplates — every scheduled task that is not finished.
export function openTemplates(list) {
  return (list || []).filter((t) => isScheduled(t) && t.status !== 'done' && !t.archived_at);
}

// staleKind — a once task whose moment has passed and that will not run by
// itself: never sent (failed), or sent and never finished. It stays until the
// user deletes it. A recurring task is never stale: it runs again.
export function staleKind(t) {
  if (isRepeat(t)) return '';
  const s = stateOf(t);
  if (s === 'failed') return 'failed';
  if (s === 'scheduled' && !t.next) return 'unfinished';
  return '';
}

// runState — what a once task that already fired is doing: 'waiting' until its
// run gets into its session, 'running' while that session works, '' otherwise.
// `sessions` is the directory by id (data/tasks.js).
export function runState(t, sessions = {}) {
  const last = t.run_stats?.last;
  if (staleKind(t) !== 'unfinished' || !last) return '';
  if (last.state === 'ready' || (last.state === 'assigned' && !last.admitted_at && !last.withdrawn)) return 'waiting';
  const session = last.state === 'assigned' && last.admitted_at && sessions[last.session_id];
  return session && (session.state === 'running' || session.state === 'permission') ? 'running' : '';
}

// neverFinished — it was sent, nothing is working on it and nobody closed it.
export function neverFinished(t, sessions) {
  return staleKind(t) === 'unfinished' && !runState(t, sessions);
}

// recurrenceWords — the rule in the viewer's clock: a daily run at 09:00 UTC
// reads "Every day at 11:00" in Madrid. Day and time come together from the
// next run, which the server computed in the template's zone, so a Monday
// 00:30 UTC run reads "Every Sunday at 20:30" in New York. A monthly day that
// lands on another day locally would change with the month's length: that
// rule is said in the template's own zone.
export function recurrenceWords(t, tz) {
  if (!isRepeat(t)) return 'Once';
  const r = t.when.rule;
  const home = t.tz || 'UTC';
  if (!t.next) return ruleWords(r, r.dow, home === tz ? hhmm(r.h, r.mi) : `${hhmm(r.h, r.mi)} ${home}`);
  const here = wall(t.next, tz);
  const there = wall(t.next, home);
  if (r.freq === 'monthly' && here.d !== there.d) return ruleWords(r, r.dow, `${hhmm(there.h, there.mi)} ${home}`);
  const shift = (here.dow - there.dow + 7) % 7;
  return ruleWords({ ...r, shift }, ((r.dow ?? 0) + shift) % 7, clock(t.next, tz));
}

function ruleWords(r, dow, at) {
  if (r.freq === 'daily') return `Every day at ${at}`;
  if (r.freq === 'weekdays') {
    if (!r.shift) return `Weekdays at ${at}`;
    return `${WEEKDAY_NAMES[(1 + r.shift) % 7]} to ${WEEKDAY_NAMES[(5 + r.shift) % 7]} at ${at}`;
  }
  if (r.freq === 'weekly') return `Every ${WEEKDAY_NAMES[dow]} at ${at}`;
  if (r.freq === 'monthly') return `Every month on day ${r.dom} at ${at}`;
  return at;
}

export function nextWords(t, now, tz) {
  if (stateOf(t) === 'paused') return 'Paused';
  if (!t.next) return '';
  return t.next - now < 3 * 3600000 ? inWords(t.next, now) : whenShort(t.next, now, tz);
}

// dueWords — when it fires next: in words within the hour, by the clock after.
export function dueWords(t, now, tz) {
  if (stateOf(t) === 'paused') return 'Paused';
  if (!t.next) return '';
  return t.next - now < 3600000 ? inWords(t.next, now) : whenShort(t.next, now, tz);
}

// daysWords — the rule beside dueWords, which already says the time.
export function daysWords(t, tz) {
  if (!isRepeat(t)) return '';
  const rule = recurrenceWords(t, tz);
  return stateOf(t) === 'paused' ? rule : rule.replace(/ at \d.*$/, '');
}

// waitsForYou — a run of it waits for Run or Skip, paused or not.
export function waitsForYou(t) {
  return stateOf(t) === 'late' || (t.late_count || 0) > 0;
}

// didNotRun — its last run was never sent, paused or not. Something the user
// counted on did not happen.
export function didNotRun(t) {
  return stateOf(t) === 'failed' || t.run_stats?.last?.state === 'failed';
}

// rank — what a task is now: it waits for the user, was not sent, is going on,
// fires next, or is paused.
const [WAITS, MISSED, GOING, NEXT, PAUSED] = [0, 1, 2, 3, 4];
const rankOf = (sessions) => (t) => (waitsForYou(t) ? WAITS : didNotRun(t) ? MISSED : runState(t, sessions) ? GOING : stateOf(t) === 'paused' ? PAUSED : NEXT);
const missedAt = (t) => (isRepeat(t) ? t.run_stats?.last?.due_at : t.when?.at) || 0;

// scheduledView — what the Scheduled section of Tasks shows. Short, it is
// every task that needs the user (waiting for them, or not sent) or is going
// on, however many, and what fires next up to `limit`, in one list; `all` lays out every
// task under its project. A once task that was sent and never finished is
// history: it asks for nothing and goes last, apart. `order` is the rows top
// to bottom, for the keyboard. `seen` holds tasks as they were before being
// paused in front of the user: with nothing pending, those keep their place
// among what fires next, for Resume to be there.
export function scheduledView(list, { all = false, limit = 6, seen, sessions } = {}) {
  const rank = rankOf(sessions);
  const place = (t) => {
    const before = rank(t) === PAUSED && seen?.get(t.id);
    return before ? { rank: NEXT, next: before.next } : { rank: rank(t), next: t.next };
  };
  const old = (t) => neverFinished(t, sessions);
  const rows = openTemplates(list);
  const past = rows.filter(old).sort((a, b) => (b.when?.at || 0) - (a.when?.at || 0) || a.id - b.id);
  const live = rows.filter((t) => !old(t)).sort((a, b) => {
    const p = place(a);
    const q = place(b);
    if (p.rank !== q.rank) return p.rank - q.rank;
    if (p.rank === MISSED && missedAt(a) !== missedAt(b)) return missedAt(b) - missedAt(a);
    return (p.next || Infinity) - (q.next || Infinity) || a.id - b.id;
  });
  const needed = live.filter((t) => rank(t) < NEXT).length;
  let cut = Math.max(limit, needed);
  // "Show 1 more" would take the room of the row it hides.
  if (!past.length && live.length === cut + 1) cut = live.length;
  const short = live.slice(0, cut);
  const groups = all ? byProject(live, place) : [];
  return {
    total: rows.length,
    waiting: rows.filter(waitsForYou).length,
    short,
    groups,
    past,
    hidden: rows.length - short.length,
    hiddenPaused: live.slice(cut).filter((t) => stateOf(t) === 'paused').length,
    order: all ? [...groups.flatMap((g) => g.rows), ...past] : short,
  };
}

// projectOf — the project's name: its folder, never its key.
export function projectOf(t) {
  return projectName(t.project_cwd || '') || 'No project';
}

// creatorWords — who set it, as the owner thinks of it: an owner by name,
// "an agent" for any other session, "you" when no session did.
export function creatorWords(t, owners = []) {
  const sid = t.created_by_session_id;
  if (!sid) return 'Set by you';
  const own = owners.find((o) => o.session_id === sid);
  return own ? `Set by ${own.name}` : 'Set by an agent';
}

const day = (ms, tz) => new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short', timeZone: tz }).format(ms);

export function runsWords(t, tz) {
  const s = t.run_stats;
  if (!s || !s.ran) return '';
  return isRepeat(t) ? `${s.ran} run${s.ran === 1 ? '' : 's'} since ${day(s.first_at, tz)}` : '';
}

// Cost is unknown until the server reports it; it is never shown as zero.
export function costWords(t) {
  const c = t.run_stats?.cost_usd;
  return Number.isFinite(c) ? `$${c.toFixed(2)}` : 'cost unknown';
}

// runTotals — the head of Runs in the detail: how many so far and what they
// cost, when it was measured.
export function runTotals(t, tz) {
  const runs = runsWords(t, tz);
  return runs && Number.isFinite(t.run_stats.cost_usd) ? `${runs} · ${costWords(t)}` : runs;
}

// byProject — rows grouped under their project (its key: two folders with
// the same name are two projects): what needs you first, then recurring, once and
// paused, each by next run. A name shared by several projects carries its parent
// folder to tell them apart.
export function byProject(rows, place = (t) => ({ rank: rankOf()(t), next: t.next })) {
  const m = new Map();
  for (const t of rows) {
    const k = t.project_key || t.project_cwd || '';
    if (!m.has(k)) m.set(k, []);
    m.get(k).push(t);
  }
  // Among what fires next, recurring before once.
  const order = (t) => { const { rank } = place(t); return rank === NEXT && !isRepeat(t) ? NEXT + 0.5 : rank; };
  const groups = [...m.entries()].map(([key, list]) => ({ key, name: projectOf(list[0]), rows: list.sort((a, b) => order(a) - order(b) || (place(a).next || Infinity) - (place(b).next || Infinity) || a.id - b.id) }));
  const seen = {};
  for (const g of groups) seen[g.name] = (seen[g.name] || 0) + 1;
  for (const g of groups) if (seen[g.name] > 1) g.name = parentName(g.rows[0].project_cwd) || g.name;
  return groups.sort((a, b) => b.rows.filter(isRepeat).length - a.rows.filter(isRepeat).length || a.name.localeCompare(b.name));
}

function parentName(cwd = '') {
  const parts = cwd.split('/').filter(Boolean);
  return parts.length > 1 ? parts.slice(-2).join('/') : '';
}

// watchList — For you's "Running on its own": recurring tasks an agent set
// that have run at least three times and that nobody has reviewed (Keep).
export function watchList(list) {
  return openTemplates(list).filter((t) => isRepeat(t) && t.created_by_session_id && stateOf(t) !== 'paused' && (t.run_stats?.ran || 0) >= 3 && !t.kept_at);
}

// watchFolded — "Running on its own" starts folded once more than two tasks
// ask (like Requests); the user's own choice wins as soon as he makes one.
export function watchFolded(chosen, count) {
  return chosen ?? count > 2;
}
