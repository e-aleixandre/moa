// stream-model.test.js — run with `bun test`
//
// Exhaustive coverage of the stream projection: this is the piece of most
// judgment, so the grouping rules (ledgers, fanout, background,
// streaming, truncation) are pinned here with plain session fixtures.
import { test, expect } from 'bun:test';
import { LIVE_FULL_MAX_CHARS, LIVE_FULL_MAX_LINES, projectStream, liveTrayAgents, turnFinalMessageId, turnFinalResponse } from './stream-model.js';
import { normalizeHistory } from './ws/history.js';
import { parseUnifiedDiff } from './util/unified-diff.js';

// ── fixture helpers ──────────────────────────────────────────────────────────
const user = (text, extra = {}) => ({ role: 'user', content: [{ type: 'text', text }], ...extra });
const assistant = (text) => ({ role: 'assistant', content: [{ type: 'text', text }] });
const tool = (id, name, args, status = 'done', result = 'ok', extra = {}) => ({
  _type: 'tool_start', tool_call_id: id, tool_name: name, args, status, result, ...extra,
});
const system = (text) => ({ _type: 'system', text });
const compaction = (id, extra = {}) => ({
  _type: 'compaction_marker', _msg_id: id, summary: 'Kept the important implementation context.',
  tokensBefore: 24000, timestamp: 1788000000000, readFiles: ['pkg/a.go'], modifiedFiles: ['pkg/b.go'], ...extra,
});
const session = (messages, extra = {}) => ({ messages, ...extra });

test('liveTrayAgents includes only live child sessions for an owner', () => {
  const ownerSession = { id: 'owner-session', kind: 'owner', messages: [], subagents: {} };
  const sessions = {
    running: { id: 'running', ownerId: 'owner-1', title: 'Run checks', state: 'running' },
    permission: { id: 'permission', ownerId: 'owner-1', title: 'Approve deploy', state: 'permission' },
    failed: { id: 'failed', ownerId: 'owner-1', title: 'Migrate stock', state: 'error', briefProgress: 'Running tests', runStartedAtMs: 1 },
    idle: { id: 'idle', ownerId: 'owner-1', title: 'Saved work', state: 'idle' },
  };
  const chips = liveTrayAgents(ownerSession, sessions, [{ id: 'owner-1', session_id: 'owner-session' }]);
  expect(chips.filter((chip) => chip.kind === 'session')).toEqual([
    expect.objectContaining({ id: 'running', name: 'Run checks', action: 'Running' }),
    expect.objectContaining({ id: 'permission', name: 'Approve deploy', action: 'Waiting for permission' }),
    expect.objectContaining({ id: 'failed', name: 'Migrate stock', action: 'Stopped with an error', state: 'error' }),
  ]);
  // A stopped child is not running: no clock beside it.
  expect(chips.find((chip) => chip.id === 'failed').time).toBeUndefined();
});

test('liveTrayAgents keeps an idle child whose async jobs are still alive, with its idle state', () => {
  const ownerSession = { id: 'owner-session', kind: 'owner', messages: [], subagents: {} };
  const sessions = {
    polled: { id: 'polled', ownerId: 'owner-1', title: 'Fan-out', state: 'idle', backgroundJobs: 2, jobsFrom: 'roster' },
    watched: { id: 'watched', ownerId: 'owner-1', title: 'Watched', state: 'idle', subagentCount: 1 },
    bash: { id: 'bash', ownerId: 'owner-1', title: 'Dev server', state: 'idle', subagents: { b1: { status: 'running', kind: 'bash' } } },
    done: { id: 'done', ownerId: 'owner-1', title: 'Finished', state: 'idle', backgroundJobs: 0, subagentCount: 0 },
    stale: { id: 'stale', ownerId: 'owner-1', title: 'Hidden, jobs ended', state: 'idle', backgroundJobs: 0, jobsFrom: 'roster', subagentCount: 1 },
    fresh: { id: 'fresh', ownerId: 'owner-1', title: 'Just opened', state: 'idle', backgroundJobs: 1, jobsFrom: 'socket', subagentCount: 0 },
  };
  const chips = liveTrayAgents(ownerSession, sessions, [{ id: 'owner-1', session_id: 'owner-session' }])
    .filter((chip) => chip.kind === 'session');
  expect(chips.map((c) => c.id)).toEqual(['polled', 'watched', 'bash']);
  expect(chips.every((c) => c.state === 'idle' && c.action === 'Idle' && c.time === undefined)).toBe(true);
  // Once the last job ends the usual rule applies again.
  sessions.polled.backgroundJobs = 0;
  expect(liveTrayAgents(ownerSession, sessions, [{ id: 'owner-1', session_id: 'owner-session' }])
    .some((c) => c.id === 'polled')).toBe(false);
});

test('liveTrayAgents adds no session chips for a non-owner session', () => {
  const chips = liveTrayAgents(
    { id: 'ordinary', messages: [], subagents: {} },
    { running: { id: 'running', ownerId: 'owner-1', state: 'running' } },
    [{ id: 'owner-1', session_id: 'owner-session' }],
  );
  expect(chips.filter((chip) => chip.kind === 'session')).toHaveLength(0);
});

test('projects the durable compaction contract as its own card block', () => {
  const [block] = projectStream(session([compaction('entry-42')]));
  expect(block).toEqual({
    kind: 'compaction', id: 'compaction-entry-42-0', msgFirst: 0, msgLast: 0,
    summary: 'Kept the important implementation context.', tokensBefore: 24000,
    timestamp: 1788000000000,
    readFiles: ['pkg/a.go'], modifiedFiles: ['pkg/b.go'],
  });
});

test('legacy compaction marker without complete custom data degrades to a minimal card', () => {
  const [block] = projectStream(session([compaction('old-entry', { summary: undefined, tokensBefore: undefined, readFiles: undefined, modifiedFiles: undefined })]));
  expect(block).toMatchObject({ kind: 'compaction', id: 'compaction-old-entry-0', summary: '', tokensBefore: 0, readFiles: [], modifiedFiles: [] });
});

test('multiple compactions have stable IDs derived from their msg_ids, not history position', () => {
  const initial = projectStream(session([user('before'), compaction('first'), compaction('second')]));
  const shifted = projectStream(session([user('new earlier message'), user('before'), compaction('first'), compaction('second')]));
  expect(initial.filter(b => b.kind === 'compaction').map(b => b.id)).toEqual(['compaction-first-0', 'compaction-second-0']);
  expect(shifted.filter(b => b.kind === 'compaction').map(b => b.id)).toEqual(['compaction-first-0', 'compaction-second-0']);
});

test('parent tasks stay in chronological order and carry explicit parent provenance', () => {
  const blocks = projectStream(session([
    user('initial task', { custom: { source: 'subagent_parent' } }),
    assistant('I started.'),
    user('steer this differently'),
    assistant('Continuing.'),
    user('resumed task', { custom: { source: 'subagent_parent' } }),
  ]));

  const waypoints = blocks.filter((block) => block.kind === 'waypoint');
  expect(waypoints.map((block) => block.text)).toEqual([
    'initial task', 'steer this differently', 'resumed task',
  ]);
  expect(waypoints.map((block) => block.fromParent === true)).toEqual([true, false, true]);
});

test('unmarked legacy user messages retain ordinary user treatment', () => {
  const [waypoint] = projectStream(session([user('older task')]));
  expect(waypoint).toMatchObject({ kind: 'waypoint', text: 'older task' });
  expect(waypoint.fromParent).toBeUndefined();
});

test('owner messages carry their owner provenance', () => {
  const [waypoint] = projectStream(session([user('check the branch', {
    custom: { source: 'owner', owner_id: 'owner-1', owner_name: 'Alpha' },
  })]));
  expect(waypoint.fromOwner).toEqual({ name: 'Alpha' });
});

// ── 1. consecutive tool calls → one ledger of N rows ─────────────────────────
test('consecutive tool calls without prose form a single ledger', () => {
  const s = session([
    tool('t1', 'read', { path: 'a.js' }),
    tool('t2', 'grep', { pattern: 'foo' }),
    tool('t3', 'bash', { command: 'ls' }),
  ]);
  const blocks = projectStream(s);
  expect(blocks).toHaveLength(1);
  expect(blocks[0].kind).toBe('document');
  expect(blocks[0].blocks).toHaveLength(1);
  const ledger = blocks[0].blocks[0];
  expect(ledger.type).toBe('ledger');
  expect(ledger.rows.map(r => r.id)).toEqual(['t1', 't2', 't3']);
  expect(ledger.rows.map(r => r.tool)).toEqual(['read', 'grep', 'bash']);
});

// ── 2. prose splits ledgers ──────────────────────────────────────────────────
test('prose between tool calls splits into two ledgers', () => {
  const s = session([
    tool('t1', 'read', { path: 'a.js' }),
    assistant('Now I will edit it.'),
    tool('t2', 'grep', { pattern: 'foo' }),
  ]);
  const blocks = projectStream(s);
  expect(blocks).toHaveLength(1);
  const doc = blocks[0];
  expect(doc.blocks.map(b => b.type)).toEqual(['ledger', 'prose', 'ledger']);
  expect(doc.blocks[0].rows).toHaveLength(1);
  expect(doc.blocks[1].text).toBe('Now I will edit it.');
  expect(doc.blocks[1].caret).toBeUndefined();
  expect(doc.blocks[2].rows).toHaveLength(1);
});

// ── 3. edit with diff → full-width sibling diff block ─────────────────────────
test('edit with a server diff emits a full-width diff sibling', () => {
  const diffResult = '@@ -10,2 +10,2 @@\n-old line\n+new line';
  const s = session([
    tool('e1', 'edit', { path: 'src/x.js' }, 'done', diffResult, { start_line: 10 }),
  ]);
  const blocks = projectStream(s);
  const doc = blocks[0];
  expect(doc.blocks.map(b => b.type)).toEqual(['ledger', 'diff']);
  const diff = doc.blocks[1];
  expect(diff.filename).toBe('src/x.js');
  expect(diff.startLine).toBe(10);
  expect(diff.diffText).toBe(diffResult);
});

test('a done edit keeps backend-numbered sibling rows clean for DiffBlock', () => {
  const diffResult = '@@ -7 +7 @@\n   7  context line\n   8 -old line\n   8 +new line';
  const s = session([
    tool('e1', 'edit', { path: 'src/x.js' }, 'done', diffResult, { start_line: 7 }),
  ]);
  const diff = projectStream(s)[0].blocks.find((block) => block.type === 'diff');

  expect(parseUnifiedDiff(diff.diffText)).toEqual([
    { oldNo: 7, newNo: 7, type: 'ctx', text: 'context line' },
    { oldNo: 8, type: 'del', text: 'old line' },
    { newNo: 8, type: 'add', text: 'new line' },
  ]);
});

test('consecutive edits with diffs stay in one ledger', () => {
  const s = session([
    tool('e1', 'edit', { path: 'a.js' }, 'done', '@@ -1,1 +1,1 @@\n-a\n+b', { start_line: 1 }),
    tool('e2', 'edit', { path: 'b.js' }, 'done', '@@ -1,1 +1,1 @@\n-c\n+d', { start_line: 1 }),
    tool('t3', 'read', { path: 'y.js' }),
  ]);
  const doc = projectStream(s)[0];
  expect(doc.blocks.map(b => b.type)).toEqual(['ledger', 'diff', 'diff']);
  expect(doc.blocks[0].rows.map(r => r.id)).toEqual(['e1', 'e2', 't3']);
});

test('a diff does not split later tools into a new ledger', () => {
  const s = session([
    tool('e1', 'edit', { path: 'x.js' }, 'done', '@@ -1,1 +1,1 @@\n-a\n+b', { start_line: 1 }),
    tool('t2', 'read', { path: 'y.js' }),
  ]);
  const doc = projectStream(s)[0];
  expect(doc.blocks.map(b => b.type)).toEqual(['ledger', 'diff']);
  expect(doc.blocks[0].rows.map(r => r.id)).toEqual(['e1', 't2']);
});

test('an edit WITHOUT a server unified diff emits no diff block (only its ledger row)', () => {
  // oldText/newText + start_line but no server diff: toolPreview builds a
  // formatDiff fallback that is NOT a unified diff (DiffBlock would render it
  // empty), so we must not emit a diff block — just the ledger row.
  const s = session([
    tool('e1', 'edit', { path: 'x.js', oldText: 'foo', newText: 'bar' }, 'done', '', { start_line: 5 }),
  ]);
  const doc = projectStream(s)[0];
  expect(doc.blocks.map(b => b.type)).toEqual(['ledger']);
  expect(doc.blocks[0].rows[0].id).toBe('e1');
  expect(doc.blocks.some(b => b.type === 'diff')).toBe(false);
});

test('an edit WITH a server unified diff emits a diff block', () => {
  const s = session([
    tool('e1', 'edit', { path: 'src/x.js', oldText: 'a', newText: 'b' }, 'done', '--- a/src/x.js\n+++ b/src/x.js\n@@ -1,1 +1,1 @@\n-a\n+b', { start_line: 3 }),
  ]);
  const doc = projectStream(s)[0];
  expect(doc.blocks.map(b => b.type)).toEqual(['ledger', 'diff']);
  const diff = doc.blocks[1];
  expect(diff.filename).toBe('src/x.js');
  expect(diff.startLine).toBe(3);
  expect(diff.diffText).toContain('@@');
});

