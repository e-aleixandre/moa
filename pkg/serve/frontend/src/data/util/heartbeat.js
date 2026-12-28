// heartbeat.js — reads the text that woke an owner on its own (pkg/serve/
// heartbeat.go, heartbeatMessage) back into the things it found, so the row can
// say them in plain words.
//
// Only what the text says for certain: when the number of things does not match
// what travels beside it, or one is in a shape this client does not know, there
// is nothing to state and the caller shows the text as it came.
import { stripDecoration } from './owner-message.js';

const HEADER = /^Heartbeat\. Nobody is talking to you; these are new since the last beat:\n\n/;
const FOOTER = '\n\nCheck the state of the project';
const WAITING = /^- ([0-9a-f]{16,}) — ([\s\S]*?) has been waiting (\d+(?:m|h| days)): ([\s\S]*)$/;
const WAITED = / has been waiting \d+(?:m|h| days): /g;
const STALE = /^- work\/(.+)\.md has not moved in (\d+(?:m|h| days))$/;
const ASKING = /^(?:asking|open question.*?) \(ask_id [^)]*\): ([\s\S]*)$/;
const APPROVAL = /^waiting for the user to approve (\S+)$/;
const CHOICES = / \[choose one or more of: [^\]]*\]/g;

export function parseHeartbeat(text, count) {
  const body = String(text || '');
  const end = body.lastIndexOf(FOOTER);
  if (!HEADER.test(body) || end < 0) return [];
  // A question may have several lines: a new thing starts where one of the two
  // shapes does.
  const facts = [];
  for (const line of body.slice(0, end).replace(HEADER, '').split('\n')) {
    if (/^- (?:[0-9a-f]{16,} — |work\/)/.test(line)) facts.push(line);
    else if (facts.length) facts[facts.length - 1] += `\n${line}`;
    else return [];
  }
  const out = facts.map(readFact);
  return out.length === count && out.every(Boolean) ? out : [];
}

function readFact(fact) {
  const stale = STALE.exec(fact.trim());
  if (stale) return { kind: 'stale', title: sheetName(stale[1]), age: stale[2], lead: '' };
  const m = WAITING.exec(fact.trim());
  // A title or a question may carry the very words that separate one from the
  // other: with two of them, which is moa's cannot be told.
  if (!m || fact.match(WAITED).length > 1) return null;
  const why = ASKING.exec(m[4]);
  const approval = APPROVAL.exec(m[4]);
  if (!why && !approval) return null;
  return {
    kind: approval ? 'approval' : 'question',
    id: m[1],
    title: m[2] === 'untitled session' ? 'Untitled' : m[2],
    age: m[3],
    lead: why ? stripDecoration(why[1].replace(CHOICES, '').replace(/\s+/g, ' ')).trim() : approval[1],
  };
}

// "waiting-list" is a file name; the row names the work.
function sheetName(path) {
  const name = path.split('/').pop().replace(/[-_]+/g, ' ').trim();
  return name.charAt(0).toUpperCase() + name.slice(1);
}

const AGE = { m: 'min', h: 'h' };
export function ageWords(age) {
  return age.replace(/^(\d+)([mh])$/, (_, n, u) => `${n} ${AGE[u]}`);
}

// What the row says about one thing. The time is how long it had been when the
// owner was woken, so it is told in the past.
export function factState(fact) {
  const age = ageWords(fact.age);
  if (fact.kind === 'stale') return `No progress in ${age}`;
  if (fact.kind === 'approval') return `Had waited ${age} for your OK`;
  return `Had waited ${age} for an answer`;
}
