// owner-report.js — reads the text of a report batch (pkg/serve/reports.go,
// reportsMessage) back into one entry per session, for the owner's transcript.
//
// A row only states what the text says for certain. The batch is read by the
// order the server writes its lines in, and checked against what travels beside
// it (how many reports, of which sessions, in which status). Anything out of
// place — a report cut short, a state this client does not know, a question
// that looks like another report — makes the whole batch unknown, and the
// caller shows the text as it came.
import { stripDecoration } from './owner-message.js';

const HEADER = /^Report(?:s from (\d+) sessions| from a session) of your project:\n\n/;
const FOOTER = '\nUse the sessions tool to read or answer any of them, and update the book';
const ENTRY = /^- ([0-9a-f]{16,}) — ?(.*)$/;
const RESTART = /^- (moa (?:crashed|restarted)|After the restart)/;

// The lines of an entry in the order they are written: [place, name, pattern,
// how its text goes on]. A child's message and the user's words are indented
// four spaces ('indented'), so nothing in them can pass for a line of the
// entry. A question and a command are written raw ('raw'): what they contain
// can, and then a line repeats or comes before its place.
const LINES = [
  [1, 'origin', /^origin: (.*)$/],
  [2, 'status', /^status: (.*)$/],
  [3, 'followUp', /^follow-up of (.*)$/],
  [4, 'now', /^now: (.*)$/],
  [4, 'now', /^(\d+ background jobs? still running.*)$/],
  [5, 'directory', /^directory: (.*)$/],
  [6, 'conversation', /^conversation: (.*)$/],
  [7, 'asking', /^asking \(ask_id [^)]*\): (.*)$/, 'raw'],
  [7, 'approval', /^waiting for the user to approve: (.*)$/, 'raw'],
  [7, 'wrote', /^the user wrote: (.*)$/, 'indented'],
  [7, 'answer', /^the user answered ask_id (.*)$/, 'indented'],
  [8, 'handling', /^(?:yours to handle|it needs the user's own tap)(.*)$/],
  [8, 'delivery', /^(?:already delivered|queued for the session)(.*)$/],
  [9, 'said', /^said: (.*)$/, 'indented'],
  [10, 'answered', /^answered \(ask_id [^)]*\) by (.*)$/, 'repeats'],
  [11, 'position', /^(?:git|canonical): (.*)$/],
  [12, 'delta', /^book delta: (.*)$/, 'indented'],
  [13, 'task', /^linked task #(.*)$/, 'repeats'],
];

const CUT = /\s*\[\.\.\. \d+ of \d+ characters truncated — [^\]]*\]\s*/;

// readEntry returns the fields of one session's report, or null when they are
// not the ones, in the order, the server writes.
function readEntry(lines) {
  const head = ENTRY.exec(lines[0]);
  const e = { id: head[1], title: head[2].trim(), raw: lines.join('\n').trimEnd() };
  let place = 0;
  let field = '';
  let goesOn = '';
  for (const line of lines.slice(1)) {
    const text = /^ {2}\S/.test(line) ? line.slice(2) : '';
    let m = null;
    const known = text && LINES.find(([, , re]) => (m = re.exec(text)));
    if (known) {
      const [at, name, , how] = known;
      if (at < place || (at === place && !(how === 'repeats' && name === field))) return null;
      if (name === 'asking') e.askId = /^asking \(ask_id ([^)]*)\)/.exec(text)[1];
      place = at;
      field = name;
      goesOn = how || '';
      e[name] = m[1];
      continue;
    }
    if (goesOn === 'raw') e[field] += `\n${line}`;
    else if (goesOn === 'indented' && (/^ {4}/.test(line) || !line.trim())) e[field] += `\n${line.slice(4)}`;
    else if (line.trim()) return null;
  }
  for (const k of ['said', 'asking', 'approval', 'wrote', 'answer']) if (e[k] != null) e[k] = e[k].trim();
  if (e.answer != null) {
    const m = /^(\S+)(?: \((.*?)\))?: ([\s\S]*)$/.exec(e.answer);
    if (!m) return null;
    e.question = m[2] || '';
    e.answer = m[3];
  }
  return e;
}