// ── 4. status mapping ────────────────────────────────────────────────────────
test('tool status maps done→ok, error→err, rejected→warn', () => {
  const s = session([
    tool('t1', 'bash', { command: 'a' }, 'done', 'ok'),
    tool('t2', 'bash', { command: 'b' }, 'error', 'boom'),
    tool('t3', 'bash', { command: 'c' }, 'rejected', 'denied'),
  ]);
  const rows = projectStream(s)[0].blocks[0].rows;
  expect(rows.map(r => r.status)).toEqual(['ok', 'err', 'warn']);
});

test('bash ledger rows retain the full command while their row summary stays shortened', () => {
  const command = `printf '${'x'.repeat(110)}' && \\
  printf '\nsecond line'`;
  const s = session([tool('t1', 'bash', JSON.stringify({ command }), 'done', 'second line')]);
  const row = projectStream(s)[0].blocks[0].rows[0];
  expect(row.command).toBe(command);
  expect(row.command).toContain('\n  printf');
  expect(row.arg.text).toBe(`${command.split('\n')[0].slice(0, 100)}…`);
});

test('object-form bash args retain the full multiline command while the summary is shortened', () => {
  const command = `printf '${'x'.repeat(110)}' && \\
  printf '\nsecond line'`;
  const s = session([tool('t1', 'bash', { command }, 'done', 'second line')]);
  const row = projectStream(s)[0].blocks[0].rows[0];
  expect(row.command).toBe(command);
  expect(row.arg.text).toBe(`${command.split('\n')[0].slice(0, 100)}…`);
  expect(row.arg.text).not.toBe(command);
});

test('non-bash ledger rows do not retain a command property', () => {
  const s = session([tool('t1', 'read', { path: 'src/x.js' })]);
  const row = projectStream(s)[0].blocks[0].rows[0];
  expect(row.command).toBeUndefined();
});

test('finished read rows retain their full path as an input line', () => {
  const path = '/workspace/a/very/long/path/that/the/header/will/ellipsis/configuration.json';
  const s = session([tool('t1', 'read', { path }, 'done', 'contents')]);
  const row = projectStream(s)[0].blocks[0].rows[0];
  expect(row.inputLine).toBe(path);
  expect(row.body).toBe('contents');
});

test('an answered ask_user row retains its raw Q&A data without a generic body', () => {
  const questions = [{ question: 'Use TypeScript?', options: ['Yes', 'No'] }];
  const row = projectStream(session([
    tool('ask-1', 'ask_user', { questions }, 'done', 'Yes'),
  ]))[0].blocks[0].rows[0];

  expect(row.askUser).toEqual({ questions, result: 'Yes' });
  expect(row.arg.text).toBe('Use TypeScript?');
  // The answer is an ECHO, not a measure: `out` counts output, `echo` quotes a
  // one-line result. They used to be the same slot, which is what let a long
  // result push the row's own tool name to 0px.
  expect(row.echo).toBe('Yes');
  expect(row.out).toBe('');
  expect(row.body).toBeUndefined();
});

test('an ask_user row answered on the user\'s behalf echoes the answer, not the attribution line', () => {
  const questions = [{ question: 'Deploy?', options: ['Yes', 'No'] }];
  const result = "[Answered by an automation on the user's behalf, not by the user]\nNo";
  const row = projectStream(session([
    tool('ask-1', 'ask_user', { questions }, 'done', result, { askResponder: { kind: 'automation' } }),
  ]))[0].blocks[0].rows[0];

  expect(row.echo).toBe('No');
  expect(row.out).toBe('');
  // The detail panel still gets the whole result, label line included.
  expect(row.askUser).toEqual({ questions, result, responder: { kind: 'automation' } });
});

test('an ask_user answer without a non-user record is the answer as typed, even if it looks like the label', () => {
  const questions = [{ question: 'Copy this', options: [] }];
  const result = "[Answered by an automation on the user's behalf, not by the user]\nNo";
  for (const extra of [{}, { askResponder: { kind: 'user', via: 'network' } }]) {
    const row = projectStream(session([
      tool('ask-1', 'ask_user', { questions }, 'done', result, extra),
    ]))[0].blocks[0].rows[0];
    expect(row.echo).not.toBe('No');
  }
});

test('a live ask_user row is hidden while its pending card asks the question', () => {
  const questions = [{ question: 'Which colour theme?', options: ['Dark', 'Light'] }];
  const s = session([tool('ask-1', 'ask_user', { questions }, 'running')], {
    pendingAsk: { id: 'pending-ask-1', questions },
  });

  expect(projectStream(s)[0].blocks).toEqual([]);
  s.pendingAsk = null;
  expect(projectStream(s)[0].blocks[0].rows[0].tool).toBe('ask_user');
});

test('the right-hand slot separates a measure from an echo', () => {
  const [multi, single, failed, rejected] = projectStream(session([
    tool('t1', 'read', { path: 'a.go' }, 'done', 'one\ntwo\nthree'),
    tool('t2', 'bash', { command: 'git rev-parse HEAD' }, 'done', '2de38dd'),
    tool('t3', 'read', { path: '/etc/x.conf' }, 'error', 'open /etc/x.conf: no such file or directory'),
    tool('t4', 'bash', { command: 'rm -rf /' }, 'rejected', 'Rejected by the user'),
  ]))[0].blocks[0].rows;

  // Many lines: a magnitude, and nothing to quote.
  expect(multi.out).toBe('3 lines');
  expect(multi.echo).toBeUndefined();
  // One line: the line itself, and no "1 line" noise beside it.
  expect(single.out).toBe('');
  expect(single.echo).toBe('2de38dd');
  // A failure spends the slot on WHY, never on the word `error` beside a mark
  // that already says so.
  expect(failed.out).toBe('');
  expect(failed.echo).toBe('open /etc/x.conf: no such file or directory');
  expect(rejected.echo).toBe('Rejected by the user');
  expect([failed.echo, rejected.echo]).not.toContain('error');
});

test('rows whose argument is a path are marked so the ellipsis keeps the file name', () => {
  const rows = projectStream(session([
    tool('t1', 'read', { path: 'pkg/serve/ws.go' }),
    tool('t2', 'bash', { command: 'go test ./...' }),
  ]))[0].blocks[0].rows;
  expect(rows[0].argTail).toBe(true);
  expect(rows[1].argTail).toBeUndefined();
});

test('grep input lines include path and options, defaulting the path to the current directory', () => {
  const rows = projectStream(session([
    tool('t1', 'grep', { pattern: 'TODO', path: 'pkg/serve', include: '*.go', fixed_strings: true }),
    tool('t2', 'grep', { pattern: 'FIXME' }),
  ]))[0].blocks[0].rows;
  expect(rows[0].inputLine).toBe('TODO · pkg/serve · include:*.go · literal');
  expect(rows[1].inputLine).toBe('FIXME · .');
});

test('edit and multiedit rows do not project input lines', () => {
  const blocks = projectStream(session([
    tool('e1', 'edit', { path: 'src/x.js' }, 'done', '@@ -1 +1 @@\n-old\n+new'),
    tool('e2', 'multiedit', { path: 'src/y.js', edits: [] }),
  ]))[0].blocks;
  const rows = blocks.filter(block => block.type === 'ledger').flatMap(block => block.rows);
  expect(rows[0].inputLine).toBeUndefined();
  expect(rows[1].inputLine).toBeUndefined();
  expect(blocks.find(block => block.type === 'diff').filename).toBe('src/x.js');
});

// ── 5. LIVE subagents: merged into a delegation block ────────────────────────
// Only subagents still running/cancelling are read from session.subagents;
// terminated ones live in session.messages (see section 5b below). A wave of
// subagents in one turn is a single { type:'delegation' } block, not fanout.
test('two live subagents form a delegation block, one running agent row each', () => {
  const s = session([assistant('Delegating.')], {
    subagents: {
      j1: { jobId: 'j1', task: 'Analyze auth', model: 'anthropic/sonnet', status: 'running', messages: [] },
      j2: { jobId: 'j2', task: 'Analyze db', model: 'anthropic/sonnet', status: 'running', messages: [assistant('working')] },
    },
  });
  const blocks = projectStream(s);
  const doc = blocks[blocks.length - 1];
  expect(doc.kind).toBe('streaming'); // live subagents make the turn streaming
  const delegation = doc.blocks.find(b => b.type === 'delegation');
  expect(delegation).toBeTruthy();
  expect(delegation.settled).toBe(false); // still running
  expect(delegation.summary).toEqual({ total: 2, done: 0, failed: 0, cancelled: 0 });
  expect(delegation.agents).toHaveLength(2);
  const byId = Object.fromEntries(delegation.agents.map(a => [a.id, a]));
  expect(byId.j1.state).toBe('running');
  expect(byId.j1.name).toBe('Analyze auth');
  expect(byId.j1.accent).toBeTruthy();
  expect(byId.j1.action).toBeTruthy();
  expect(byId.j2.state).toBe('running');
  // accents cycle by index → the two agents differ
  expect(byId.j1.accent).not.toBe(byId.j2.accent);
  expect(doc.blocks.some(b => b.type === 'fanout')).toBe(false);
});

// The card offers "to background" exactly where the subagent view does: a
// sync job that is still running. Cancelling is refused by the backend, and an
// async job never reaches the inline block (it lives in the dock).
test('only a running sync subagent row is promotable', () => {
  const s = session([assistant('Delegating.')], {
    subagents: {
      j1: { jobId: 'j1', task: 'Sync running', status: 'running', messages: [] },
      j2: { jobId: 'j2', task: 'Sync cancelling', status: 'cancelling', messages: [] },
      j3: { jobId: 'j3', task: 'Async running', status: 'running', async: true, messages: [] },
    },
  });
  const blocks = projectStream(s);
  const delegation = blocks[blocks.length - 1].blocks.find(b => b.type === 'delegation');
  const byId = Object.fromEntries(delegation.agents.map(a => [a.id, a]));
  expect(byId.j1.promotable).toBe(true);
  expect(byId.j2.promotable).toBe(false);
  expect(byId.j3).toBeUndefined();
});

test('a single live subagent is a delegation block with one agent, no header caseness', () => {
  const s = session([assistant('Delegating.')], {
    subagents: {
      j1: { jobId: 'j1', task: 'Do the thing', model: 'anthropic/sonnet', status: 'running', messages: [] },
    },
  });
  const blocks = projectStream(s);
  const doc = blocks[blocks.length - 1];
  expect(doc.blocks.some(b => b.type === 'fanout')).toBe(false);
  const delegation = doc.blocks.find(b => b.type === 'delegation');
  expect(delegation).toBeTruthy();
  expect(delegation.agents).toHaveLength(1);
  expect(delegation.agents[0].state).toBe('running');
  expect(delegation.agents[0].name).toBe('Do the thing');
});

test('an originating tool call is suppressed in favor of its live synchronous subagent', () => {
  const s = session([
    tool('toolu_1', 'subagent', { task: 'Analyze auth' }, 'running'),
  ], {
    subagents: {
      j1: { jobId: 'j1', originToolCallId: 'toolu_1', task: 'Analyze auth', status: 'running', async: false, messages: [] },
    },
  });
  const agents = projectStream(s).flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
  expect(agents).toEqual([expect.objectContaining({ id: 'j1', state: 'running' })]);
});

test('a synchronous originating tool call becomes one done row after its subagent ends', () => {
  const s = session([
    tool('toolu_1', 'subagent', { task: 'Analyze auth' }, 'done', 'Found three issues'),
  ], {
    subagents: {
      j1: { jobId: 'j1', originToolCallId: 'toolu_1', task: 'Analyze auth', status: 'completed', async: false, messages: [] },
    },
  });
  const agents = projectStream(s).flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
  expect(agents).toEqual([expect.objectContaining({ id: 'j1', state: 'done', chip: 'Found three issues' })]);
});

test('an async originating tool call appears once in the dock and its canonical completion appears once inline', () => {
  const running = session([
    tool('call_1', 'subagent', { task: 'Review ws.go' }, 'done'),
  ], {
    subagents: {
      j1: { jobId: 'j1', originToolCallId: 'call_1', task: 'Review ws.go', status: 'running', async: true, messages: [] },
    },
  });
  const runningAgents = projectStream(running).flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
  expect(runningAgents).toHaveLength(0);
  expect(liveTrayAgents(running)).toEqual([expect.objectContaining({ id: 'j1', kind: 'subagent' })]);

  const completed = session([
    tool('call_1', 'subagent', { task: 'Review ws.go' }, 'done'),
    tool('subagent-j1', 'subagent', { task: 'Review ws.go' }, 'done', 'Looks good'),
  ], {
    subagents: {
      j1: { jobId: 'j1', originToolCallId: 'call_1', task: 'Review ws.go', status: 'completed', async: true, messages: [] },
    },
  });
  const completedAgents = projectStream(completed).flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
  expect(completedAgents).toEqual([expect.objectContaining({ id: 'j1', state: 'done', chip: 'Looks good' })]);
  expect(liveTrayAgents(completed)).toHaveLength(0);
});

// After a reload nothing is live, so the tool call's own ID — the provider's —
// is all that is left of the link to the job. The subagent tool records the job
// ID on its result for exactly this: without it the restored row would point at
// a job the server has never heard of, and tapping it would do nothing.
test('a restored tool call opens the job recorded on its result', () => {
  const s = session([
    tool('toolu_1', 'subagent', { task: 'Analyze auth' }, 'done', 'Found three issues', { subagentJobId: 'sa-1' }),
  ]);
  const agents = projectStream(s).flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
  expect(agents).toEqual([expect.objectContaining({ id: 'sa-1', state: 'done' })]);
});

