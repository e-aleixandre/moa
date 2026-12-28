// tool-phrase.js — what a call to one of moa's own tools did, as a ledger row
// says it: a verb and the thing it touched ("Created task · Waiting list")
// instead of the tool's name and action.
//
// A phrase is { label, text, ref?, detail?, code? }. `ref` names a session or a task by
// id, so the row can show its current title; `text` is what to show until (or
// unless) it is known. `detail` is
// what was said to it, on one line. `code` marks a path or an identifier.
import { messageLines } from './message-tools.js';

// Each verb as it reads done, under way, and not done (failed or unknown).
const V = {
  create: ['Created task', 'Creating task', 'Create task'],
  schedule: ['Scheduled task', 'Scheduling task', 'Schedule task'],
  idea: ['Noted idea', 'Noting idea', 'Note idea'],
  done: ['Closed task', 'Closing task', 'Close task'],
  cantDo: ['Turned down task', 'Turning down task', 'Turn down task'],
  comment: ['Commented on', 'Commenting on', 'Comment on'],
  update: ['Updated task', 'Updating task', 'Update task'],
  start: ['Started task', 'Starting task', 'Start task'],
  get: ['Checked task', 'Checking task', 'Check task'],
  listTasks: ['Checked tasks', 'Checking tasks', 'Check tasks'],
  ask: ['Filed request', 'Filing request', 'File request'],
  withdrawTask: ['Withdrew request', 'Withdrawing request', 'Withdraw request'],
  claim: ['Took on idea', 'Taking on idea', 'Take on idea'],
  deleteTask: ['Deleted task', 'Deleting task', 'Delete task'],
  pause: ['Paused task', 'Pausing task', 'Pause task'],
  resume: ['Resumed task', 'Resuming task', 'Resume task'],
  newSession: ['Started session', 'Starting session', 'Start session'],
  send: ['Wrote to', 'Writing to', 'Write to'],
  answer: ['Answered', 'Answering', 'Answer'],
  readSession: ['Read session', 'Reading session', 'Read session'],
  listSessions: ['Checked sessions', 'Checking sessions', 'Check sessions'],
  closeSession: ['Closed session', 'Closing session', 'Close session'],
  bookAppend: ['Added to book', 'Adding to book', 'Add to book'],
  bookWrite: ['Updated book', 'Updating book', 'Update book'],
  bookRead: ['Read book', 'Reading book', 'Read book'],
  bookSearch: ['Searched book', 'Searching book', 'Search book'],
  bookList: ['Listed book', 'Listing book', 'List book'],
  notify: ['Posted to For you', 'Posting to For you', 'Post to For you'],
  notifyUpdate: ['Updated in For you', 'Updating in For you', 'Update in For you'],
  question: ['Asked', 'Asking', 'Ask'],
  reply: ['Replied', 'Replying', 'Reply'],
  withdrawQuestion: ['Withdrew question', 'Withdrawing question', 'Withdraw question'],
  listQuestions: ['Checked open questions', 'Checking open questions', 'Check open questions'],
  react: ['Reacted', 'Reacting', 'React'],
  memoryWrite: ['Saved to memory', 'Saving to memory', 'Save to memory'],
  memoryRead: ['Read memory', 'Reading memory', 'Read memory'],
  memorySearch: ['Searched memory', 'Searching memory', 'Search memory'],
  memoryList: ['Listed memory', 'Listing memory', 'List memory'],
  memoryDelete: ['Deleted from memory', 'Deleting from memory', 'Delete from memory'],
};

const str = (v) => (typeof v === 'string' ? v.trim() : '');

