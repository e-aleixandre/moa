// Exercise the conversation, not just the row model: a caught render failure
// is as much a regression here as an exception escaping projectStream.
import { afterEach, beforeEach, expect, test } from 'bun:test';
import { readFileSync } from 'node:fs';
import DOMPurify from 'dompurify';
import { render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../../testing/mini-dom.js';
import { store, setState } from '../../data/store.js';
import { projectStream } from '../../data/stream-model.js';
import { subagentView } from '../../data/subagent-view-model.js';
import { MOA_MCP_TOOLS } from '../../data/util/mirror-mcp.js';
import * as ws from '../../data/ws-handlers.js';
import { Stream } from './Stream.jsx';

const path = 'main.go';
const edit = { oldText: 'old', newText: 'new' };
const job = { job_id: 'j1' };
const agent = { title: 'Read main.go' };
const tools = {
  read: { path },
  write: { path, content: 'package main' },
  edit: { path, ...edit },
  multiedit: { path, edits: [edit] },
  apply_patch: { patch: '*** Begin Patch\n*** Add File: main.go\n+package main\n*** End Patch' },
  ls: { path: '.' },
  grep: { pattern: 'main' },
  find: { pattern: '*.go' },
  bash: { command: 'go version' },
  bash_status: job,
  bash_wait: job,
  bash_cancel: job,
  run_with_secret: { command: 'sudo -v', fields: [{ label: 'Password' }] },
  browser_fill_secret: { fields: [{ target: 'Password', element: 'e1', label: 'Password' }] },
  web_search: { query: 'Go' },
  fetch_content: { url: 'https://example.org' },
  memory: { action: 'list' },
  history: { action: 'search', query: 'main' },
  tasks: { action: 'list' },
  verify: {},
  load_skill: { name: 'review' },
  moa_docs: { path: 'tools.md' },
  ask_user: { questions: [{ question: 'Continue?' }] },
  send_file: { path },
  subagent: { task: 'Review main.go' },
  subagent_status: job,
  subagent_wait: job,
  subagent_cancel: job,
  subagent_steer: { ...job, text: 'Check the tests' },
  book: { action: 'read', path: 'PROJECT.md' },
  sessions: { action: 'list' },
  read_session: { session_id: 'other' },
  recall: { query: 'main' },
  dreaming_undo: {},
  notify: { action: 'list' },
  request_call: { reason: 'Discuss review', written_fallback: 'Continue?' },
  converse: { to: 'Review', text: 'Ready' },
  react: { emoji: '👍' },
  checkpoint: {},
  prune: { action: 'outline' },
  report_friction: {},
  tool_search: { query: 'weather' },
  mcp__weather__forecast: { city: 'Oslo' },
  unknown_extension: { value: 1 },
  antigravity: agent,
  antigravity_approval: agent,
  acp: agent,
  acp_approval: agent,
};

// internal/docsdrift.TestToolsDocumented checks these tables against the Go registry.
test('every documented builtin and every moa MCP tool has a conversation fixture', () => {
  const docs = readFileSync(new URL('../../../../../../docs/tools.md', import.meta.url), 'utf8');
  const section = docs.split('## Built-in tools')[1].split('\n## ')[0];
  const names = [...section.matchAll(/^\|\s*`([^`]+)`/gm)].map(m => m[1]);
  expect(names).toContain('bash');
  expect(names).toContain('browser_fill_secret');
  expect([...names, ...MOA_MCP_TOOLS].filter(name => !Object.hasOwn(tools, name))).toEqual([]);
});

const id = 's1';
const session = () => store.get().sessions[id];
const text = text => ({ type: 'text', text });
const user = { role: 'user', msg_id: 'u', content: [text('Check the project')] };
const intro = 'I will check.';
const answer = 'Here is my report.';
const conversation = (...calls) => [user, { role: 'assistant', msg_id: 'a', content: [text(intro), ...calls] }];
const results = {
  run_with_secret: '1 password prompt answered.',
  browser_fill_secret: 'Filled Password on https://example.org.',
  send_file: JSON.stringify({ name: path, size: 12, mime: 'text/plain', url: '/api/sessions/s1/files/f1' }),
};
const labels = { antigravity: 'Gemini', antigravity_approval: 'Gemini', acp: 'Agent', acp_approval: 'Agent' };
const states = {
  generating: 'running', running: 'running', done: 'completed', error: 'failed', rejected: 'rejected', unknown: 'status unavailable',
};
const terminal = ['done', 'error', 'rejected'];

let root, restore, before;
beforeEach(() => {
  restore = installMiniDom();
  root = document.createElement('div');
  before = {
    sessions: store.get().sessions, window: globalThis.window,
    raf: globalThis.requestAnimationFrame, sanitize: DOMPurify.sanitize,
  };
  globalThis.window = Object.assign(new EventTarget(), { setTimeout, clearTimeout });
  globalThis.requestAnimationFrame = fn => fn();
  DOMPurify.sanitize = html => html;
  setState({ sessions: { [id]: { id, state: 'running', messages: [], subagents: {} } } });
});
afterEach(() => {
  act(() => render(null, root));
  setState({ sessions: before.sessions });
  DOMPurify.sanitize = before.sanitize;
  globalThis.window = before.window;
  globalThis.requestAnimationFrame = before.raf;
  restore();
});

function draw(props = { session: session() }) {
  act(() => render(<Stream {...props} />, root));
  // mini-dom only understands class selectors; walk for [data-chat-fallback].
  expect(root.all(n => n.hasAttribute('data-chat-fallback'))).toHaveLength(0);
  expect(root.byClass('wp-md')[0].innerHTML).toContain('Check the project');
  const prose = root.byClass('zl-turn').flatMap(turn => turn.byClass('zl-prose')).map(n => n.innerHTML).join('');
  expect(prose).toContain(intro);
  return prose;
}

function check(name, status) {
  expect(session().messages.find(m => m.tool_call_id === 't1')).toMatchObject({ tool_name: name, status });
  const prose = draw();
  if (terminal.includes(status)) expect(prose).toContain(answer);

  // Some calls have a dedicated card, or intentionally don't get a ledger row.
  if (name === 'subagent' && status !== 'unknown') return expect(root.byClass('dlg-outcome-card')).toHaveLength(1);
  if (name === 'converse' && status === 'done') return expect(root.byClass('zl-note')).toHaveLength(1);
  if (name === 'send_file' && status === 'done') return expect(root.byClass('zl-art')).toHaveLength(1);
  const rows = root.byClass('zl-lg-row');
  if (name === 'subagent_wait' || (name === 'react' && !['error', 'rejected'].includes(status))) {
    return expect(rows).toHaveLength(0);
  }
  expect(rows).toHaveLength(1);
  expect(rows[0].byClass('sr-only')[0].textContent).toBe(states[status]);
  const label = rows[0].byClass('zl-lg-tool')[0].textContent;
  if (labels[name] && status !== 'unknown') {
    expect(label).toBe(labels[name]);
    expect(rows[0].textContent).toContain(agent.title);
  }
  if (name === 'run_with_secret' && status === 'done') expect(label).toBe('Password used');
  if (name === 'browser_fill_secret' && status === 'done') expect(label).toBe('Signed in');
}

for (const [tool_name, args] of Object.entries(tools)) {
  const call = { tool_name, tool_call_id: 't1' };
  for (const status of Object.keys(states)) {
    const running = status === 'generating' || status === 'running';
    const ended = terminal.includes(status);
    const result = status === 'done' ? results[tool_name] || 'ok' : 'Permission denied';
    const is_error = status !== 'done';
    const rejected = status === 'rejected';

    if (status !== 'unknown') test(`${tool_name} ${status} live`, () => {
      ws.handleWsUserMessage(id, user);
      ws.handleWsMessageStart(id);
      ws.handleWsTextDelta(id, intro);
      ws.handleWsToolCallStart(id, call);
      ws.handleWsToolCallDelta(id, { ...call, args });
      if (status !== 'generating') {
        ws.handleWsMessageEnd(id, intro, 'a');
        ws.handleWsToolStart(id, { ...call, args });
        if (tool_name === 'bash') ws.handleWsToolUpdate(id, { ...call, delta: 'go version go1.26' });
      }
      if (ended) {
        ws.handleWsToolEnd(id, { ...call, result, is_error, rejected });
        ws.handleWsMessageEnd(id, answer, 'b');
      }
      check(tool_name, status);
      if (tool_name === 'bash' && status === 'running') expect(root.textContent).toContain('go1.26');
    });

    test(`${tool_name} ${status} from history`, () => {
      const messages = conversation({ type: 'tool_call', ...call, arguments: args });
      if (ended) messages.push(
        { role: 'tool_result', msg_id: 'r', ...call, is_error, custom: { rejected }, content: [text(result)] },
        { role: 'assistant', msg_id: 'b', content: [text(answer)] },
      );
      // Only the init registry can tell a call still in flight from one missing its result.
      ws.handleWsInit(id, {
        messages, state: running ? 'running' : 'idle', live_tools: running ? [{ ...call, args, status }] : [],
      });
      check(tool_name, status);
    });
  }
}

const child = { ...job, title: 'Reviewer', task: tools.subagent.task, async: false };
for (const [status, preview] of Object.entries({ completed: 'Reviewed', failed: 'Stopped', cancelled: 'Cancelled' })) {
  test(`subagent running → ${status}, live and restored`, () => {
    ws.handleWsUserMessage(id, user);
    ws.handleWsMessageEnd(id, intro, 'a');
    ws.handleWsSubagentStart(id, child);
    draw();
    expect(root.byClass('outcome-name')[0].textContent).toBe(child.title);
    const outcome = { ...child, status, result: 'Reviewed', error: 'Stopped' };
    ws.handleWsSubagentEnd(id, outcome);
    draw();
    expect(root.byClass('outcome-preview')[0].textContent).toContain(preview);
    ws.handleWsInit(id, { messages: conversation(), subagent_outcomes: [outcome] });
    draw();
    expect(root.byClass('outcome-name')[0].textContent).toBe(child.title);
    expect(root.byClass('outcome-preview')[0].textContent).toContain(preview);
  });
}

test('a child running a moa password tool through Gemini MCP, live and on reconnect', () => {
  const call = { tool_name: 'antigravity', tool_call_id: 'c1' };
  const args = { title: 'Run mcp_moa_run_with_secret', input: tools.run_with_secret };
  const emit = (type, data) => ws.handleWsSubagentEvent(id, { ...job, event: { type, data } });
  const childLabel = () => {
    const view = subagentView(session(), job.job_id);
    draw({ session: { id, messages: [] }, blocks: view.blocks, quotable: false });
    return root.byClass('zl-lg-tool')[0].textContent;
  };
  ws.handleWsSubagentStart(id, child);
  emit('user_message', user);
  emit('message_end', { text: intro, msg_id: 'a' });
  emit('tool_start', { ...call, args });
  expect(childLabel()).toBe('Using a password');
  ws.handleWsInit(id, {
    subagents: [{ ...child, messages: conversation({ type: 'tool_call', ...call, arguments: args }) }],
    pending_secret_requests: [{ id: 'secret', requester: 'subagent · j1', kind: 'command', toolCallId: 'c1' }],
  });
  expect(childLabel()).toBe('Password needed');
  emit('tool_end', { ...call, result: results.run_with_secret });
  expect(childLabel()).toBe('Password used');
});

test('a repeated live provider id does not carry over a projection failure', () => {
  globalThis.__MOA_TEST_CHAT_ERRORS__ = true;
  try {
    const call = { tool_name: 'bash', tool_call_id: 'call_0' };
    const row = () => projectStream(session())[0].blocks[0].rows[0];
    ws.handleWsToolStart(id, { ...call, args: { get command() { throw new Error('bad'); } } });
    expect(row().failed).toBe(true);
    ws.handleWsToolEnd(id, { ...call, result: 'done' });
    ws.handleWsToolStart(id, { ...call, args: { command: 'pwd' } });
    expect(row().command).toBe('pwd');
  } finally {
    delete globalThis.__MOA_TEST_CHAT_ERRORS__;
  }
});