test('a restored async tool call yields to its completion card instead of doubling it', () => {
  const s = session([
    tool('call_1', 'subagent', { task: 'Review ws.go' }, 'done', 'Subagent started in background.', { subagentJobId: 'sa-1' }),
    tool('subagent-sa-1', 'subagent', { task: 'Review ws.go' }, 'done', 'Looks good'),
  ]);
  const agents = projectStream(s).flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
  expect(agents).toEqual([expect.objectContaining({ id: 'sa-1', state: 'done', chip: 'Looks good' })]);
});

test('parallel subagents with identical tasks remain distinct by origin tool call ID', () => {
  const s = session([
    tool('toolu_1', 'subagent', { task: 'Review the same file' }, 'running'),
    tool('toolu_2', 'subagent', { task: 'Review the same file' }, 'running'),
  ], {
    subagents: {
      j1: { jobId: 'j1', originToolCallId: 'toolu_1', task: 'Review the same file', status: 'running', async: false, messages: [] },
      j2: { jobId: 'j2', originToolCallId: 'toolu_2', task: 'Review the same file', status: 'running', async: false, messages: [] },
    },
  });
  const agents = projectStream(s).flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));
  expect(agents.map(agent => agent.id).sort()).toEqual(['j1', 'j2']);
});

test('an empty subagent origin ID does not suppress an unrelated empty-ID tool card', () => {
  const s = session([
    tool('', 'subagent', { task: 'Legacy delegation' }, 'done', 'finished'),
    tool('', 'read', { path: 'still-visible.txt' }, 'done', 'contents'),
  ], {
    subagents: {
      legacy: { jobId: 'legacy', originToolCallId: '', task: 'Legacy delegation', status: 'completed', async: false, messages: [] },
    },
  });
  const blocks = projectStream(s);
  const ledgers = blocks.flatMap(block => (block.blocks || []).filter(inner => inner.type === 'ledger'));

  expect(ledgers).toHaveLength(1);
  expect(ledgers[0].rows).toEqual([expect.objectContaining({ id: '', tool: 'read' })]);
});

test('a terminal subagent origin card remains once when its live entry is gone', () => {
  const s = session([
    tool('toolu_sync1', 'subagent', { task: 'Review auth' }, 'done', 'Found an issue'),
  ]);
  const agents = projectStream(s)
    .flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));

  expect(agents).toHaveLength(1);
  expect(agents[0]).toEqual(expect.objectContaining({ id: 'toolu_sync1', state: 'done', chip: 'Found an issue' }));
});

// ── 5b. TERMINATED subagents come from messages, not session.subagents ───────
test('a terminated subagent in messages folds into a delegation block, not a ledger', () => {
  const s = session([
    assistant('Delegating.'),
    tool('subagent-j1', 'subagent', { task: 'Analyze auth' }, 'done', 'Found 3 issues in auth'),
    assistant('The subagent found issues.'),
  ]);
  const doc = projectStream(s)[0];
  // prose, delegation (the subagent card), prose — in chronological order
  expect(doc.blocks.map(b => b.type)).toEqual(['prose', 'delegation', 'prose']);
  const delegation = doc.blocks[1];
  expect(delegation.settled).toBe(true); // all terminated → auto-collapses
  expect(delegation.summary).toEqual({ total: 1, done: 1, failed: 0, cancelled: 0 });
  expect(delegation.agents[0].id).toBe('j1');
  expect(delegation.agents[0].state).toBe('done');
  expect(delegation.agents[0].name).toBe('Analyze auth');
  expect(delegation.agents[0].chip).toBe('Found 3 issues in auth');
  expect(delegation.agents[0].result).toBe('Found 3 issues in auth');
  expect(doc.blocks.some(b => b.type === 'fanout')).toBe(false);
});

test('assistant prose separates completed delegation waves', () => {
  const s = session([
    tool('subagent-a', 'subagent', { task: 'First review' }, 'done', 'first result'),
    assistant('I will check one more thing.'),
    tool('subagent-b', 'subagent', { task: 'Second review' }, 'done', 'second result'),
  ]);
  const doc = projectStream(s)[0];
  const delegations = doc.blocks.filter(b => b.type === 'delegation');

  expect(doc.blocks.map(b => b.type)).toEqual(['delegation', 'prose', 'delegation']);
  expect(delegations).toHaveLength(2);
  expect(delegations.map(b => b.agents.map(a => a.id))).toEqual([['a'], ['b']]);
});

test('a normal tool separates completed delegation waves', () => {
  const s = session([
    tool('subagent-a', 'subagent', { task: 'First review' }, 'done', 'first result'),
    tool('bash-1', 'bash', { command: 'git status' }, 'done', 'clean'),
    tool('subagent-b', 'subagent', { task: 'Second review' }, 'done', 'second result'),
  ]);
  const doc = projectStream(s)[0];
  const delegations = doc.blocks.filter(b => b.type === 'delegation');

  expect(doc.blocks.map(b => b.type)).toEqual(['delegation', 'ledger', 'delegation']);
  expect(delegations.map(b => b.agents.map(a => a.id))).toEqual([['a'], ['b']]);
});

test('contiguous completed subagents remain one delegation wave', () => {
  const s = session([
    tool('subagent-a', 'subagent', { task: 'First review' }, 'done', 'first result'),
    tool('subagent-b', 'subagent', { task: 'Second review' }, 'done', 'second result'),
  ]);
  const doc = projectStream(s)[0];
  const delegations = doc.blocks.filter(b => b.type === 'delegation');

  expect(delegations).toHaveLength(1);
  expect(delegations[0].agents.map(a => a.id)).toEqual(['a', 'b']);
});

test('live prose separates a completed delegation from a live synchronous subagent', () => {
  const s = session([
    tool('subagent-a', 'subagent', { task: 'First review' }, 'done', 'first result'),
  ], {
    streamingText: 'Checking the next result.',
    subagents: {
      b: { jobId: 'b', task: 'Second review', status: 'running', async: false, messages: [] },
    },
  });
  const doc = projectStream(s)[0];
  const delegations = doc.blocks.filter(b => b.type === 'delegation');

  expect(doc.blocks.map(b => b.type)).toEqual(['delegation', 'prose', 'delegation']);
  expect(delegations.map(b => b.agents.map(a => a.id))).toEqual([['a'], ['b']]);
});

test('live thinking separates a completed delegation from a live synchronous subagent', () => {
  const s = session([
    tool('subagent-a', 'subagent', { task: 'First review' }, 'done', 'first result'),
  ], {
    thinkingText: 'Considering the next check.',
    subagents: {
      b: { jobId: 'b', task: 'Second review', status: 'running', async: false, messages: [] },
    },
  });
  const doc = projectStream(s)[0];
  const delegations = doc.blocks.filter(b => b.type === 'delegation');

  expect(delegations.map(b => b.agents.map(a => a.id))).toEqual([['a'], ['b']]);
});

test('a completed subagent lingering in session.subagents is not duplicated', () => {
  // It is already in messages as a subagent card; the map still holds it as
  // completed → must appear exactly once (from messages), never re-emitted.
  const s = session([
    assistant('Delegating.'),
    tool('subagent-j1', 'subagent', { task: 'Analyze auth' }, 'done', 'done text'),
  ], {
    subagents: {
      j1: { jobId: 'j1', task: 'Analyze auth', status: 'completed', messages: [] },
    },
  });
  const blocks = projectStream(s);
  // exactly one delegation agent references j1, and there is no fanout/background
  const agents = blocks.flatMap(b => (b.blocks || []).flatMap(x => x.agents || []));
  expect(agents.filter(a => a.id === 'j1')).toHaveLength(1);
  expect(blocks.some(b => (b.blocks || []).some(x => x.type === 'fanout' || x.type === 'background'))).toBe(false);
});

test('a still-running map entry already carded in messages is deduped by job id', () => {
  // Race: the completion card reached messages (tool_call_id `subagent-j1`)
  // but the map entry still reads `running`. The status filter alone would
  // NOT drop it — only seenJobIds does. So this pins the seenJobIds guard.
  const s = session([
    assistant('Delegating.'),
    tool('subagent-j1', 'subagent', { task: 'Analyze auth' }, 'done', 'done text'),
  ], {
    subagents: {
      j1: { jobId: 'j1', task: 'Analyze auth', status: 'running', messages: [] },
    },
  });
  const blocks = projectStream(s);
  const agents = blocks.flatMap(b => (b.blocks || []).flatMap(x => x.agents || []));
  expect(agents.filter(a => a.id === 'j1')).toHaveLength(1);
  expect(blocks.some(b => (b.blocks || []).some(x => x.type === 'fanout' || x.type === 'background'))).toBe(false);
});

test('a still-running bash map entry already carded in messages is deduped by job id', () => {
  // handleWsBashComplete uses the `bash-complete-<id>` prefix in messages.
  const s = session([
    assistant('Building.'),
    tool('bash-complete-b1', 'bash', { command: 'go build ./...' }, 'done', 'ok'),
  ], {
    subagents: {
      b1: { jobId: 'b1', kind: 'bash', task: 'go build ./...', status: 'running', messages: [] },
    },
  });
  const blocks = projectStream(s);
  const rows = blocks.flatMap(b => (b.blocks || []).flatMap(x => x.rows || []));
  expect(rows.filter(r => r.id === 'bash-complete-b1')).toHaveLength(1);
  expect(blocks.some(b => (b.blocks || []).some(x => x.type === 'background'))).toBe(false);
});

test('two sequential terminated subagents form one delegation block, two agents', () => {
  const s = session([
    assistant('Delegating two tasks.'),
    tool('subagent-j1', 'subagent', { task: 'Analyze auth' }, 'done', 'found issues'),
    tool('subagent-j2', 'subagent', { task: 'Analyze db' }, 'done', 'looks fine'),
  ]);
  const doc = projectStream(s)[0];
  expect(doc.blocks.map(b => b.type)).toEqual(['prose', 'delegation']);
  const delegation = doc.blocks[1];
  expect(delegation.agents.map(a => a.id)).toEqual(['j1', 'j2']);
  expect(delegation.summary).toEqual({ total: 2, done: 2, failed: 0, cancelled: 0 });
  expect(delegation.settled).toBe(true);
  expect(doc.blocks.some(b => b.type === 'fanout')).toBe(false);
});

// ── 6. LIVE async bash job → dock (liveTrayAgents), NOT an inline block ──────
// Async bash used to render an inline `background` block; that block is retired
// ("async in the dock, sync inline"). A live bash now only surfaces through
// liveTrayAgents() for the LiveBar, and never appears in the stream projection.
test('a live async bash job goes to the dock, not an inline background block', () => {
  const s = session([assistant('Running build.')], {
    subagents: {
      b1: {
        jobId: 'b1', kind: 'bash', task: 'go build ./...', status: 'running',
        messages: [tool('b1', 'bash', { command: 'go build ./...' }, 'running', null, { streamingResult: 'line1\nline2\ncompiling…' })],
      },
    },
  });
  const blocks = projectStream(s);
  const doc = blocks[blocks.length - 1];
  expect(doc.blocks.some(b => b.type === 'background')).toBe(false);
  // It surfaces in the dock instead.
  const tray = liveTrayAgents(s);
  expect(tray).toHaveLength(1);
  expect(tray[0]).toMatchObject({ id: 'b1', kind: 'bash', name: 'bash' });
});

test('a live async subagent goes to the dock; a sync one stays inline', () => {
  const s = session([assistant('x')], {
    subagents: {
      b1: { jobId: 'b1', kind: 'bash', task: 'sleep 1', status: 'running', messages: [] },
      async1: { jobId: 'async1', task: 'analyze', status: 'running', async: true, messages: [] },
      sync1: { jobId: 'sync1', task: 'review', status: 'running', async: false, messages: [] },
    },
  });
  const blocks = projectStream(s);
  const doc = blocks[blocks.length - 1];
  // No fanout, no background — async work is dock-only now.
  expect(doc.blocks.some(b => b.type === 'fanout')).toBe(false);
  expect(doc.blocks.some(b => b.type === 'background')).toBe(false);
  // Only the SYNC subagent appears inline in the delegation block.
  const delegation = doc.blocks.find(b => b.type === 'delegation');
  expect(delegation.agents).toHaveLength(1);
  expect(delegation.agents[0].id).toBe('sync1');
  // The async subagent + the bash go to the dock.
  const tray = liveTrayAgents(s);
  expect(tray.map(t => t.id).sort()).toEqual(['async1', 'b1']);
});

// A COMPLETED async subagent must remain reachable: while running it's in the
// dock, but once it ends its card (in messages) folds INLINE into the delegation
// block like any other terminated subagent — otherwise its result would vanish
// (the dock only holds RUNNING work). Regression for the async-history drop.
test('a completed async subagent folds inline (not dropped)', () => {
  const s = session(
    [
      assistant('Delegated the review async.'),
      // terminated async subagent card, as pushed by handleWsSubagentEnd
      tool('subagent-async1', 'subagent', { task: 'review ws.go' }, 'done', 'looks good'),
    ],
    {
      // its entry lingers in the map, still flagged async, now completed
      subagents: { async1: { jobId: 'async1', task: 'review ws.go', status: 'completed', async: true, messages: [] } },
    },
  );
  const doc = projectStream(s)[0];
  const delegation = doc.blocks.find(b => b.type === 'delegation');
  expect(delegation).toBeTruthy();
  expect(delegation.agents.map(a => a.id)).toContain('async1');
  // and it's NOT still shown as live in the dock
  expect(liveTrayAgents(s)).toHaveLength(0);
});