// What each act answers when it did just that, by tool and action: the whole
// sentence, never "and whatever follows". A sentence that repeats something of
// the call (a title, a folder) is written as its head, that value and its tail,
// and the value is compared with the one the call carried. A result that starts
// otherwise is not a success (the question had been answered already); what is
// left after the sentence is news the row has to give (the task a closed
// session leaves with nobody).
const LINKED = '(?: It works on task #\\d+\\.)?';
const QUOTA = '[^|%\\n]+%(?: \\(resets [^)\\n]*\\))?';
const QUOTA_ITEM = `${QUOTA}(?: · ${QUOTA})*`;
const QUOTAS = `(?:\\nQuotas: ${QUOTA_ITEM}(?: \\| ${QUOTA_ITEM})*)?`;
const PLAIN = /^\.?/;
const own = (args, field) => [str(args?.[field])];
const ACKS = {
  'tasks.create': [
    { head: /^Created task #\d+: /, value: (a) => own(a, 'title'), tail: PLAIN },
    { head: /^Scheduled task #\d+: /, value: (a) => own(a, 'title'), tail: PLAIN },
    { head: /^Wrote idea #\d+ to the backlog: /, value: (a) => own(a, 'title'), tail: /^\. It is not work: claim it once the user decides it\./ },
  ],
  'tasks.done': /^Marked task #\d+ as done \(\d+\/\d+ complete\)(?:\n\nAll tasks complete!)?/,
  'tasks.comment': /^Commented on task #\d+\. The other side hears it; you will hear their answer\./,
  'tasks.update': [{ head: /^Updated task #(\d+): /, value: (a) => own(a, 'title'), tail: PLAIN }],
  'tasks.ask': [{ head: /^Asked the owner, request #\d+: /, value: (a) => own(a, 'title'), tail: /^\. Keep working; the answer arrives later\./ }],
  'tasks.withdraw': [{ head: /^Withdrew request #(\d+): /, tail: /^\. It is in the user's Done with your note\./ }],
  'tasks.send': [{
    head: /^Sent task #\d+ to /,
    value: (a, text) => {
      const to = str(a?.to);
      const named = text.slice(0, to.length);
      return to && named.toLowerCase() === to.toLowerCase() ? [`${named}: ${str(a.title)}`] : [];
    },
    tail: /^\. Its answer and its closing note arrive as notices; it is under Sent in list\./,
  }],
  'tasks.claim': [{ head: /^Promoted idea #(\d+) to your checklist: /, tail: /^\./ }],
  'tasks.delete': /^Deleted scheduled task #\d+: it will not run again\. Runs already on your checklist stay there\./,
  'tasks.pause': [{ head: /^Paused scheduled task #(\d+): /, tail: /^\. It does not run until resumed\./ }],
  'tasks.resume': [{ head: /^Resumed scheduled task #(\d+): /, tail: /^\./ }],
  'sessions.new': [{ head: /^Started session \S+ in /, value: (a) => own(a, 'cwd'), tail: new RegExp(`^\\.${LINKED}${QUOTAS}`) }],
  'sessions.send': new RegExp(`^(?:Sent to \\S+ \\(\\S*\\)\\.|Queued for \\S+ \\(it is working; (?:it will read this (?:after its current|at its next) step|its pending steps are withdrawn and it reads this first)\\)\\.|Skipped the pending question \\(ask_id \\S+\\) and queued your message for \\S+\\.)${LINKED}${QUOTAS}`),
  'sessions.answer': /^Answered \S+ in session \S+\.(?: It has the answer now and continues on its own\. A report it wrote before this answer may still arrive: do not resend the answer\.)?/,
  'sessions.close': /^Closed session \S+\. It stays saved; the user can reopen it\./,
  'book.append': [{ head: /^Appended to /, value: (a) => own(a, 'path'), tail: /^ in the book\./ }],
  'book.write': [{ head: /^Wrote /, value: (a) => own(a, 'path'), tail: /^ in the book\./ }],
  'notify.post': /^(?:Published|Updated) in the user's For you as \S+\. If they ask about it later, point to it instead of repeating it as new\./,
  'ask_user.post': /^Question \S+ is open\.(?: Your answer will arrive later as a question_answer event\.)?(?:\nContinue only with work the pending-answer policy allows, or end the turn\.)?(?:\nDo not treat this acknowledgement as an answer; do not ask the same question again\.)?/,
  'ask_user.reply': /^Replied on question \S+\. It is still open: your reply answers nothing and authorizes nothing\./,
  'ask_user.withdraw': /^Question \S+ withdrawn\. It is not an answer and authorizes nothing\./,
  'memory.write': [{ head: /^Saved memory "/, value: (a) => own(a, 'name'), tail: /^"\. Read it later with: read \S+/ }],
  'memory.delete': /^Deleted memory "[^"\n]*"\./,
  'react.': /^Reacted\./,
};
// What a result adds that is worth having when the row opens, not on the row.
const QUIET = [
  /^Schedule: (?:[^.\n]|\.(?=\S))*\.\nNext run: (?:[^.\n]|\.(?=\S))*\./m,
  /^Each run arrives in this session as a new task on your checklist\. The owner can see, pause and edit the schedule\./m,
  /^Note: the description is \d+ bytes \(limit \d+\) and is paid for on every turn — shorter hooks read better in the index\./m,
  /^Index: \d+\/\d+ bytes used by \d+ facts(?: — \d+ do not fit and never reach the prompt\. Consolidate or delete facts)?\./m,
  // The row's own label says it waits for the user.
  /^You have no permission to send tasks to [^,\n]+, so task #\d+ waits for the user: they send it, always allow it, or decline it\. Keep working; you will hear the answer\./m,
];
// Acts whose result is what they were called for, shown when the row opens.
const READS = new Set(['tasks.get', 'tasks.list', 'sessions.read', 'sessions.list', 'book.read', 'book.outline',
  'book.search', 'book.list', 'ask_user.list', 'memory.read', 'memory.search', 'memory.list']);

// ackOf reads a finished call's result: { known, rest, line, titleOf }. `rest`
// is what it says beyond the sentence its row stands for, and `line` the part of
// it that goes on the row. `titles` are the ones known for the task a call names
// by number; without a match nothing is left out, and `titleOf` is that task, so
// that who knows its title can ask again.
export function ackOf(name, args, result, titles = []) {
  const tool = String(name || '').toLowerCase();
  const posts = (tool === 'ask_user' && args?.questions?.length) || tool === 'notify';
  const key = `${tool}.${posts ? 'post' : (tool !== 'react' && args?.action) || ''}`;
  const text = String(result || '').trim();
  if (READS.has(key)) return { known: true, read: true, rest: '', line: '' };
  const forms = ACKS[key] instanceof RegExp ? [{ head: ACKS[key] }] : ACKS[key] || [];
  for (const { head, value, tail } of forms) {
    const m = head.exec(text);
    if (!m) continue;
    const after = text.slice(m[0].length);
    if (!tail) return said(true, ends(after) ? after : text);
    const given = (value?.(args, after) || []).filter(Boolean);
    const byNumber = !given.length && m[1];
    // The longest first: a title can begin with another.
    const values = byNumber ? [...titles].filter(Boolean).sort((a, b) => b.length - a.length) : given;
    for (const v of values) {
      const t = after.startsWith(v) && tail.exec(after.slice(v.length));
      if (!t) continue;
      const rest = after.slice(v.length + t[0].length);
      if (ends(rest)) return said(true, rest);
    }
    return { ...said(true, text), ...(byNumber ? { titleOf: Number(m[1]) } : {}) };
  }
  return said(false, text);
}

const ends = (rest) => !rest || /^\s/.test(rest);

function said(known, text) {
  const rest = text.trim();
  const line = QUIET.reduce((left, re) => left.replace(re, ''), rest).trim();
  return { known, rest, line };
}

const task = (id) => (id ? { ref: { kind: 'task', id: Number(id) }, text: `#${id}` } : { text: '' });
const session = (id) => (str(id) ? { ref: { kind: 'session', id: str(id) }, text: str(id).slice(0, 8) } : { text: '' });
// The body of a text sent to somebody follows whoever it went to. The row shows
// two lines of it at most, and it is made again on every streamed frame.
const saying = (target, text) => ({ ...target, detail: messageLines(str(text).slice(0, 400)) });

function tasksPhrase(a, result) {
  switch (a.action) {
    case 'create':
      return [a.when ? V.schedule : a.place === 'backlog' ? V.idea : V.create, { text: str(a.title) }];
    case 'done': return [a.outcome === 'cant_do' ? V.cantDo : V.done, saying(task(a.id), a.note)];
    case 'comment': return [V.comment, saying(task(a.id), a.body)];
    case 'update':
      return [a.status === 'in_progress' && !a.title && !a.subtasks?.length && !a.description ? V.start : V.update, task(a.id)];
    case 'get': return [V.get, task(a.id)];
    case 'list': return [V.listTasks, { text: str(a.search) }];
    case 'ask': return [V.ask, saying({ text: str(a.title) }, a.description)];
    case 'send': {
      const to = str(a.to) || 'owner';
      const verbs = /^You have no permission/.test(result)
        ? [`Task for ${to} waits for you`]
        : [`Sent task to ${to}`, `Sending task to ${to}`, `Send task to ${to}`];
      return [verbs, saying({ text: str(a.title) }, a.description)];
    }
    case 'withdraw': return [V.withdrawTask, task(a.id)];
    case 'claim': return [V.claim, task(a.id)];
    case 'delete': return [V.deleteTask, task(a.id)];
    case 'pause': return [V.pause, task(a.id)];
    case 'resume': return [V.resume, task(a.id)];
    default: return null;
  }
}

function sessionsPhrase(a) {
  switch (a.action) {
    case 'new': return [V.newSession, saying({ text: str(a.title) }, a.text)];
    case 'send': return [V.send, saying(session(a.session_id), a.text)];
    case 'answer': return [V.answer, saying(session(a.session_id), (Array.isArray(a.answers) ? a.answers : []).join(' · '))];
    case 'read': return [V.readSession, session(a.session_id)];
    case 'list': return [V.listSessions, { text: '' }];
    case 'close': return [V.closeSession, session(a.session_id)];
    default: return null;
  }
}

function bookPhrase(a) {
  const page = { text: str(a.path), code: true };
  switch (a.action) {
    case 'append': return [V.bookAppend, page];
    case 'write': return [V.bookWrite, page];
    case 'read': case 'outline': return [V.bookRead, page];
    case 'search': return [V.bookSearch, { text: str(a.query) }];
    case 'list': return [V.bookList, page];
    default: return null;
  }
}

function askPhrase(a) {
  if (Array.isArray(a.questions) && a.questions.length) {
    const more = a.questions.length > 1 ? ` · and ${a.questions.length - 1} more` : '';
    return [V.question, { text: `${str(a.questions[0]?.question)}${more}` }];
  }
  if (a.action === 'reply') return [V.reply, { text: messageLines(str(a.text)) }];
  if (a.action === 'withdraw') return [V.withdrawQuestion, { text: messageLines(str(a.reason)) }];
  return a.action === 'list' ? [V.listQuestions, { text: '' }] : null;
}

function memoryPhrase(a) {
  switch (a.action) {
    case 'write': return [V.memoryWrite, { text: str(a.name), code: true }];
    case 'read': return [V.memoryRead, { text: str(a.id), code: true }];
    case 'search': return [V.memorySearch, { text: str(a.query) }];
    case 'list': return [V.memoryList, { text: '' }];
    case 'delete': return [V.memoryDelete, { text: str(a.id), code: true }];
    default: return null;
  }
}

// toolPhrase returns the phrase of a call, or null for a tool that keeps the
// generic row. `status` is the message's own (done, running, error…).
export function toolPhrase(name, args, status, result = '') {
  const a = args && typeof args === 'object' ? args : null;
  if (!a) return null;
  let found = null;
  switch (String(name || '').toLowerCase()) {
    case 'tasks': found = tasksPhrase(a, String(result || '')); break;
    case 'sessions': found = sessionsPhrase(a); break;
    case 'book': found = bookPhrase(a); break;
    case 'notify':
      if (a.action === 'list') return null;
      found = [/^Updated in/.test(result) ? V.notifyUpdate : V.notify, { text: str(a.title) }]; break;
    case 'ask_user': found = askPhrase(a); break;
    case 'converse':
      found = [/^Not delivered/.test(result) ? [`Not delivered to ${str(a.to)}`] : ['', `Writing to ${str(a.to)}`, `Write to ${str(a.to)}`],
        { text: messageLines(str(a.text)) }];
      break;
    case 'react': found = [V.react, { text: str(a.emoji) }]; break;
    case 'memory': found = memoryPhrase(a); break;
    default: return null;
  }
  if (!found) return null;
  const [verbs, subject] = found;
  const form = status === 'done' ? 0 : status === 'running' || status === 'generating' ? 1 : 2;
  return { label: verbs[form] || verbs[0], ...subject };
}

// taskTitleIn reads the task a tool's answer names with its title ("Updated
// task #12: Waiting list"), as [id, title], or null. It is a name to show, not
// one to check an acknowledgement against.
export function taskTitleIn(result) {
  const m = /^(?!Deleted )[^#\n]{0,40}#(\d+)[^:\n]{0,60}: ([^\n]+)/.exec(String(result || ''));
  if (!m) return null;
  const title = m[2].replace(/\. (?:It is not work|Keep working|It is in the user's|Its answer and|It does not run until|Next run: ).*$/, '').replace(/\.$/, '').trim();
  return [Number(m[1]), title];
}

// taskTitleGiven is the title a call gave its task, as [id, title], or null.
export function taskTitleGiven(args, result) {
  const title = str(args?.title);
  const id = title && /^[^#\n]{0,40}#(\d+)/.exec(String(result || ''))?.[1];
  return id && ackOf('tasks', args, result).known ? [Number(id), title] : null;
}
