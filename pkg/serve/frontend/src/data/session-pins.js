// session-pins.js — what a conversation holds for the user besides its live
// work: what waits for his answer, the requests it made, and what is
// scheduled into it. The live bar's tally counts it and its panel lists it
// (layout/LiveBar); nothing else is pinned over the composer.
//
// What waits is For you's own list narrowed to this conversation, so the two
// say the same number. An owner's conversation answers for its whole team: a
// permission of one of its sessions is here too. An ordinary conversation
// leaves out what blocks it, which keeps its card.
import { isWaitingItem, orderWaiting } from './for-you.js';
import { forYouScopeIds } from './for-you-session.js';
import { openSessionRequests, sessionRecords } from './tasks-model.js';
import { inWords, scheduledRows, stateOf } from './schedule-model.js';

const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

// sessionPins gathers it, or null when there is nothing. `late` are the runs
// that wait for the user's OK; a paused template is in Tasks, not here.
// `held` is the question this session's owner has: listed, never counted as
// waiting for the user. `ask` is this conversation's own newest question, the one
// announced: a session's was not written to be read here first.
export function sessionPins({ waiting = [], held = null, tasks, sessionId = '' }) {
  const requests = openSessionRequests(sessionRecords(tasks, sessionId));
  const rows = scheduledRows(tasks?.scheduled);
  const late = rows.filter((t) => stateOf(t) === 'late');
  const upcoming = rows.filter((t) => stateOf(t) !== 'late' && stateOf(t) !== 'paused' && t.next);
  if (!waiting.length && !held && !requests.length && !late.length && !upcoming.length) return null;
  return { ask: waiting.find((it) => it.kind === 'question' && it.async && !it.from) || null, waiting, held, requests, late, upcoming };
}

// waitingOn is what waits for the user in a conversation, in For you's order.
// A question just asked is on its session before For you has read it.
export function waitingOn({ session, items, sessions, owners }) {
  if (!session?.id) return [];
  const ids = forYouScopeIds(session.id, sessions, owners);
  const team = owners.some((o) => o.session_id === session.id);
  const mine = items.filter((it) => isWaitingItem(it) && ids.has(it.session_id) && (team || it.async));
  const ask = session.pendingAsk;
  if (ask?.async && !ask.with_owner && ask.questions?.length > 0 && !mine.some((it) => it.id === ask.id || it.replaces?.includes(ask.id))) {
    mine.push({ ...ask, kind: 'question', session_id: session.id, since: ask.requested_at || new Date().toISOString() });
  }
  return orderWaiting(mine).map((it) => (it.session_id === session.id ? it : { ...it, from: sessions[it.session_id]?.title || 'A session' }));
}

// untilShort — the time to a run where there is no room for "in 49 min".
export function untilShort(ms, now) {
  const m = Math.max(0, Math.round((ms - now) / 60000));
  if (m < 1) return 'now';
  if (m < 60) return `${m}m`;
  if (m < 60 * 36) return `${Math.round(m / 60)}h`;
  return `${Math.round(m / 1440)}d`;
}

// pinsTally — the tally's own words. `waiting` is For you's number. A run that
// needs an OK is amber too, but apart and by its name, so the number stays the
// same in both; nothing waits on `requests` and `next`.
export function pinsTally(pins, now) {
  if (!pins) return null;
  const questions = pins.waiting.filter((it) => it.kind === 'question').length;
  const waiting = pins.waiting.length;
  const next = pins.upcoming[0];
  return {
    waiting: waiting ? {
      n: waiting,
      word: questions === waiting ? `question${waiting === 1 ? '' : 's'}` : 'waiting',
    } : null,
    late: pins.late.length ? { n: pins.late.length, word: `late run${pins.late.length === 1 ? '' : 's'}` } : null,
    held: pins.held ? { owner: pins.held.with_owner } : null,
    requests: pins.requests.length ? { n: pins.requests.length, word: pins.requests.length === 1 ? 'request' : 'requests' } : null,
    next: next ? { short: untilShort(next.next, now), long: inWords(next.next, now) } : null,
  };
}

// pinsSpoken — the same, as the tally's accessible name says it.
export function pinsSpoken(tally) {
  if (!tally) return [];
  const { waiting, late, held, requests, next } = tally;
  return [
    waiting && `${waiting.n} ${waiting.word} for you`,
    late && `${late.n} ${late.word} for you`,
    held && `a question with ${held.owner}`,
    requests && plural(requests.n, 'request'),
    next && `next scheduled run ${next.long}`,
  ].filter(Boolean);
}

// questionLine — a question for a place that will cut it: when the text is
// long, the sentence that asks, not the explanation before it.
export function questionLine(text, max = 80) {
  if (text.length <= max) return text;
  const asks = text.split(/(?<=[.!?…])\s+/).filter((s) => s.trim().endsWith('?'));
  return asks[asks.length - 1] || text;
}

// foldRows — a long list opens on its first two and says how many more: what
// is under it (the sessions) must stay in reach. One extra row is just shown.
export function foldRows(rows, all, limit = 2) {
  if (all || rows.length <= limit + 1) return { shown: rows, more: 0 };
  return { shown: rows.slice(0, limit), more: rows.length - limit };
}