// ── 7. live turn → streaming, not document ───────────────────────────────────
test('streamingText plus a running tool yields a streaming block', () => {
  const s = session([
    assistant('Let me check.'),
    tool('t1', 'bash', { command: 'ls' }, 'running', null),
  ], { streamingText: 'Still working on it' });
  const blocks = projectStream(s);
  const last = blocks[blocks.length - 1];
  expect(last.kind).toBe('streaming');
  // the streamed prose is appended to the live document
  const liveProse = last.blocks.find(b => b.type === 'prose' && b.text === 'Still working on it');
  expect(liveProse).toBeTruthy();
  expect(liveProse.caret).toBe(true);
  // streamingText means the model is writing → textLive true (the doc caret blinks)
  expect(last.textLive).toBe(true);
});

test('a running tool with no streaming text is not textLive (no doc caret)', () => {
  const s = session([
    assistant('Let me check.'),
    tool('t1', 'bash', { command: 'go test ./...' }, 'running', null, { startedAt: 1 }),
  ]);
  const blocks = projectStream(s);
  const last = blocks[blocks.length - 1];
  expect(last.kind).toBe('streaming'); // still a live turn (the tool runs)
  expect(last.textLive).toBe(false); // but the model isn't writing → no doc caret
});

// ── 7b. trailing running/generating tool → its ledger row is marked `live` ───
// The tool currently in flight is the LAST row of the LAST ledger, carrying
// `live:true` and its `startedAt` timestamp so the ActivityLedger card renders
// it as the tinted running row instead of a normal terminated row.
test('a trailing running tool_start is marked live on its ledger row', () => {
  const s = session([
    tool('t1', 'read', { path: 'a.js' }, 'done', '10 lines'),
    tool('t2', 'bash', { command: 'go test ./...' }, 'running', null, { startedAt: 12345 }),
  ]);
  const blocks = projectStream(s);
  const doc = blocks[blocks.length - 1];
  const ledger = doc.blocks.find(b => b.type === 'ledger');
  expect(ledger.rows).toHaveLength(2);
  expect(ledger.rows[0].live).toBeUndefined();
  expect(ledger.rows[1].live).toBe(true);
  expect(ledger.rows[1].startedAt).toBe(12345);
});

test('a live tool row carries its streamingResult as a five-line tail and bounded full output', () => {
  const s = session([
    tool('t1', 'bash', { command: 'go test ./...' }, 'running', null, {
      startedAt: 1, streamingResult: 'l1\nl2\nl3\nl4\nl5\nl6\nl7',
    }),
  ]);
  const blocks = projectStream(s);
  const doc = blocks[blocks.length - 1];
  const ledger = doc.blocks.find(b => b.type === 'ledger');
  expect(ledger.rows[0].live).toBe(true);
  expect(ledger.rows[0].livePreview).toBeUndefined();
  expect(ledger.rows[0].liveTail).toBe('l3\nl4\nl5\nl6\nl7');
  expect(ledger.rows[0].liveTailStart).toBe(2);
  expect(ledger.rows[0].liveTail.split('\n').map((_line, i) => ledger.rows[0].liveTailStart + i))
    .toEqual([2, 3, 4, 5, 6]);
  expect(ledger.rows[0].liveFull).toEqual({
    kind: 'text', lines: ['l1', 'l2', 'l3', 'l4', 'l5', 'l6', 'l7'], start: 0,
  });
  expect(ledger.rows[0].liveFull.lines.length).toBeGreaterThan(ledger.rows[0].liveTail.split('\n').length);
});

test('live bash output bounds full lines and keeps absolute tail keys', () => {
  const rowFor = (lineCount) => projectStream(session([
    tool('t1', 'bash', { command: 'go test ./...' }, 'running', null, {
      streamingResult: Array.from({ length: lineCount }, (_, i) => `line ${i + 1}`).join('\n'),
    }),
  ]))[0].blocks.find(b => b.type === 'ledger').rows[0];
  const row = rowFor(LIVE_FULL_MAX_LINES + 20);

  expect(row.liveFull).toEqual(expect.objectContaining({ kind: 'text' }));
  expect(row.liveFull.lines).toHaveLength(LIVE_FULL_MAX_LINES);
  expect(row.liveFull.lines[0]).toBe('line 21');
  expect(row.liveFull.lines.at(-1)).toBe(`line ${LIVE_FULL_MAX_LINES + 20}`);
  expect(row.liveFull.start).toBe(20);
  expect(row.liveTail).toBe('line 416\nline 417\nline 418\nline 419\nline 420');
  expect(row.liveTailStart).toBe(415);
  expect(row.liveTail.split('\n')).toEqual(row.liveFull.lines.slice(-5));

  const next = rowFor(LIVE_FULL_MAX_LINES + 21);
  const fullKey = (live, line) => live.lines.indexOf(line) + live.start;
  const tailKey = (tail, start, line) => tail.split('\n').indexOf(line) + start;
  expect(fullKey(row.liveFull, 'line 22')).toBe(fullKey(next.liveFull, 'line 22'));
  expect(tailKey(row.liveTail, row.liveTailStart, 'line 417'))
    .toBe(tailKey(next.liveTail, next.liveTailStart, 'line 417'));
});

test('live bash output applies the character cap before splitting', () => {
  const streamingResult = `${'x'.repeat(LIVE_FULL_MAX_CHARS + 100)}\nlast line`;
  const row = projectStream(session([
    tool('t1', 'bash', { command: 'go test ./...' }, 'running', null, { streamingResult }),
  ]))[0].blocks.find(b => b.type === 'ledger').rows[0];

  expect(row.liveFull.lines).toHaveLength(2);
  expect(row.liveFull.lines.join('\n').length).toBeLessThanOrEqual(LIVE_FULL_MAX_CHARS);
  expect(row.liveTail.split('\n')).toEqual(row.liveFull.lines.slice(-5));
});

test('live bash character truncation keeps the full-stream line offset and stable keys', () => {
  const line = (number) => `line ${number} ${'x'.repeat(5000)}`;
  const rowFor = (lineCount) => projectStream(session([
    tool('t1', 'bash', { command: 'go test ./...' }, 'running', null, {
      streamingResult: Array.from({ length: lineCount }, (_, i) => line(i + 1)).join('\n'),
    }),
  ]))[0].blocks.find(b => b.type === 'ledger').rows[0];
  const row = rowFor(5);
  const next = rowFor(6);
  const keyFor = (live, number) => live.start + live.lines.findIndex(text => text.startsWith(`line ${number} `));

  expect(row.liveFull.start).toBe(1);
  expect(row.liveTailStart).toBe(1);
  expect(next.liveFull.start).toBe(2);
  expect(keyFor(row.liveFull, 4)).toBe(keyFor(next.liveFull, 4));
});

test('a live tail ignores one trailing newline and rolls real lines with stable keys', () => {
  const projectTail = (streamingResult) => {
    const s = session([
      tool('t1', 'bash', { command: 'go test ./...' }, 'running', null, { startedAt: 1, streamingResult }),
    ]);
    return projectStream(s)[0].blocks.find(b => b.type === 'ledger').rows[0];
  };

  const completed = projectTail('l1\nl2\nl3\nl4\nl5\n');
  expect(completed.liveTail).toBe('l1\nl2\nl3\nl4\nl5');
  expect(completed.liveTailStart).toBe(0);
  expect(completed.liveTail.split('\n')).not.toContain('');
  expect(completed.liveTail.split('\n').map((_line, i) => completed.liveTailStart + i))
    .toEqual([0, 1, 2, 3, 4]);

  const rolling = projectTail('l1\nl2\nl3\nl4\nl5\nl6');
  expect(rolling.liveTail).toBe('l2\nl3\nl4\nl5\nl6');
  expect(rolling.liveTailStart).toBe(1);
  expect(rolling.liveTail.split('\n')).not.toContain('');
  expect(rolling.liveTail.split('\n').map((_line, i) => rolling.liveTailStart + i))
    .toEqual([1, 2, 3, 4, 5]);
});

test('a live tool row with no streamingResult has no liveTail', () => {
  const s = session([
    tool('t1', 'read', { path: 'a.js' }, 'running', null, { startedAt: 1 }),
  ]);
  const blocks = projectStream(s);
  const doc = blocks[blocks.length - 1];
  const ledger = doc.blocks.find(b => b.type === 'ledger');
  expect(ledger.rows[0].live).toBe(true);
  expect(ledger.rows[0].liveTail).toBeUndefined();
});

test('a generating tool_start (args still streaming) is also marked live', () => {
  const s = session([
    tool('t1', 'edit', {}, 'generating', null, { startedAt: 999 }),
  ]);
  const blocks = projectStream(s);
  const doc = blocks[blocks.length - 1];
  const ledger = doc.blocks.find(b => b.type === 'ledger');
  expect(ledger.rows[0].live).toBe(true);
  expect(ledger.rows[0].startedAt).toBe(999);
});

test('a generating write exposes its growing content in a five-line live window', () => {
  const rowFor = (content) => projectStream(session([
    tool('t1', 'write', { path: 'notes.txt', content }, 'generating', null, { startedAt: 1 }),
  ]))[0].blocks.find(b => b.type === 'ledger').rows[0];

  const partial = rowFor('first line\nsecond line');
  expect(partial.live).toBe(true);
  expect(partial.livePreview).toEqual({
    kind: 'text', lines: ['first line', 'second line'], start: 0,
  });

  const growing = rowFor('first line\nsecond line\nthird line');
  expect(growing.livePreview.lines).toEqual(['first line', 'second line', 'third line']);

  const long = rowFor(Array.from({ length: 14 }, (_, i) => `line ${i + 1}`).join('\n'));
  expect(long.livePreview).toEqual({
    kind: 'text', lines: ['line 10', 'line 11', 'line 12', 'line 13', 'line 14'], start: 9,
  });
  expect(long.liveFull).toEqual({
    kind: 'text', lines: Array.from({ length: 14 }, (_, i) => `line ${i + 1}`), start: 0,
  });
  expect(long.liveFull.lines.length).toBeGreaterThan(long.livePreview.lines.length);
});

test('a generating edit exposes a parsed five-line diff tail with its types intact', () => {
  const streamedDiff = [
    '@@ -1,7 +1,7 @@',
    ' one',
    '-two',
    '+two!',
    ' three',
    '-four',
    '+four!',
    ' five',
    '-six',
    '+six!',
  ].join('\n');
  const s = session([
    tool('t1', 'edit', { path: 'a.js' }, 'generating', streamedDiff),
  ]);
  const row = projectStream(s)[0].blocks.find(b => b.type === 'ledger').rows[0];
  expect(row.livePreview.kind).toBe('diff');
  expect(row.livePreview.start).toBe(4);
  expect(row.livePreview.lines.map(line => line.type)).toEqual(['del', 'add', 'ctx', 'del', 'add']);
  expect(row.livePreview.lines).toEqual([
    expect.objectContaining({ type: 'del', text: 'four' }),
    expect.objectContaining({ type: 'add', text: 'four!' }),
    expect.objectContaining({ type: 'ctx', text: 'five' }),
    expect.objectContaining({ type: 'del', text: 'six' }),
    expect.objectContaining({ type: 'add', text: 'six!' }),
  ]);
  expect(row.liveFull.kind).toBe('diff');
  expect(row.liveFull.lines).toHaveLength(9);
  expect(row.liveFull.lines.length).toBeGreaterThan(row.livePreview.lines.length);
  expect(row.liveFull.lines.map(line => line.type)).toEqual([
    'ctx', 'del', 'add', 'ctx', 'del', 'add', 'ctx', 'del', 'add',
  ]);
});

test('live argument previews suppress concurrent output tails', () => {
  const rowFor = (name, args) => projectStream(session([
    tool('t1', name, args, 'running', null, {
      streamingResult: '@@ -1 +1 @@\n-before\n+after',
    }),
  ]))[0].blocks.find(b => b.type === 'ledger').rows[0];

  const write = rowFor('write', { path: 'notes.txt', content: 'growing content' });
  expect(write.livePreview).toEqual({ kind: 'text', lines: ['growing content'], start: 0 });
  expect(write.liveFull).toEqual({ kind: 'text', lines: ['growing content'], start: 0 });
  expect(write.liveTail).toBeUndefined();

  const edit = rowFor('edit', { path: 'a.js', oldText: 'before', newText: 'after' });
  expect(edit.livePreview.kind).toBe('diff');
  expect(edit.liveFull.kind).toBe('diff');
  expect(edit.liveTail).toBeUndefined();

  const multiedit = rowFor('multiedit', {
    path: 'a.js', edits: [{ oldText: 'before', newText: 'after' }],
  });
  expect(multiedit.livePreview.kind).toBe('diff');
  expect(multiedit.liveFull.kind).toBe('diff');
  expect(multiedit.liveTail).toBeUndefined();

  const bash = rowFor('bash', { command: 'printf done' });
  expect(bash.livePreview).toBeUndefined();
  expect(bash.liveTail).toBe('@@ -1 +1 @@\n-before\n+after');
});

