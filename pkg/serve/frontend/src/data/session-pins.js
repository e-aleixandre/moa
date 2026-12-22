// session-pins.js — what a conversation holds for the user besides its live
// work: the open asynchronous question, the requests it made, and what is
// scheduled into it. The live bar's tally counts it and its panel lists it
// (layout/LiveBar); nothing else is pinned over the composer. A blocking
// question, a permission or a password is not here: those keep their card.
import { openSessionRequests, sessionRecords } from './tasks-model.js';
import { inWords, scheduledRows, stateOf } from './schedule-model.js';

const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

// sessionPins gathers it, or null when there is nothing. `late` are the runs
// that wait for the user's OK; a paused template is in Tasks, not here.
export function sessionPins({ ask, tasks, sessionId = '' }) {
  const question = ask?.async && ask.questions?.length > 0 ? ask : null;
  const requests = openSessionRequests(sessionRecords(tasks, sessionId));
  const rows = scheduledRows(tasks?.scheduled);
  const late = rows.filter((t) => stateOf(t) === 'late');
  const upcoming = rows.filter((t) => stateOf(t) !== 'late' && stateOf(t) !== 'paused' && t.next);
  if (!question && !requests.length && !late.length && !upcoming.length) return null;
  return { ask: question, requests, late, upcoming };
}

// untilShort — the time to a run where there is no room for "in 49 min".
export function untilShort(ms, now) {
  const m = Math.max(0, Math.round((ms - now) / 60000));
  if (m < 1) return 'now';
  if (m < 60) return `${m}m`;
  if (m < 60 * 36) return `${Math.round(m / 60)}h`;
  return `${Math.round(m / 1440)}d`;
}

// pinsTally — the tally's own words. `waiting` is amber (a question or a run
// that needs an OK); `requests` and `next` are not: nothing waits on them.
export function pinsTally(pins, now) {
  if (!pins) return null;
  const questions = pins.ask?.questions.length || 0;
  const waiting = questions + pins.late.length;
  const next = pins.upcoming[0];
  return {
    waiting: waiting ? {
      n: waiting,
      word: questions && pins.late.length ? 'waiting' : `${questions ? 'question' : 'late run'}${waiting === 1 ? '' : 's'}`,
      question: questions > 0,
    } : null,
    requests: pins.requests.length ? { n: pins.requests.length, word: pins.requests.length === 1 ? 'request' : 'requests' } : null,
    next: next ? { short: untilShort(next.next, now), long: inWords(next.next, now) } : null,
  };
}

// pinsSpoken — the same, as the tally's accessible name says it.
export function pinsSpoken(tally) {
  if (!tally) return [];
  const { waiting, requests, next } = tally;
  return [
    waiting && `${waiting.n} ${waiting.word} for you`,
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
