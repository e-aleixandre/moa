// owner-report.js — reads the text of a report batch (pkg/serve/reports.go,
// reportsMessage) back into one entry per session, for the owner's transcript.
//
// The text is written for the model and stays as it is; its shape is stable
// and every report ever delivered has it, so the entries are read from it
// instead of asking the server for a second copy. What is not recognised is
// kept in `raw`, never dropped.
import { stripDecoration } from './owner-message.js';

const ENTRY = /^- ([0-9a-f]{16,}) — ?(.*)$/;
const RESTART = /^- (moa (?:crashed|restarted)|After the restart)/;
const FOOTER = '\nUse the sessions tool to read or answer any of them';
// The lines of an entry, by what they start with. The ones without a field are
// the agent's business (where the work is, what to do next).
const FIELDS = [
  [/^status: (.*)$/, 'status'],
  [/^said: (.*)$/, 'said'],
  [/^asking \(ask_id [^)]*\): (.*)$/, 'asking'],
  [/^asking: (.*)$/, 'asking'],
  [/^waiting for the user to approve: (.*)$/, 'approval'],
  [/^the user wrote: (.*)$/, 'wrote'],
  [/^the user answered ask_id \S+(?: \((.*?)\))?: (.*)$/, 'answer'],
  [/^answered \(ask_id [^)]*\) by (.*)$/, 'answered'],
  [/^now: (.*)$/, 'now'],
  [/^(\d+ background jobs? still running.*)$/, 'background'],
  [/^(?:origin|directory|conversation|canonical|git|book delta): /, ''],
  [/^(?:follow-up of|yours to handle|it needs the user's own tap|linked task #|already delivered|queued for the session)/, ''],
];

const CUT = /\s*\[\.\.\. \d+ of \d+ characters truncated — [^\]]*\]\s*/;

function readEntry(lines) {
  const head = ENTRY.exec(lines[0]);
  const e = { id: head[1], title: head[2].trim(), status: '', answered: [], raw: lines.join('\n').trimEnd() };
  let field = '';
  for (const line of lines.slice(1)) {
    const known = /^ {2}\S/.test(line) && FIELDS.map(([re, name]) => [re.exec(line.slice(2)), name]).find(([m]) => m);
    if (known) {
      const [m, name] = known;
      field = name;
      if (name === 'answered') e.answered.push(m[1]);
      else if (name === 'answer') { e.answer = m[2]; e.question = m[1] || ''; }
      else if (name) e[name] = m[1];
      continue;
    }
    // Everything else continues the field above it: a message's own lines are
    // indented four, a question's are not indented at all.
    if (field && field !== 'answered') e[field] += `\n${line.replace(/^ {4}/, '')}`;
  }
  for (const k of ['said', 'asking', 'approval', 'wrote', 'answer']) if (e[k]) e[k] = e[k].trim();
  return e;
}

// How the session was when it reported, in the words the sidebar uses.
// `waits` marks what may still need somebody: only the live session knows
// whether it does.
function outcome(e) {
  if (e.wrote != null) return { word: 'You wrote' };
  if (e.answer != null) return { word: 'You answered' };
  if (e.status === 'failed') return { word: 'Stopped with an error', waits: 'error' };
  if (/^interrupted by a moa restart/.test(e.now || '')) return { word: 'Cut by a restart' };
  if (e.status === 'needs_input') {
    if (e.answered.length > 0 && e.asking == null && e.approval == null) return { word: 'Question answered' };
    return { word: e.approval != null ? 'Asked for approval' : 'Asked a question', waits: 'permission' };
  }
  if (/^\d+ background jobs? still running/.test(e.now || e.background || '')) return { word: 'Still working' };
  if (/next scheduled run /.test(e.now || '')) return { word: 'Continues later' };
  if (/^nothing — /.test(e.said || '')) return { word: 'Stopped without a message' };
  return { word: 'Finished' };
}

// The first thing a text says, on one line. These messages open with their
// result; a short heading above it ("Veredicto") is kept in front of it.
export function leadLine(text) {
  // The first reports kept only the end of a message, from mid-sentence.
  const whole = String(text || '').replace(/^…[^\n]*?(?:[.:!?]\s|\n)/, '');
  const lines = whole.split('\n').filter((l) => l.trim() && !/^\s*(?:```|---+\s*$|\|)/.test(l));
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
  const silent = /^nothing — /.test(e.said || '');
  const said = silent ? '' : (e.said || '');
  // A provider's error arrives wrapped in its own JSON; the sentence is inside.
  const failure = e.status === 'failed' ? /"message":\s*"((?:[^"\\]|\\.)+)"/.exec(said)?.[1] : '';
  const main = failure || (e.wrote ?? e.answer ?? e.asking ?? e.approval ?? '');
  return {
    id: e.id,
    title: e.title,
    ...state,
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
// does not recognise whole — an entry with no status, a session it could not
// find — so the caller shows the text as it came instead of half of it.
export function parseReports(text, sessions = []) {
  const all = String(text || '');
  const end = all.lastIndexOf(FOOTER);
  const lines = (end >= 0 ? all.slice(0, end) : all).split('\n');
  const known = new Set(sessions.map((s) => s.id));
  const starts = [];
  lines.forEach((line, i) => {
    const m = ENTRY.exec(line);
    if ((m && (!known.size || known.has(m[1]))) || RESTART.test(line)) starts.push(i);
  });
  const entries = starts.map((from, n) => {
    const own = lines.slice(from, starts[n + 1] ?? lines.length);
    return ENTRY.test(own[0]) ? readEntry(own) : restartEntry(own, sessions);
  });
  const found = new Set(entries.map((e) => e.id));
  const missing = sessions.some((s) => s.status !== 'restart' && !found.has(s.id));
  if (missing || entries.some((e) => !e.restart && !e.status)) return [];
  return entries.map((e) => (e.restart ? e : finish(e)));
}