test('a large live edit keeps only its last five parsed diff rows', () => {
  const oldText = Array.from({ length: 5000 }, (_, i) => `old ${i}`).join('\n');
  const newText = Array.from({ length: 5000 }, (_, i) => `new ${i}`).join('\n');
  const row = projectStream(session([
    tool('t1', 'edit', { path: 'a.js', oldText, newText }, 'generating', null),
  ]))[0].blocks.find(b => b.type === 'ledger').rows[0];

  expect(row.livePreview.lines).toHaveLength(5);
  expect(row.livePreview.start).toBeGreaterThan(0);
  expect(row.livePreview.lines).toContainEqual(expect.objectContaining({ type: 'add', text: 'new 4999' }));
  expect(row.liveFull).toEqual(expect.objectContaining({ kind: 'diff' }));
  expect(row.liveFull.lines.length).toBeLessThanOrEqual(LIVE_FULL_MAX_LINES);
  expect(row.liveFull.lines.length).toBeGreaterThan(row.livePreview.lines.length);
  expect(row.liveFull.lines).toContainEqual(expect.objectContaining({ type: 'add', text: 'new 4999' }));
});

test('a long live server diff is bounded while a done diff remains whole', () => {
  const diffResult = [
    '@@ -1,450 +1,450 @@',
    ...Array.from({ length: 450 }, (_, i) => `+new ${i + 1}`),
  ].join('\n');
  const live = projectStream(session([
    tool('e1', 'edit', { path: 'a.js' }, 'generating', diffResult),
  ]))[0].blocks.find(b => b.type === 'ledger').rows[0];
  const done = projectStream(session([
    tool('e1', 'edit', { path: 'a.js' }, 'done', diffResult),
  ]))[0].blocks.find(b => b.type === 'diff');

  expect(live.liveFull).toEqual(expect.objectContaining({ kind: 'diff', start: 50 }));
  expect(live.liveFull.lines).toHaveLength(LIVE_FULL_MAX_LINES);
  expect(live.liveFull.lines[0]).toEqual(expect.objectContaining({ type: 'add', text: 'new 51' }));
  expect(live.livePreview.start).toBe(445);
  expect(done.diffText).toBe(diffResult);
});

test('a char-bounded live server diff keeps its first retained change prefix', () => {
  const firstRetained = '+first retained';
  const secondRetained = '-second retained';
  const base = `${firstRetained}\n${secondRetained}`;
  const tail = `${base}\n+${'x'.repeat(LIVE_FULL_MAX_CHARS - base.length - 2)}`;
  const diffResult = `@@ -1,4 +1,4 @@\n+hidden above the window\n${tail}`;
  const row = projectStream(session([
    tool('e1', 'edit', { path: 'a.js' }, 'generating', diffResult),
  ]))[0].blocks.find(b => b.type === 'ledger').rows[0];

  expect(tail).toHaveLength(LIVE_FULL_MAX_CHARS);
  expect(row.liveFull.start).toBe(1);
  expect(row.liveFull.lines.map(line => line.type)).toEqual(['add', 'del', 'add']);
  expect(row.liveFull.lines[0]).toEqual(expect.objectContaining({ type: 'add', text: 'first retained' }));
  expect(row.liveFull.lines).not.toContainEqual(expect.objectContaining({ text: expect.stringContaining('@@') }));
});

test('a live bash keeps its command in the header instead of duplicating it as a preview', () => {
  const s = session([
    tool('t1', 'bash', { command: 'go test ./...' }, 'generating', null),
  ]);
  const row = projectStream(s)[0].blocks.find(b => b.type === 'ledger').rows[0];
  expect(row.arg.text).toBe('go test ./...');
  expect(row.livePreview).toBeUndefined();
});

test('a completed write retains its normal static body, not a live preview', () => {
  const s = session([
    tool('t1', 'write', { path: 'notes.txt', content: 'finished content' }, 'done', 'wrote file'),
  ]);
  const row = projectStream(s)[0].blocks.find(b => b.type === 'ledger').rows[0];
  expect(row.live).toBeUndefined();
  expect(row.body).toBe('finished content');
  expect(row.livePreview).toBeUndefined();
});

test('a terminated tool_start is never marked live', () => {
  const s = session([tool('t1', 'bash', { command: 'ls' }, 'done', 'ok')]);
  const blocks = projectStream(s);
  const doc = blocks[0];
  const ledger = doc.blocks.find(b => b.type === 'ledger');
  expect(ledger.rows[0].live).toBeUndefined();
});

test('a finished turn is a document, never streaming', () => {
  const s = session([assistant('All done.'), tool('t1', 'bash', { command: 'ls' }, 'done', 'ok')]);
  const blocks = projectStream(s);
  expect(blocks.every(b => b.kind !== 'streaming')).toBe(true);
  expect(blocks[0].kind).toBe('document');
});

// ── 8. thinking text → live turn, but NOT painted ────────────────────────────
// Thinking is deliberately not projected to a rendered block (it streams then
// vanishes when the turn ends, which read as a block appearing and disappearing
// unrecoverably). The turn is still "streaming" (live caret / auto-scroll key
// off session.thinkingText), we just don't draw a thinking block.
test('thinkingText keeps the turn live but produces no thinking block', () => {
  const s = session([assistant('hmm')], { thinkingText: 'considering options' });
  const blocks = projectStream(s);
  const last = blocks[blocks.length - 1];
  expect(last.kind).toBe('streaming');
  expect(last.textLive).toBe(true);
  expect(last.blocks.find(b => b.type === 'thinking')).toBeUndefined();
});

test('a thinking-only running turn has no inline prose caret', () => {
  const s = session([assistant('hmm')], {
    state: 'running',
    thinkingText: 'considering options',
  });
  const blocks = projectStream(s);
  const doc = blocks[blocks.length - 1];
  expect(doc.kind).toBe('streaming');
  expect(doc.blocks.some(b => b.type === 'prose' && b.caret === true)).toBe(false);
});

// ── 9. history truncation notice ─────────────────────────────────────────────
test('historyTruncated emits a leading system block', () => {
  const s = session([user('hi')], { historyTruncated: true });
  const blocks = projectStream(s);
  expect(blocks[0].kind).toBe('system');
  expect(blocks[0].text).toBe('Older messages…');
});

test('a complete history longer than 200 messages has no truncation notice', () => {
  const many = [];
  for (let i = 0; i < 201; i++) many.push(assistant('x'));
  const blocks = projectStream(session(many));
  expect(blocks[0].kind).toBe('document');
  expect(blocks.some(block => block.text === 'Older messages…')).toBe(false);
});

test('persisted block ids are invariant when older messages are prepended', () => {
  const existing = [
    { role: 'user', _msg_id: 'user-existing', content: [{ type: 'text', text: 'question' }] },
    { role: 'assistant', _msg_id: 'assistant-existing', content: [{ type: 'text', text: 'answer' }] },
    { _type: 'tool_start', _msg_id: 'tool-existing', tool_call_id: 'edit-1', tool_name: 'edit', args: { path: 'x.js' }, status: 'done', result: '@@ -1 +1 @@\n-old\n+new' },
    { _type: 'system', _msg_id: 'system-existing', text: 'compacted' },
  ];
  const prepend = [
    { role: 'user', _msg_id: 'user-old', content: [{ type: 'text', text: 'old question' }] },
    { role: 'assistant', _msg_id: 'assistant-old', content: [{ type: 'text', text: 'old answer' }] },
  ];
  const idsOf = (messages) => projectStream(session(messages)).flatMap(block => [
    block.id,
    ...(block.blocks || []).map(inner => inner.id),
  ]);

  const existingIds = idsOf(existing);
  const prependedIds = idsOf(prepend);
  expect(idsOf([...prepend, ...existing]).slice(prependedIds.length)).toEqual(existingIds);
});

test('persisted block ids remain unique within one projection', () => {
  const blocks = projectStream(session([
    { role: 'assistant', _msg_id: 'assistant-1', content: [{ type: 'text', text: 'before' }] },
    { _type: 'tool_start', _msg_id: 'tool-1', tool_call_id: 'edit-1', tool_name: 'edit', args: { path: 'x.js' }, status: 'done', result: '@@ -1 +1 @@\n-old\n+new' },
    // normalizeHistory can split one assistant message around tool calls.
    { role: 'assistant', _msg_id: 'assistant-1', content: [{ type: 'text', text: 'after' }] },
  ]));
  const ids = blocks.flatMap(block => [block.id, ...(block.blocks || []).map(inner => inner.id)]);
  expect(new Set(ids).size).toBe(ids.length);
});

// ── 10. multi-turn separation ────────────────────────────────────────────────
test('a steered user message carries a steer flag on its waypoint', () => {
  const s = session([
    user('do the thing'),
    assistant('working on it'),
    user('actually, focus on tests', { _steer_id: 'st-1' }),
    assistant('ok, tests it is'),
  ]);
  const blocks = projectStream(s);
  const wps = blocks.filter((b) => b.kind === 'waypoint');
  expect(wps[0].steer).toBeUndefined(); // a normal turn opener
  expect(wps[1].steer).toBe(true); // the injected steer
});

test('two user turns produce two waypoints and two separate documents', () => {
  const s = session([
    user('first question'),
    assistant('first answer'),
    tool('t1', 'read', { path: 'a.js' }),
    assistant('more'),
    user('second question'),
    assistant('second answer'),
  ]);
  const blocks = projectStream(s);
  const kinds = blocks.map(b => b.kind);
  expect(kinds).toEqual(['waypoint', 'document', 'waypoint', 'document']);
  expect(blocks[0].text).toBe('first question');
  expect(blocks[2].text).toBe('second question');
  // first document has prose, ledger, prose in order
  expect(blocks[1].blocks.map(b => b.type)).toEqual(['prose', 'ledger', 'prose']);
  expect(blocks[3].blocks.map(b => b.type)).toEqual(['prose']);
});

test('a system line closes the current document', () => {
  const s = session([
    assistant('before'),
    system('✂ Context compacted'),
    assistant('after'),
  ]);
  const blocks = projectStream(s);
  expect(blocks.map(b => b.kind)).toEqual(['document', 'system', 'document']);
  expect(blocks[1].text).toBe('✂ Context compacted');
});

// ── 11. robustness ───────────────────────────────────────────────────────────
test('null session returns an empty array', () => {
  expect(projectStream(null)).toEqual([]);
});

test('empty session returns an empty array', () => {
  expect(projectStream(session([]))).toEqual([]);
  expect(projectStream({})).toEqual([]);
});

test('user message with an image attachment does not break and is preserved', () => {
  const msg = {
    role: 'user',
    content: [
      { type: 'text', text: 'look at this' },
      { type: 'image', source: { data: 'xxx' } },
    ],
  };
  const blocks = projectStream(session([msg]));
  expect(blocks).toHaveLength(1);
  expect(blocks[0].kind).toBe('waypoint');
  expect(blocks[0].text).toBe('look at this');
  expect(blocks[0].attachments).toHaveLength(1);
  expect(blocks[0].attachments[0].type).toBe('image');
});

test('user message time is carried through when present', () => {
  // `timestamp` is the field the server actually sends (core.Message); `ts` is
  // the session log's private name for it and never reaches a client.
  const blocks = projectStream(session([user('hi', { timestamp: 1234 })]));
  expect(blocks[0].time).toBe(1234);
});

test('a user message with no timestamp gets no time, never a substitute', () => {
  const blocks = projectStream(session([user('hi')]));
  expect(blocks[0].time).toBeUndefined();
});

test('the session log field name `ts` is not read: it never leaves the server', () => {
  const blocks = projectStream(session([user('hi', { ts: 1234 })]));
  expect(blocks[0].time).toBeUndefined();
});

test('output blocks are plain serializable objects (no functions)', () => {
  const s = session([user('q'), assistant('a'), tool('t1', 'read', { path: 'a.js' })]);
  const blocks = projectStream(s);
  // round-trips through JSON without loss → confirms pure/serializable
  expect(JSON.parse(JSON.stringify(blocks))).toEqual(blocks);
});

test('a tool with undefined args and result does not break', () => {
  const s = session([{ _type: 'tool_start', tool_call_id: 't1', tool_name: 'read' }]);
  const blocks = projectStream(s);
  const row = blocks[0].blocks[0].rows[0];
  expect(row.id).toBe('t1');
  expect(row.tool).toBe('read');
  expect(row.arg.text).toBe('');
  expect(row.out).toBe('');
});

test('a live subagent without messages does not break', () => {
  const s = session([assistant('x')], {
    subagents: { j1: { jobId: 'j1', task: 'do', status: 'running' } },
  });
  const doc = projectStream(s)[projectStream(s).length - 1];
  const delegation = doc.blocks.find(b => b.type === 'delegation');
  expect(delegation).toBeTruthy();
  expect(delegation.agents[0].name).toBe('do');
  expect(delegation.agents[0].state).toBe('running');
});

test('a failed subagent is summarised as failed with an error chip', () => {
  const s = session([
    assistant('Delegating.'),
    tool('subagent-j1', 'subagent', { task: 'Break things' }, 'error', 'panic: nil map'),
  ]);
  const doc = projectStream(s)[0];
  const delegation = doc.blocks.find(b => b.type === 'delegation');
  expect(delegation.agents[0].state).toBe('failed');
  expect(delegation.agents[0].chip).toBe('panic: nil map');
  expect(delegation.agents[0].error).toBe('panic: nil map');
  expect(delegation.summary).toEqual({ total: 1, done: 0, failed: 1, cancelled: 0 });
  expect(delegation.settled).toBe(true);
});

