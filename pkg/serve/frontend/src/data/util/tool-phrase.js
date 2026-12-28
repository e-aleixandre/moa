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

// What each act answers when it did just that, by tool and action. A result
// that starts otherwise is not a success (the question had been answered
// already); what follows the known sentence is news the row has to give (the
// task a closed session leaves with nobody).
const ACKS = {
  'tasks.create': /^(?:Created task #\d+: [^\n]*|Wrote idea #\d+ to the backlog: [^\n]*|Scheduled task #\d+: [^\n]*(?=\nSchedule: ))/,
  'tasks.done': /^Marked task #\d+ as done \(\d+\/\d+ complete\)(?:\n\nAll tasks complete!)?/,
  'tasks.comment': /^Commented on task #\d+\. The other side hears it; you will hear their answer\./,
  'tasks.update': /^Updated task #\d+: [^\n]*/,
  'tasks.ask': /^Asked the owner, request #\d+: [^\n]*/,
  'tasks.withdraw': /^Withdrew request #\d+: [^\n]*/,
  'tasks.send': /^Sent task #\d+ to [^\n]*/,
  'tasks.claim': /^Promoted idea #\d+ to your checklist: [^\n]*/,
  'tasks.delete': /^Deleted scheduled task #\d+: [^\n]*/,
  'tasks.pause': /^Paused scheduled task #\d+: [^\n]*/,
  'tasks.resume': /^Resumed scheduled task #\d+: [^\n]*/,
  'sessions.new': /^Started session \S+ in [^\n]*(?:\nQuotas: [^\n]*)?/,
  'sessions.send': /^(?:Sent to \S+ \([^)\n]*\)\.|Queued for \S+ \(it is working; [^)\n]*\)\.|Skipped the pending question \(ask_id \S+\) and queued your message for \S+\.)(?: It works on task #\d+\.)?(?:\nQuotas: [^\n]*)?/,
  'sessions.answer': /^Answered \S+ in session \S+\.(?: It has the answer now and continues on its own\. A report it wrote before this answer may still arrive: do not resend the answer\.)?/,
  'sessions.close': /^Closed session \S+\. It stays saved; the user can reopen it\./,
  'book.append': /^Appended to .+ in the book\./,
  'book.write': /^Wrote .+ in the book\./,
  'notify.post': /^(?:Published|Updated) in the user's For you as [^\n]*/,
  'ask_user.post': /^Question \S+ is open\.[^\n]*(?:\nContinue only with [^\n]*)?(?:\nDo not treat [^\n]*)?/,
  'ask_user.reply': /^Replied on question \S+\. It is still open: your reply answers nothing and authorizes nothing\./,
  'ask_user.withdraw': /^Question \S+ withdrawn\. It is not an answer and authorizes nothing\./,
  'memory.write': /^Saved memory "[^"\n]*"\. Read it later with: [^\n]*/,
  'memory.delete': /^Deleted memory "[^"\n]*"\./,
  'react.': /^Reacted\./,
};
// Acts whose result is what they were called for, shown when the row opens.
const READS = new Set(['tasks.get', 'tasks.list', 'sessions.read', 'sessions.list', 'book.read', 'book.outline',
  'book.search', 'book.list', 'ask_user.list', 'memory.read', 'memory.search', 'memory.list']);

// ackOf reads a finished call's result: { known, rest }. `rest` is what it says
// beyond the sentence its row already stands for.
export function ackOf(name, args, result) {
  const tool = String(name || '').toLowerCase();
  const posts = (tool === 'ask_user' && args?.questions?.length) || tool === 'notify';
  const key = `${tool}.${posts ? 'post' : (tool !== 'react' && args?.action) || ''}`;
  const text = String(result || '').trim();
  if (READS.has(key)) return { known: true, read: true, rest: '' };
  const m = ACKS[key]?.exec(text);
  return m ? { known: true, rest: text.slice(m[0].length).trim() } : { known: false, rest: text };
}

const str = (v) => (typeof v === 'string' ? v.trim() : '');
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

// taskTitleIn reads the task a tool's answer names with its title ("Created
// task #12: Waiting list"), as [id, title], or null.
export function taskTitleIn(result) {
  const m = /^[^#\n]{0,40}#(\d+)[^:\n]{0,60}: ([^\n]+)/.exec(String(result || ''));
  if (!m) return null;
  const title = m[2].replace(/\. (?:It is not work|Keep working|It is in the user's|Its answer and).*$/, '').replace(/\.$/, '').trim();
  return [Number(m[1]), title];
}