// How the session was when it reported, in the words the sidebar uses, or null
// when the entry is not whole. `waits` marks what may still need somebody: only
// the live session knows whether it does.
function outcome(e) {
  if (e.status === 'user_said') {
    if (e.wrote != null) return { word: 'You wrote' };
    return e.answer != null ? { word: 'You answered' } : null;
  }
  // Every report of a turn ends by saying where the work is and what it changes.
  if (e.position == null || e.delta == null || e.wrote != null || e.answer != null) return null;
  const now = nowOf(e.now);
  if (now == null) return null;
  if (e.status === 'failed') return { word: 'Stopped with an error', waits: 'error' };
  if (e.status === 'needs_input') {
    // A turn that waits has not said its last word: `said` under a question is
    // the question's own text.
    if ((e.asking != null || e.approval != null) && e.said != null) return null;
    if (e.asking != null) return { word: 'Asked a question', waits: 'question' };
    if (e.approval != null) return { word: 'Asked for approval' };
    return e.answered != null ? { word: 'Question answered' } : null;
  }
  if (e.status !== 'done' || e.asking != null || e.approval != null) return null;
  if ((now === 'Finished' || now === 'Reported') && /^nothing — /.test(e.said || '')) return { word: 'Stopped without a message' };
  return now === 'Waiting' ? null : { word: now };
}

// nowOf reads the line that says what the session was doing. The first reports
// had none, and then it is not known; null is a line this client cannot read.
const NOW = [
  [/^idle — nothing is running; it will not continue unless someone sends it a message$/, 'Finished'],
  [/^idle — nothing is running; it will not continue unless someone sends it a message; next scheduled run /, 'Continues later'],
  [/^\d+ background jobs? still running/, 'Still working'],
  [/^working on (?:that answer|those answers)/, 'Still working'],
  [/^(?:that answer is|those answers are) on (?:its|their) way/, 'Still working'],
  [/^interrupted by a moa restart/, 'Cut by a restart'],
  [/^stopped by the error above/, 'Stopped with an error'],
  [/^waiting for the answer above/, 'Waiting'],
];
function nowOf(now) {
  if (now == null) return 'Reported';
  return NOW.find(([re]) => re.test(now))?.[1] ?? null;
}

// The first thing a text says, on one line. These messages open with their
// result; a short heading above it ("Veredicto") is kept in front of it.
export function leadLine(text) {
  // The first reports kept only the end of a message, from mid-sentence.
  const whole = String(text || '').replace(/^…[^\n]*?(?:[.:!?]\s|\n)/, '');
  // Only the first two lines are looked at, and there are hundreds of reports.
  const lines = [];
  for (const l of whole.slice(0, 2000).split('\n', 60)) {
    if (l.trim() && !/^\s*(?:```|---+\s*$|\|)/.test(l) && lines.push(l) === 2) break;
  }
  if (!lines.length || /^#{1,4}\s*book delta\s*$/i.test(lines[0])) return '';
  const first = stripDecoration(lines[0]);
  const heading = /^#{1,6}\s/.test(lines[0]) || /^\*\*[^*]+\*\*:?$/.test(lines[0].trim());
  if (first.length <= 40 && lines[1] && (heading || /:$/.test(first)) && !/^#{1,4}\s*book delta/i.test(lines[1])) {
    return `${first.replace(/[:.]$/, '')}: ${stripDecoration(lines[1])}`;
  }
  return first;
}

// The message as the pieces the server kept of it: whole, or its beginning and
// its end. Each piece renders on its own, so a cut inside a list or a fence
// does not spoil what follows, and the words sliced by the cut are left out.
function pieces(text) {
  const m = CUT.exec(text);
  if (!m) return [text];
  const head = text.slice(0, m.index);
  const tail = text.slice(m.index + m[0].length);
  const lastBreak = head.lastIndexOf('\n');
  const nextBreak = tail.indexOf('\n');
  const cleanHead = lastBreak > head.length / 2 ? head.slice(0, lastBreak) : head;
  let cleanTail = nextBreak >= 0 && nextBreak < tail.length / 2 ? tail.slice(nextBreak + 1) : tail;
  if ((head.match(/^\s*```/gm) || []).length % 2) cleanTail = `\`\`\`\n${cleanTail}`;
  return [cleanHead, cleanTail];
}