test('a live subagent joins the same turn\'s already-terminated agents in one block', () => {
  // One subagent already finished (card in messages) while another is still
  // running (map) in the SAME turn → one delegation block, two agents, unsettled.
  const s = session([
    assistant('Delegating two.'),
    tool('subagent-j1', 'subagent', { task: 'first' }, 'done', 'ok'),
  ], {
    subagents: {
      j2: { jobId: 'j2', task: 'second', status: 'running', messages: [] },
    },
  });
  const doc = projectStream(s)[projectStream(s).length - 1];
  const delegation = doc.blocks.find(b => b.type === 'delegation');
  expect(delegation.agents.map(a => a.id)).toEqual(['j1', 'j2']);
  expect(delegation.agents[0].state).toBe('done');
  expect(delegation.agents[1].state).toBe('running');
  expect(delegation.settled).toBe(false);
  expect(delegation.summary).toEqual({ total: 2, done: 1, failed: 0, cancelled: 0 });
});

test('a cancelled subagent keeps a distinct cancelled state', () => {
  const s = session([
    assistant('Delegating.'),
    tool('subagent-j1', 'subagent', { task: 'Long job' }, 'cancelled', 'stopped by user'),
  ]);
  const doc = projectStream(s)[0];
  const delegation = doc.blocks.find(b => b.type === 'delegation');
  expect(delegation.agents[0].state).toBe('cancelled');
  // the header says it in words, so cancelled is not counted as failed
  expect(delegation.summary).toEqual({ total: 1, done: 0, failed: 0, cancelled: 1 });
  expect(delegation.settled).toBe(true);
});

test('subagent_wait is dropped entirely — never a ledger row', () => {
  const s = session([
    assistant('Waiting on the subagent.'),
    tool('wait-1', 'subagent_wait', { job_id: 'j1' }, 'done', 'joined'),
    tool('subagent-j1', 'subagent', { task: 'work' }, 'done', 'ok'),
  ]);
  const doc = projectStream(s)[0];
  // No ledger holding a subagent_wait row; only the delegation block.
  const ledgers = doc.blocks.filter(b => b.type === 'ledger');
  expect(ledgers).toHaveLength(0);
  const delegation = doc.blocks.find(b => b.type === 'delegation');
  expect(delegation.agents.map(a => a.id)).toEqual(['j1']);
});

test('a terminated card carries its saved accentIndex over a jobId-hash fallback', () => {
  const s = session([
    assistant('Delegating.'),
    tool('subagent-j1', 'subagent', { task: 'work' }, 'done', 'ok', { accentIndex: 3 }),
  ]);
  const doc = projectStream(s)[0];
  const delegation = doc.blocks.find(b => b.type === 'delegation');
  // FANOUT_ACCENTS[3] === 'peach'
  expect(delegation.agents[0].accent).toBe('peach');
});

test('a terminated card with no accent source is stable (not always slot 0)', () => {
  const mk = (jobId) => {
    const s = session([
      assistant('Delegating.'),
      tool(`subagent-${jobId}`, 'subagent', { task: 'work' }, 'done', 'ok'),
    ]);
    const doc = projectStream(s)[0];
    return doc.blocks.find(b => b.type === 'delegation').agents[0].accent;
  };
  // Deterministic per jobId, and the same job twice yields the same color.
  expect(mk('alpha')).toBe(mk('alpha'));
});

test('projectStream does not mutate the input session', () => {
  const s = session([assistant('x')], {
    subagents: { j1: { jobId: 'j1', task: 'do', status: 'running', messages: [] } },
  });
  const snapshot = JSON.parse(JSON.stringify(s));
  projectStream(s);
  expect(JSON.parse(JSON.stringify(s))).toEqual(snapshot);
});

// ── 12. stable block ids (keys must survive re-projection) ─────────
test('block ids are stable across re-projection and unique', () => {
  const s = session([
    user('do it', { msg_id: 'u1' }),
    assistant('working'),
    tool('t1', 'read', { path: 'a.js' }),
    assistant('done'),
  ]);
  const a = projectStream(s);
  const b = projectStream(s); // same input, projected again
  const idsA = a.map(x => x.id);
  const idsB = b.map(x => x.id);
  expect(idsA).toEqual(idsB); // top-level ids identical run to run
  expect(new Set(idsA).size).toBe(idsA.length); // and unique
  // sub-block ids inside the document are also present and stable
  const docA = a.find(x => x.kind === 'document');
  const docB = b.find(x => x.kind === 'document');
  expect(docA.blocks.map(x => x.id)).toEqual(docB.blocks.map(x => x.id));
  expect(docA.blocks.every(x => x.id != null)).toBe(true);
});

test('growing the conversation keeps earlier block ids unchanged', () => {
  const base = [
    user('first', { msg_id: 'u1' }),
    assistant('reply one'),
  ];
  const before = projectStream(session([...base]));
  const after = projectStream(session([...base, user('second', { msg_id: 'u2' }), assistant('reply two')]));
  // the first waypoint + first document keep the same ids after new turns arrive
  expect(after[0].id).toBe(before[0].id);
  expect(after[1].id).toBe(before[1].id);
});

// ── Conversation only when there IS a conversation ──────────────────────────
// A row's id must name a child the server can serve before the UI offers to
// open it. Two ids never do: a bare provider tool-call ID (nothing recorded
// the job it spawned) and the synthetic `subagent_<msgId>` key normalizeHistory
// mints for a legacy notification it could not match. Offering Conversation
// there renders a button whose only possible outcome is nothing.
test('a terminal card whose id names no real child offers no Conversation', () => {
  const s = session([
    tool('toolu_orphan', 'subagent', { task: 'Legacy delegation' }, 'done', 'finished'),
    tool('subagent_msg-42', 'subagent', { task: 'Unmatched legacy card' }, 'done', 'finished'),
  ]);
  const agents = projectStream(s).flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));

  expect(agents.map(agent => agent.openable)).toEqual([false, false]);
});

test('a card backed by a real job stays openable', () => {
  const s = session([
    tool('subagent-sa-1', 'subagent', { task: 'Review ws.go' }, 'done', 'Looks good'),
    tool('toolu_1', 'subagent', { task: 'Analyze auth' }, 'done', 'Found issues', { subagentJobId: 'sa-2' }),
  ]);
  const agents = projectStream(s).flatMap(block => (block.blocks || []).flatMap(inner => inner.agents || []));

  expect(agents).toEqual([
    expect.objectContaining({ id: 'sa-1', openable: true }),
    expect.objectContaining({ id: 'sa-2', openable: true }),
  ]);
});

// ── wake-on-event ────────────────────────────────────────────────────────────
// An event is delivered as a user-role message because that is the only role
// the model can receive it in. It must never render as the owner's waypoint:
// nobody typed it.
const event = (text, custom = {}, extra = {}) => user(text, {
  _msg_id: 'ev-msg-1',
  custom: { source: 'event', id: 'ev_1', source_name: 'sentry-tienda', title: 'Checkout 500s', ...custom },
  ...extra,
});

test('a delivered event is projected as its own block, not a waypoint', () => {
  const [block] = projectStream(session([event('{"level":"error"}')]));
  expect(block).toEqual({
    kind: 'event', id: 'event-ev-msg-1-0', msgFirst: 0, msgLast: 0,
    source: 'sentry-tienda', title: 'Checkout 500s', body: '{"level":"error"}',
    time: undefined, steer: false, autorun: true,
  });
});

test('a WS init event envelope survives history normalization', () => {
  const [message] = normalizeHistory([{
    role: 'user', msg_id: 'event-msg', timestamp: 1725357600000,
    content: [{ type: 'text', text: '<event>build failed</event>' }],
    custom: {
      source: 'event', id: 'ev_1', source_name: 'ci', title: 'Build failed',
      autorun: false, steer: true,
    },
  }]);
  expect(message.custom).toEqual({
    source: 'event', id: 'ev_1', source_name: 'ci', title: 'Build failed',
    autorun: false, steer: true,
  });
  const [block] = projectStream(session([message]));
  expect(block).toMatchObject({
    kind: 'event', source: 'ci', title: 'Build failed',
    body: '<event>build failed</event>', time: 1725357600000,
    autorun: false, steer: true,
  });
});

test('an event closes the assistant turn before it, like every other user message', () => {
  const blocks = projectStream(session([assistant('Done.'), event('{}'), assistant('Looking.')]));
  expect(blocks.map((b) => b.kind)).toEqual(['document', 'event', 'document']);
});

test('a steered delivery and a skipped autorun are carried on the block', () => {
  const [steered] = projectStream(session([event('{}', { steer: true })]));
  expect(steered).toMatchObject({ steer: true, autorun: true });
  const [quiet] = projectStream(session([event('{}', { autorun: false })]));
  expect(quiet).toMatchObject({ autorun: false });
});

// Absence must not read as "autorun was off": most transcripts will carry no
// flag at all, and claiming every one of them skipped its turn would be a lie
// on the majority of the history.
test('an event without an autorun flag is treated as having run', () => {
  const [block] = projectStream(session([event('{}', { autorun: undefined })]));
  expect(block.autorun).toBe(true);
});

test('an ordinary user message is still a waypoint', () => {
  const [block] = projectStream(session([user('do the thing')]));
  expect(block.kind).toBe('waypoint');
});

// ── project owners: reports ──────────────────────────────────────────────────
// A batch of reports arrives the same way an event does, and for the same
// reason must not read as something the owner typed.
test('a batch of reports is projected as an event block, not a waypoint', () => {
  const [block] = projectStream(session([user('Reports from 2 sessions of your project:', {
    _msg_id: 'rep-msg-1',
    custom: { source: 'report', batch: 'rep_abc', count: 2 },
  })]));
  expect(block).toMatchObject({
    kind: 'event', id: 'report-rep-msg-1-0',
    source: 'reports', title: '2 sessions', autorun: true,
  });
});

test('a single report carries no count in its title', () => {
  const [block] = projectStream(session([user('Report from a session of your project:', {
    _msg_id: 'rep-msg-2',
    custom: { source: 'report', batch: 'rep_def', count: 1 },
  })]));
  expect(block).toMatchObject({ kind: 'event', source: 'reports', title: 'Report from a session' });
});

test('a report retains its structured child sessions', () => {
  const [block] = projectStream(session([user('Report from a session of your project:', {
    custom: { source: 'report', count: 1, sessions: [{ id: 'child-1', title: 'Hello', status: 'done' }] },
  })]));
  expect(block.sessions).toEqual([{ id: 'child-1', title: 'Hello', status: 'done' }]);
});

// ── project owners: heartbeat ────────────────────────────────────────────────
// The owner's own clock woke it: the message arrived, the owner did not type it.
test('a heartbeat is projected as an event block', () => {
  const [block] = projectStream(session([user('Heartbeat. Nobody is talking to you;', {
    _msg_id: 'hb-msg-1',
    custom: { source: 'heartbeat', facts: 3 },
  })]));
  expect(block).toMatchObject({
    kind: 'event', id: 'heartbeat-hb-msg-1-0',
    source: 'heartbeat', title: '3 things', autorun: true,
  });
});

test('a heartbeat with one fact carries no count in its title', () => {
  const [block] = projectStream(session([user('Heartbeat.', {
    _msg_id: 'hb-msg-2',
    custom: { source: 'heartbeat', facts: 1 },
  })]));
  expect(block).toMatchObject({ kind: 'event', source: 'heartbeat', title: '' });
});

// ── restart: moa woke the session after a restart cut its turn ───────────────
test('a restart note is projected as an event block', () => {
  const [block] = projectStream(session([user('moa restarted at 21:20 UTC while you were working', {
    _msg_id: 'restart-msg-1',
    custom: { source: 'restart', boot: 'b1', crashed: false },
  })]));
  expect(block).toMatchObject({
    kind: 'event', id: 'restart-restart-msg-1-0',
    source: 'restart', title: 'Resumed after moa restarted', autorun: true,
  });
});

test('a restart note after a crash says so in its title', () => {
  const [block] = projectStream(session([user('moa stopped unexpectedly', {
    _msg_id: 'restart-msg-2',
    custom: { source: 'restart', crashed: true },
  })]));
  expect(block).toMatchObject({ kind: 'event', source: 'restart', title: 'Resumed after moa crashed' });
});

test('an event block keeps a stable id across a history prepend, so its body stays collapsed', () => {
  const first = projectStream(session([event('{}')]));
  const later = projectStream(session([user('earlier'), assistant('ok'), event('{}')]));
  expect(later.find((b) => b.kind === 'event').id).toBe(first[0].id);
});

// ── voice call ───────────────────────────────────────────────────────────────
// During a call the delegate can ask this session. The question arrives as a
// user-role message for the same reason an event does — and for the same
// reason must never be drawn as one: five days later a waypoint would read as
// the owner asking his own questions.
const voiceAsk = (question, callId = 'call-1', extra = {}) => user(
  `<voice_question>\n${question}\n</voice_question>\n\nA voice delegate is talking with the owner right now`,
  {
    custom: { source: 'voice_call', call_id: callId, question },
    ...extra,
  },
);

test('a voice question is its own block, never a waypoint, and shows what was asked and answered', () => {
  const blocks = projectStream(session([
    voiceAsk('What did we decide about the drawer?', 'call-1', { _msg_id: 'vq-1', timestamp: 1725357600 }),
    assistant('We decided to group sessions by project.'),
  ]));
  expect(blocks).toEqual([{
    kind: 'voice_call', id: 'voicecall-vq-1-0', callId: 'call-1', time: 1725357600000,
    // Both messages draw this block: the question and the answer it absorbed.
    msgFirst: 0, msgLast: 1,
    exchanges: [{
      id: 'voiceask-vq-1-0',
      question: 'What did we decide about the drawer?',
      answer: 'We decided to group sessions by project.',
      time: 1725357600000,
    }],
  }]);
});

