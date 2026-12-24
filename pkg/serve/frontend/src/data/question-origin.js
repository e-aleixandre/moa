// question-origin.js — where a question of an owner's session is, in words:
// with its owner, taken to the user by it, or left to the user as the session
// wrote it. Pure: the server says which (pkg/serve/question_routing.go).

// itemTitle is what a For you item asks, in one line.
export function itemTitle(item) {
  if (item.kind === 'permission') {
    const arg = item.args?.command || item.args?.path || '';
    return item.tool === 'bash' && arg ? `Run ${arg}` : `Allow ${[item.tool, arg].filter(Boolean).join(' ')}`;
  }
  if (item.kind === 'secret') return item.label ? `Password for ${item.label}` : 'Enter a password';
  return item.questions?.[0]?.question || 'Question';
}

function clock(ms) {
  return new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
}

// heldText — what happens to a question its owner has if nobody does anything.
export function heldText(ask) {
  if (ask.raised) return `${ask.with_owner} asked you in its own words`;
  return ask.owner_due ? `Goes to you at ${clock(ask.owner_due)}` : `${ask.with_owner} is on it`;
}

// missedText — why a question written for the owner reached the user.
export function missedText({ owner, reason }) {
  switch (reason) {
    case 'quota': return `${owner} is out of quota`;
    case 'error': return `${owner} stopped with an error`;
    case 'detached': return `Detached from ${owner}`;
    case 'gone': return `${owner} was deleted`;
    case 'tap': return `${owner} needs you to decide`;
    default: return `${owner} did not answer in time`;
  }
}

// originOf — the note a question carries where it is read whole, or null.
// `sessionId`, with `link` as its name, is another conversation it opens.
export function originOf(item) {
  if (item.original) {
    return {
      kind: 'original', sessionId: item.original.session_id, link: item.original.title || 'the session',
      lead: 'Asked for', quote: (item.original.questions || []).join(' · '),
    };
  }
  if (item.missed) {
    // Which session it is already leads the question's own line.
    const { owner, work, task_id: task } = item.missed;
    return {
      kind: 'missed', lead: `${missedText(item.missed)}. The session wrote this for ${owner}, not for you.`,
      work: work ? `Working on: ${task ? `#${task} ` : ''}${work}` : '',
    };
  }
  if (item.with_owner) return { kind: 'held', lead: heldText(item), work: item.raised ? '' : `You can answer it now instead of ${item.with_owner}.` };
  return null;
}