function finish(e) {
  const state = outcome(e);
  if (!state) return null;
  const silent = /^nothing — /.test(e.said || '');
  const said = silent ? '' : (e.said || '');
  // A provider's error arrives wrapped in its own JSON; the sentence is inside.
  const failure = e.status === 'failed' ? /"message":\s*"((?:[^"\\]|\\.)+)"/.exec(said)?.[1] : '';
  const main = failure || (e.wrote ?? e.answer ?? e.asking ?? e.approval ?? '');
  return {
    id: e.id,
    title: e.title,
    status: e.status,
    ...state,
    askId: e.askId || '',
    lead: leadLine(main || said),
    asking: e.asking || '',
    approval: e.approval || '',
    question: e.question || '',
    user: e.wrote ?? e.answer ?? '',
    said: said ? pieces(said) : [],
    raw: e.raw,
  };
}

// The notice after moa restarts: one entry about several sessions.
function restartEntry(lines, sessions) {
  const tasks = lines.map((l) => /^ {2}- (#\d+ «.*») — session /.exec(l)?.[1]).filter(Boolean);
  if (/^- After/.test(lines[0])) {
    return {
      restart: true,
      title: 'moa restarted',
      word: `Stopped ${tasks.length} ${tasks.length === 1 ? 'task' : 'tasks'}`,
      lead: tasks.join(', '),
      sessions: [],
      said: [],
      raw: lines.join('\n').trimEnd(),
    };
  }
  const crashed = /^- moa crashed/.test(lines[0]);
  const cut = sessions.filter((s) => lines.some((l) => l.includes(s.id)));
  return {
    restart: true,
    title: crashed ? 'moa crashed and started again' : 'moa restarted',
    word: cut.length ? `Cut ${cut.length} ${cut.length === 1 ? 'session' : 'sessions'}` : 'Cut this conversation',
    lead: cut.map((s) => s.title).filter(Boolean).join(', '),
    sessions: cut,
    said: [],
    raw: lines.join('\n').trimEnd(),
  };
}

// parseReports returns the entries of a batch in order, or [] for a text it
// does not recognise whole.
export function parseReports(text, sessions = []) {
  const all = String(text || '');
  const head = HEADER.exec(all);
  const foot = all.lastIndexOf(FOOTER);
  // Its last line, whole or not at all: a text cut short has lost it.
  if (!head || foot < 0 || all.slice(foot + 1).trim().includes('\n')) return [];
  const lines = all.slice(head[0].length, foot).split('\n');
  const starts = [];
  lines.forEach((line, i) => { if (line.startsWith('- ') && (ENTRY.test(line) || RESTART.test(line))) starts.push(i); });
  // One more start than reports is a quoted text that looks like one.
  if (starts[0] !== 0 || starts.length !== Number(head[1] || 1)) return [];
  const entries = [];
  for (let n = 0; n < starts.length; n++) {
    const own = lines.slice(starts[n], starts[n + 1] ?? lines.length);
    const read = ENTRY.test(own[0]) ? readEntry(own) : restartEntry(own, sessions);
    const entry = read && (read.restart ? read : finish(read));
    if (!entry) return [];
    entries.push(entry);
  }
  const told = sessions.filter((s) => s.status !== 'restart');
  const found = entries.filter((e) => !e.restart);
  if (sessions.length && (told.length !== found.length || told.some((s, n) => s.id !== found[n].id || s.status !== found[n].status))) return [];
  return entries;
}