test('every question of one call extends the same block', () => {
  const blocks = projectStream(session([
    voiceAsk('First?', 'call-1', { _msg_id: 'vq-1' }),
    assistant('Yes.'),
    voiceAsk('And second?', 'call-1', { _msg_id: 'vq-2' }),
    assistant('Also yes.'),
  ]));
  expect(blocks).toHaveLength(1);
  expect(blocks[0].id).toBe('voicecall-vq-1-0');
  expect(blocks[0].exchanges.map((x) => [x.question, x.answer])).toEqual([
    ['First?', 'Yes.'],
    ['And second?', 'Also yes.'],
  ]);
});

test('two different calls are two blocks, and a question with no call id never merges', () => {
  const twoCalls = projectStream(session([
    voiceAsk('From the first call', 'call-1', { _msg_id: 'vq-1' }),
    assistant('Answered.'),
    voiceAsk('From the second call', 'call-2', { _msg_id: 'vq-2' }),
  ]));
  expect(twoCalls.map((b) => [b.kind, b.callId])).toEqual([
    ['voice_call', 'call-1'], ['voice_call', 'call-2'],
  ]);
  const anonymous = projectStream(session([
    voiceAsk('One', '', { _msg_id: 'vq-3' }),
    voiceAsk('Two', '', { _msg_id: 'vq-4' }),
  ]));
  expect(anonymous).toHaveLength(2);
});

test('a question still being answered carries an empty answer instead of a phantom turn', () => {
  const blocks = projectStream(session([voiceAsk('Still thinking?', 'call-1', { _msg_id: 'vq-1' })]));
  expect(blocks.map((b) => b.kind)).toEqual(['voice_call']);
  expect(blocks[0].exchanges[0].answer).toBe('');
});

// Absorbing the answer must not swallow the work behind it: a session that ran
// tools to answer keeps the ledger it has always drawn.
test('tool activity during a voice answer still projects as a ledger', () => {
  const blocks = projectStream(session([
    voiceAsk('What is in the book?', 'call-1', { _msg_id: 'vq-1' }),
    tool('t1', 'book', { path: 'areas/voice.md' }),
    assistant('The book says the delegate may ask.'),
  ]));
  expect(blocks.map((b) => b.kind)).toEqual(['voice_call', 'document']);
  expect(blocks[0].exchanges[0].answer).toBe('The book says the delegate may ask.');
  expect(blocks[1].blocks.map((b) => b.type)).toEqual(['ledger']);
});

// The owner's own message after a call is his again: the call is closed by
// anything that is not the next question of the same call.
test('the owner typing after a call closes it, and his turn is a waypoint', () => {
  const blocks = projectStream(session([
    voiceAsk('During the call', 'call-1', { _msg_id: 'vq-1' }),
    assistant('Answered.'),
    user('and now I am typing'),
    assistant('Reply to you.'),
  ]));
  expect(blocks.map((b) => b.kind)).toEqual(['voice_call', 'waypoint', 'document']);
  expect(blocks[2].blocks[0].text).toBe('Reply to you.');
});

test('a voice question survives history normalization and keeps its block id across a prepend', () => {
  const [message] = normalizeHistory([{
    role: 'user', msg_id: 'vq-1', timestamp: 1725357600000,
    content: [{ type: 'text', text: '<voice_question>\nWhat did we decide?\n</voice_question>' }],
    custom: { source: 'voice_call', call_id: 'call-1', question: 'What did we decide?' },
  }]);
  expect(message.custom).toEqual({ source: 'voice_call', call_id: 'call-1', question: 'What did we decide?' });
  const first = projectStream(session([message]));
  const later = projectStream(session([user('earlier'), assistant('ok'), message]));
  expect(first[0]).toMatchObject({ kind: 'voice_call', callId: 'call-1' });
  expect(first[0].exchanges[0].question).toBe('What did we decide?');
  expect(later.find((b) => b.kind === 'voice_call').id).toBe(first[0].id);
});

// The answer is written FOR the question, so it belongs to it while it is
// being written too. Projecting the live tokens as an ordinary document made
// the owner read the answer as conversation prose and then watch it jump into
// the call block at message_end.
test('an answer still streaming renders inside the call block, not as a document', () => {
  const blocks = projectStream(session(
    [voiceAsk('What did we decide?', 'call-1', { _msg_id: 'vq-1' })],
    { streamingText: 'We decided to group' },
  ));
  expect(blocks.map((b) => b.kind)).toEqual(['voice_call']);
  expect(blocks[0].exchanges[0]).toMatchObject({
    question: 'What did we decide?', answer: 'We decided to group', streaming: true,
  });
});

// An exchange whose answer has not produced a token yet is being thought
// about, not left unanswered: the block must be able to tell those apart.
test('an answer that is still only being thought about is marked as on its way', () => {
  const [block] = projectStream(session(
    [voiceAsk('What did we decide?', 'call-1', { _msg_id: 'vq-1' })],
    { thinkingText: 'considering the book' },
  ));
  expect(block.kind).toBe('voice_call');
  expect(block.exchanges[0]).toMatchObject({ answer: '', streaming: true });
});

// The transition is the defect's visible half: when message_end lands, the
// same words must stay in the same block, under the same id, so nothing moves
// on the frame the stream ends.
test('settling a streamed answer moves nothing between blocks and keeps the block id', () => {
  const question = voiceAsk('What did we decide?', 'call-1', { _msg_id: 'vq-1' });
  const streaming = projectStream(session([question], { streamingText: 'We decided to group sessions.' }));
  const settled = projectStream(session([question, assistant('We decided to group sessions.')]));
  expect(settled.map((b) => b.kind)).toEqual(streaming.map((b) => b.kind));
  expect(settled[0].id).toBe(streaming[0].id);
  expect(settled[0].exchanges[0].answer).toBe(streaming[0].exchanges[0].answer);
  expect(settled[0].exchanges[0].id).toBe(streaming[0].exchanges[0].id);
  // Only the live marker goes away.
  expect(settled[0].exchanges[0].streaming).toBeUndefined();
});

// The call owns the model's live output, not the work behind it: a tool still
// running during an answer keeps the document it has always had.
test('a tool running during a voice answer still opens its live document', () => {
  const blocks = projectStream(session([
    voiceAsk('What is in the book?', 'call-1', { _msg_id: 'vq-1' }),
    tool('t1', 'book', { path: 'areas/voice.md' }, 'running', ''),
  ], { streamingText: 'Reading the book' }));
  expect(blocks.map((b) => b.kind)).toEqual(['voice_call', 'streaming']);
  // The words still belong to the exchange; only the activity is a document.
  expect(blocks[0].exchanges[0].answer).toBe('Reading the book');
  expect(blocks[1].blocks.map((b) => b.type)).toEqual(['ledger']);
});

// Everything that is not a voice answer must be untouched by the routing.
test('streaming with no pending voice exchange still projects as a live document', () => {
  const blocks = projectStream(session([user('do the thing')], { streamingText: 'On it' }));
  expect(blocks.map((b) => b.kind)).toEqual(['waypoint', 'streaming']);
  expect(blocks[1].blocks).toEqual([
    expect.objectContaining({ type: 'prose', text: 'On it', caret: true }),
  ]);
  expect(blocks[1].textLive).toBe(true);
});

// A call the owner has already moved on from does not capture the answer to
// what he typed next.
test('a closed call does not absorb the streaming answer to the owner s own message', () => {
  const blocks = projectStream(session([
    voiceAsk('During the call', 'call-1', { _msg_id: 'vq-1' }),
    assistant('Answered.'),
    user('and now I am typing'),
  ], { streamingText: 'Replying to you' }));
  expect(blocks.map((b) => b.kind)).toEqual(['voice_call', 'waypoint', 'streaming']);
  expect(blocks[0].exchanges[0].answer).toBe('Answered.');
  expect(blocks[2].blocks[0].text).toBe('Replying to you');
});

// ── Subagent identity label (one rule across every surface) ─────────────────
// A skill's task begins with a blank line before its `# Heading`, so the old
// "first literal line" rule produced '' and every surface fell back to the raw
// model id. The generated title wins; the heading is the fallback, not the model.
const SKILL_TASK = '\n# Delivery review\n\nVerify the promised work.';

test('a generated title labels the live inline row, the dock chip and the done card', () => {
  const live = session([], {
    subagents: {
      j1: {
        jobId: 'j1', task: SKILL_TASK, title: 'Review Promised Delivery Work',
        model: 'openai/gpt-6-astra', status: 'running', async: false, messages: [],
      },
    },
  });
  const inline = projectStream(live).flatMap(b => (b.blocks || []).flatMap(i => i.agents || []));
  expect(inline).toEqual([expect.objectContaining({ id: 'j1', name: 'Review Promised Delivery Work' })]);

  const async = session([], {
    subagents: { j1: { ...live.subagents.j1, async: true } },
  });
  expect(liveTrayAgents(async)).toEqual([
    expect.objectContaining({ id: 'j1', name: 'Review Promised Delivery Work' }),
  ]);

  const done = session([
    tool('subagent-j1', 'subagent', { task: SKILL_TASK }, 'done', 'Looks good'),
  ], {
    subagents: { j1: { ...live.subagents.j1, status: 'completed' } },
  });
  const doneAgents = projectStream(done).flatMap(b => (b.blocks || []).flatMap(i => i.agents || []));
  expect(doneAgents).toEqual([expect.objectContaining({ id: 'j1', name: 'Review Promised Delivery Work' })]);
});

test('a task starting with a blank line falls back to its heading, never to the model id', () => {
  const s = session([], {
    subagents: {
      j1: { jobId: 'j1', task: SKILL_TASK, model: 'openai/gpt-6-astra', status: 'running', async: true, messages: [] },
    },
  });
  expect(liveTrayAgents(s)[0].name).toBe('Delivery review');
});

test('a subagent with neither title nor task still degrades to the model, then the job id', () => {
  const withModel = session([], {
    subagents: { j1: { jobId: 'j1', task: '', model: 'openai/gpt-6-astra', status: 'running', async: true, messages: [] } },
  });
  expect(liveTrayAgents(withModel)[0].name).toBe('gpt-6-astra');
  const bare = session([], {
    subagents: { j1: { jobId: 'j1', task: '', model: '', status: 'running', async: true, messages: [] } },
  });
  expect(liveTrayAgents(bare)[0].name).toBe('j1');
});

test('titling a subagent does not move it between the dock and the inline delegation', () => {
  const s = session([], {
    subagents: {
      sync1: { jobId: 'sync1', task: SKILL_TASK, title: 'Review Promised Delivery Work', status: 'running', async: false, messages: [] },
      async1: { jobId: 'async1', task: 'Map the code', title: 'Map The Code', status: 'running', async: true, messages: [] },
    },
  });
  const inline = projectStream(s).flatMap(b => (b.blocks || []).flatMap(i => i.agents || []));
  expect(inline.map(a => a.id)).toEqual(['sync1']);
  expect(liveTrayAgents(s).map(a => a.id)).toEqual(['async1']);
});

test('a terminated card with an empty args falls back to the entry model before the job id', () => {
  const s = session([
    tool('subagent-j1', 'subagent', {}, 'done', 'Looks good'),
  ], {
    subagents: {
      j1: { jobId: 'j1', task: '', model: 'openai/gpt-6-astra', status: 'completed', async: false, messages: [] },
    },
  });
  const agents = projectStream(s).flatMap(b => (b.blocks || []).flatMap(i => i.agents || []));
  expect(agents).toEqual([expect.objectContaining({ id: 'j1', name: 'gpt-6-astra' })]);
});

test('a terminated card with an empty args still uses the task the entry remembers', () => {
  const s = session([
    tool('subagent-j1', 'subagent', {}, 'done', 'Looks good'),
  ], {
    subagents: {
      j1: { jobId: 'j1', task: SKILL_TASK, model: 'openai/gpt-6-astra', status: 'completed', async: false, messages: [] },
    },
  });
  const agents = projectStream(s).flatMap(b => (b.blocks || []).flatMap(i => i.agents || []));
  expect(agents).toEqual([expect.objectContaining({ id: 'j1', name: 'Delivery review' })]);
});

// ── the owner's tools: book writes and messages to sessions ──────────────────
//
// Both used to be one cryptic ledger row: "wrote areas/x.md" said nothing
// about what was written, and "Sent to 66f1c2… ()" named neither the session
// nor the message. Each mapping is pinned here.

const docBlocks = (s) => projectStream(s).flatMap(b => b.blocks || []);

test('a book write carries its content like a file write', () => {
  const s = session([
    tool('b1', 'book', { action: 'write', path: 'areas/erp/albaranes.md', content: '# Albaranes\n\nUno por pedido.' },
      'done', 'Wrote areas/erp/albaranes.md in the book.'),
  ]);
  const [ledger] = docBlocks(s);
  expect(ledger.type).toBe('ledger');
  const [row] = ledger.rows;
  expect(row.arg.text).toBe('areas/erp/albaranes.md');
  expect(row.inputLine).toBe('areas/erp/albaranes.md');
  expect(row.body).toBe('# Albaranes\n\nUno por pedido.');
  expect(row.detailKind).toBe('edit');
  expect(row.argTail).toBe(true);
});

test('a book append emits an insertion diff sibling for its row', () => {
  const s = session([
    tool('b1', 'book', { action: 'append', path: 'decisiones.md', content: 'Se decide X.' },
      'done', 'Appended decisiones.md in the book.'),
  ]);
  const blocks = docBlocks(s);
  expect(blocks.map(b => b.type)).toEqual(['ledger', 'diff']);
  expect(blocks[0].rows[0].detailKind).toBe('edit');
  expect(blocks[1].filename).toBe('decisiones.md');
  expect(parseUnifiedDiff(blocks[1].diffText)).toEqual([
    { newNo: 1, type: 'add', text: 'Se decide X.' },
  ]);
});

test('a book read keeps its compact result row', () => {
  const s = session([
    tool('b1', 'book', { action: 'read', path: 'PROJECT.md' }, 'done', '# Proyecto\nÍndice'),
  ]);
  const [ledger] = docBlocks(s);
  expect(ledger.rows[0].arg.text).toBe('PROJECT.md');
  expect(ledger.rows[0].body).toBe('# Proyecto\nÍndice');
  expect(ledger.rows[0].detailKind).toBeUndefined();
});

test('a book search names what was looked for, not the action', () => {
  const s = session([
    tool('b1', 'book', { action: 'search', query: 'albaranes' }, 'done', '1 file'),
  ]);
  expect(docBlocks(s)[0].rows[0].arg.text).toBe('albaranes');
});

test('sessions.send becomes a message block naming the target and the text', () => {
  const s = session([
    tool('s1', 'sessions', { action: 'send', session_id: 'abc123def456', text: 'gracias' },
      'done', 'Sent to abc123def456 (m-9).'),
  ]);
  const blocks = docBlocks(s);
  expect(blocks).toEqual([expect.objectContaining({
    type: 'session_message', action: 'send', sessionId: 'abc123def456', text: 'gracias',
  })]);
});

test('a steered send says the session reads it at its next step', () => {
  const s = session([
    tool('s1', 'sessions', { action: 'send', session_id: 'abc', text: 'para' },
      'done', 'Queued for abc (it is working; it will read this at its next step).'),
  ]);
  expect(docBlocks(s)[0].note).toBe('Queued');
});

test('sessions.new takes the created session id from its result', () => {
  const s = session([
    tool('s1', 'sessions', { action: 'new', text: 'Saluda', cwd: '/repo/api', model: 'sol', thinking: 'high' },
      'done', 'Started session new789 in /repo/api.'),
  ]);
  expect(docBlocks(s)).toEqual([expect.objectContaining({
    type: 'session_message', action: 'new', sessionId: 'new789', text: 'Saluda',
    cwd: '/repo/api', model: 'sol', thinking: 'high',
  })]);
});

test('sessions.answer carries the answers it gave and the question id', () => {
  const s = session([
    tool('s1', 'sessions', { action: 'answer', session_id: 'abc', ask_id: 'ask-7', answers: ['Sí', 'La segunda'] },
      'done', 'Answered ask-7 in session abc.'),
  ]);
  expect(docBlocks(s)).toEqual([expect.objectContaining({
    type: 'session_message', action: 'answer', sessionId: 'abc', askId: 'ask-7', answers: ['Sí', 'La segunda'],
  })]);
});

test('sessions.list and read stay ledger rows', () => {
  const s = session([
    tool('s1', 'sessions', { action: 'list' }, 'done', '2 sessions'),
    tool('s2', 'sessions', { action: 'read', session_id: 'abc' }, 'done', 'abc — Fix\n\nuser: hola'),
  ]);
  const blocks = docBlocks(s);
  expect(blocks.map(b => b.type)).toEqual(['ledger']);
  expect(blocks[0].rows).toHaveLength(2);
});

test('a failed send keeps its ledger row so the reason is readable', () => {
  const s = session([
    tool('s1', 'sessions', { action: 'send', session_id: 'abc', text: 'hola' },
      'error', 'cannot send to abc: session not found'),
  ]);
  const blocks = docBlocks(s);
  expect(blocks.map(b => b.type)).toEqual(['ledger']);
  expect(blocks[0].rows[0].echo).toBe('cannot send to abc: session not found');
});

test('a message block closes the ledger around it', () => {
  const s = session([
    tool('b1', 'book', { action: 'read', path: 'PROJECT.md' }, 'done', 'index'),
    tool('s1', 'sessions', { action: 'send', session_id: 'abc', text: 'sigue' }, 'done', 'Sent to abc (m-1).'),
    tool('b2', 'book', { action: 'read', path: 'areas/x.md' }, 'done', 'x'),
  ]);
  expect(docBlocks(s).map(b => b.type)).toEqual(['ledger', 'session_message', 'ledger']);
});

// The age on the collapsed line is the only metadata always on screen. It was
// printed from Unix seconds fed to a millisecond clock, so every call block
// claimed to be about fifty-seven years old.
test('a voice call block carries a timestamp the relative clock can read', () => {
  const seconds = Math.floor(Date.now() / 1000) - 120;
  const blocks = projectStream(session([
    voiceAsk('What did we decide?', 'c1', { _msg_id: 'vq-9', timestamp: seconds }),
  ]));
  const call = blocks.find((b) => b.kind === 'voice_call');
  expect(call.time).toBe(seconds * 1000);
  expect(Math.abs(Date.now() - call.time) < 10 * 60 * 1000).toBe(true);
});

test('a delivered scheduled prompt is an event mark with its due and delivery times, not a waypoint', () => {
  const [block] = projectStream(session([user('deploy the thing\nnow', {
    _msg_id: 'sch-1',
    custom: { source: 'schedule', schedule_id: 's1', scheduled_for: '2026-09-30T01:00:00Z', delivered_at: '2026-09-30T07:12:00Z' },
  })]));
  expect(block).toMatchObject({
    kind: 'event', source: 'scheduled', title: 'deploy the thing', body: 'deploy the thing\nnow',
    scheduledFor: '2026-09-30T01:00:00Z', deliveredAt: '2026-09-30T07:12:00Z',
  });
});

test('a finished history row opens what it retrieved, not the raw text, and reports what it found', () => {
  const result = '2 matches for "canary", oldest first.\n[#1 id=a user] the canary port is 7413\n[#3 id=c assistant] noted the canary\n';
  const row = projectStream(session([
    tool('h-1', 'history', { action: 'search', query: 'canary' }, 'done', result),
  ]))[0].blocks[0].rows[0];
  expect(row.history).toEqual({ action: 'search', result });
  expect(row.body).toBeUndefined();
  expect(row.out).toBe('2 matches');
});

test('a message that follows a tool is flagged midTurn: its parent is not a complete answer', () => {
  const blocks = projectStream(session([
    user('first'), assistant('done'), user('go'), tool('t1', 'bash', { command: 'ls' }), user('actually, stop'),
  ]));
  const waypoints = blocks.filter((block) => block.kind === 'waypoint');
  expect(waypoints.map((block) => block.midTurn === true)).toEqual([false, false, true]);
});

test('consecutive steers after a tool are all midTurn', () => {
  const blocks = projectStream(session([
    user('first'), assistant('done'), user('go'), tool('t1', 'bash', { command: 'ls' }), user('steer one'), user('steer two'),
  ]));
  const waypoints = blocks.filter((block) => block.kind === 'waypoint');
  expect(waypoints.map((block) => block.midTurn === true)).toEqual([false, false, true, true]);
});

test('consecutive messages after a complete answer are not midTurn', () => {
  const blocks = projectStream(session([user('first'), assistant('done'), user('rejected'), user('next')]));
  expect(blocks.filter((block) => block.kind === 'waypoint').map((block) => block.midTurn === true)).toEqual([false, false, false]);
});

test('a message to another agent shows its destination and first lines on the row', () => {
  const message = 'La re-review de **PR #12** falla.\n\nRevisa `pkg/a.go`.';
  const [doc] = projectStream(session([tool('t1', 'subagent_steer', { job_id: '7d7f6348abcd', message }, 'done', 'Message queued')]));
  const ledger = doc.blocks.find((b) => b.type === 'ledger');
  const row = ledger.rows[0];
  expect(row.arg.text).toBe('→ 7d7f6348 · La re-review de PR #12 falla. Revisa pkg/a.go.');
  expect(row.message).toEqual({ target: '7d7f6348', text: message, result: 'Message queued' });
  expect(row.echo).toBeUndefined();
});

test('a resumed subagent card keeps the message it was resumed with', () => {
  const card = tool('subagent-abcd1234', 'subagent', { task: 'Sigue con el punto 2', resume: '7d7f6348abcd' }, 'done', 'Listo.');
  const [doc] = projectStream(session([card]));
  const agent = doc.blocks.find((b) => b.type === 'delegation').agents[0];
  expect(agent.message).toEqual({ target: '7d7f6348', text: 'Sigue con el punto 2' });
  expect(agent.sentPreview).toBe(true);
});

const FULL_TASK = 'Sigue con el punto 2. ' + 'detalle largo '.repeat(120);

test('a live sync subagent shows the full task from the original call, from launch', () => {
  const call = tool('toolu_9', 'subagent', { task: FULL_TASK, resume: '7d7f6348abcd' }, 'running', '');
  const [doc] = projectStream(session([call], { subagents: {
    j9: { jobId: 'j9', originToolCallId: 'toolu_9', task: FULL_TASK.slice(0, 1024), status: 'running', async: false, messages: [] },
  } }));
  const agent = doc.blocks.find((b) => b.type === 'delegation').agents[0];
  expect(agent.state).toBe('running');
  expect(agent.message).toEqual({ target: '7d7f6348', text: FULL_TASK });
  expect(agent.sentPreview).toBe(true);
});

test('a completion card shows the original call, not its truncated args', () => {
  const call = tool('toolu_8', 'subagent', { task: FULL_TASK, resume: '7d7f6348abcd', async: true }, 'done', 'Started job j8', { subagentJobId: 'j8' });
  const card = tool('subagent-j8', 'subagent', { task: FULL_TASK.slice(0, 1024) }, 'done', 'Listo', { subagentJobId: 'j8' });
  const [doc] = projectStream(session([call, card]));
  const agent = doc.blocks.find((b) => b.type === 'delegation').agents[0];
  expect(agent.message).toEqual({ target: '7d7f6348', text: FULL_TASK });
});

test('the dock chip of a live async subagent carries what it was told', () => {
  const call = tool('toolu_7', 'subagent', { task: 'Revisa ws.go\n\nSolo lectura.', async: true }, 'done', 'Started job j7');
  const chips = liveTrayAgents(session([call], { id: 's1', subagents: {
    j7: { jobId: 'j7', originToolCallId: 'toolu_7', task: 'Revisa ws.go', status: 'running', async: true, messages: [] },
  } }), {}, []);
  expect(chips.find((c) => c.kind === 'subagent').task).toBe('Revisa ws.go Solo lectura.');
});

test('a finished sessions message keeps its result for the card', () => {
  const [doc] = projectStream(session([tool('s1', 'sessions', { action: 'send', session_id: 'abcdef123456', text: 'hola' }, 'done', 'Queued for abcdef12 (it is working; it will read this at its next step).')]));
  const block = doc.blocks.find((b) => b.type === 'session_message');
  expect(block.result).toBe('Queued for abcdef12 (it is working; it will read this at its next step).');
});

test('a finished apply_patch row carries the recorded per-file diffs instead of a text body', () => {
  const patchFiles = [
    { path: 'a.go', op: 'M', add: 1, del: 1, diff: '@@ -1 +1 @@\n   1 -x\n   1 +y' },
    { path: 'b.go', op: 'D', add: 0, del: 0 },
  ];
  const rows = projectStream(session([
    tool('p1', 'apply_patch', { patch: '' }, 'done', 'M a.go\nD b.go', { patchFiles }),
    tool('p2', 'apply_patch', {}, 'error', 'hunk 1: nope', { patchFiles }),
    tool('p3', 'apply_patch', {}, 'done', 'M a.go\nD b.go'),
  ]))[0].blocks.find(b => b.type === 'ledger').rows;
  expect(rows[0].patchFiles).toBe(patchFiles);
  expect(rows[0].body).toBeUndefined();
  expect(rows[0].arg.text).toBe('2 files');
  expect(rows[0].out).toBe('+1 −1');
  expect(rows[1].patchFiles).toBeUndefined();
  // A result recorded before diffs existed keeps today's text body.
  expect(rows[2].patchFiles).toBeUndefined();
  expect(rows[2].body).toBe('M a.go\nD b.go');
});

test('a turn\'s final response is quoted by the message that holds it, not the one that opened the turn', () => {
  const msgs = [
    user('why?', { msg_id: 'u1' }),
    { ...assistant('Looking.'), msg_id: 'a0' },
    tool('t1', 'read', { path: 'x' }),
    { ...assistant('Found it.'), msg_id: 'a1' },
  ];
  const doc = projectStream(session(msgs)).find((b) => b.kind === 'document');
  expect(turnFinalResponse(doc.blocks)).toBe('Found it.');
  expect(turnFinalMessageId(doc.blocks)).toBe('a1');
  expect(turnFinalMessageId([])).toBe('');
});

test('each block names the range of messages it draws', () => {
  const blocks = projectStream(session([
    user('first'),
    assistant('one'),
    { _type: 'tool_start', tool_call_id: 't1', tool_name: 'read', args: { path: 'a' }, status: 'done', _msg_id: 'a2' },
    assistant('two'),
    user('second'),
    assistant('three'),
  ]));
  expect(blocks.map((b) => [b.kind, b.msgFirst, b.msgLast])).toEqual([
    ['waypoint', 0, 0], ['document', 1, 3], ['waypoint', 4, 4], ['document', 5, 5],
  ]);
});
