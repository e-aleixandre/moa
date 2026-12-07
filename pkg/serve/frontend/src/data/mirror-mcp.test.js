// mirror-mcp.test.js — run with `bun test`
//
// Antigravity runs moa's tools through the `moa` MCP server; the history keeps
// them as generic `antigravity` mirror calls ("Run mcp_moa_<tool>"). The UI
// projection must show them as the native tools, live and after a reload.
import { test, expect } from 'bun:test';
import { projectStream } from './stream-model.js';
import { normalizeHistory } from './ws/history.js';
import { MOA_MCP_TOOLS, unwrapMoaMcpRow, moaMcpCall } from './util/mirror-mcp.js';
import { extractSessionMilestones } from '../components/CommandPalette/command-palette-model.js';
import { activityAction } from './util/activity.js';
import { streamEvents } from '../components/LivePreview/stream.js';
import { toolPath } from './util/format.js';

const mirror = (id, tool, input, status = 'done', result = 'ok') => ({
  _type: 'tool_start', tool_call_id: id, tool_name: 'antigravity',
  args: { title: `Run mcp_moa_${tool}`, kind: 'other', input: { ...input, toolSummary: 'agy summary' } },
  status, result,
});
const ledgerRows = (messages) => {
  const blocks = projectStream({ messages });
  return blocks.flatMap((b) => (b.blocks || []).filter((c) => c.type === 'ledger').flatMap((c) => c.rows));
};

const SEND = 'Sent "r.pdf" (1.0 KB) to the user.\n{"file_id":"f1","name":"r.pdf","size":1024,"mime":"application/pdf","url":"/api/sessions/s1/files/f1","title":"Report"}';

test('the unwrap covers exactly the 16 tools the MCP server allows', () => {
  expect([...MOA_MCP_TOOLS].sort()).toEqual([
    'ask_user', 'book', 'dreaming_undo', 'history', 'load_skill', 'memory', 'moa_docs', 'notify',
    'read_session', 'recall', 'request_call', 'run_with_secret', 'send_file', 'sessions', 'tasks', 'verify',
  ]);
});

test('every moa MCP mirror call becomes the native tool with its real arguments', () => {
  for (const tool of MOA_MCP_TOOLS) {
    const row = unwrapMoaMcpRow(mirror('c', tool, { action: 'x', path: 'p' }));
    expect(row.tool_name).toBe(tool);
    expect(row.args).toEqual({ action: 'x', path: 'p' });
  }
});

test('agy-native calls, other servers and unknown moa tools are left alone', () => {
  const native = { _type: 'tool_start', tool_name: 'antigravity', args: { title: 'ls -la', kind: 'execute', input: { CommandLine: 'ls -la' } } };
  expect(unwrapMoaMcpRow(native)).toBe(native);
  const other = { _type: 'tool_start', tool_name: 'antigravity', args: { title: 'Run mcp_linear_create_issue', input: {} } };
  expect(unwrapMoaMcpRow(other)).toBe(other);
  const unknown = { _type: 'tool_start', tool_name: 'antigravity', args: { title: 'Run mcp_moa_rm_rf', input: {} } };
  expect(unwrapMoaMcpRow(unknown)).toBe(unknown);
  const nativeMoa = { _type: 'tool_start', tool_name: 'bash', args: { title: 'Run mcp_moa_verify' } };
  expect(unwrapMoaMcpRow(nativeMoa)).toBe(nativeMoa);
  // Args still streaming (no title yet): stays a generic mirror row.
  const early = { _type: 'tool_start', tool_name: 'antigravity', args: {} };
  expect(moaMcpCall(early)).toBeNull();
});

test('args that arrive as a JSON string are parsed', () => {
  const row = { _type: 'tool_start', tool_name: 'antigravity', args: JSON.stringify({ title: 'Run mcp_moa_book', input: { action: 'read', path: 'a.md' } }) };
  expect(unwrapMoaMcpRow(row).args).toEqual({ action: 'read', path: 'a.md' });
});

test('mcp_moa_send_file renders the file card, live', () => {
  const blocks = projectStream({ messages: [mirror('f', 'send_file', { path: '/tmp/r.pdf' }, 'done', SEND)] });
  const file = blocks.flatMap((b) => b.blocks || []).find((c) => c.type === 'file');
  expect(file.file).toMatchObject({ name: 'r.pdf', size: 1024, url: '/api/sessions/s1/files/f1', title: 'Report' });
  // A delivered file is the card, never a ledger row.
  expect(ledgerRows([mirror('f', 'send_file', { path: '/tmp/r.pdf' }, 'done', SEND)]).some((r) => r.tool === 'send_file')).toBe(false);
});

test('mcp_moa_send_file renders the file card after a reload of the saved history', () => {
  const raw = [
    { role: 'user', content: [{ type: 'text', text: 'send it' }], msg_id: 'u1' },
    { role: 'assistant', msg_id: 'a1', content: [{
      type: 'tool_call', tool_call_id: 'tc1', tool_name: 'antigravity',
      arguments: { title: 'Run mcp_moa_send_file', kind: 'other', input: { path: '/tmp/r.pdf', toolSummary: 's' } },
    }] },
    { role: 'tool_result', tool_call_id: 'tc1', tool_name: 'antigravity', content: [{ type: 'text', text: SEND }] },
  ];
  const messages = normalizeHistory(raw);
  const blocks = projectStream({ messages });
  expect(blocks.flatMap((b) => b.blocks || []).some((c) => c.type === 'file' && c.file.name === 'r.pdf')).toBe(true);
});

test('the card also survives a footer after the JSON line', () => {
  const blocks = projectStream({ messages: [mirror('f', 'send_file', { path: '/tmp/r.pdf' }, 'done', `${SEND}\n(relayed by agy)`)] });
  expect(blocks.flatMap((b) => b.blocks || []).some((c) => c.type === 'file')).toBe(true);
});

test('mcp_moa_run_with_secret is the key row with Password used and the whole command', () => {
  const [row] = ledgerRows([mirror('s', 'run_with_secret', { command: 'cd /w && ssh -tt me@host unlock', fields: [{ label: 'Password' }] })]);
  expect(row.tool).toBe('run_with_secret');
  expect(row.toolLabel).toBe('Password used');
  expect(row.command).toBe('cd /w && ssh -tt me@host unlock');
  expect(row.arg.text).toBe('ssh -tt me@host unlock');
});

test('mcp_moa_verify is a Jump-to milestone', () => {
  const ms = extractSessionMilestones({ messages: [
    { role: 'user', content: [{ type: 'text', text: 'check' }] },
    mirror('v', 'verify', {}, 'done', 'build ok'),
  ] });
  expect(ms.some((m) => m.kind === 'verify')).toBe(true);
});

test('the rest of the tools show their own icon token and a clean argument', () => {
  const cases = [
    ['book', { action: 'read', path: 'work/a.md' }, 'work/a.md'],
    ['book', { action: 'search', query: 'deploy' }, 'deploy'],
    ['history', { action: 'search', query: 'cache' }, 'cache'],
    ['load_skill', { name: 'ui-visual-qa' }, null],
    ['memory', { action: 'list' }, null],
    ['moa_docs', { page: 'cli' }, null],
    ['notify', { title: 't', body: 'b', kind: 'info' }, null],
    ['read_session', { session_id: 's1' }, null],
    ['recall', { action: 'search', query: 'q' }, null],
    ['sessions', { action: 'list' }, null],
    ['tasks', { action: 'list' }, null],
    ['dreaming_undo', {}, null],
    ['ask_user', { questions: [{ question: 'ok?' }] }, null],
    ['request_call', { reason: 'talk' }, null],
  ];
  for (const [tool, input, arg] of cases) {
    const [row] = ledgerRows([mirror('x', tool, input)]);
    expect(row.tool).toBe(tool);
    expect(row.toolLabel).not.toBe('Gemini');
    if (arg) expect(row.arg.text).toBe(arg);
  }
  expect(toolPath('antigravity', { title: 'Run mcp_moa_book' })).toBe('Run mcp_moa_book'); // raw mirror unchanged
});

test('the in-flight label and the live preview name the real tool', () => {
  const running = [mirror('v', 'verify', {}, 'running', null)];
  expect(activityAction({ messages: running })).toBe(activityAction({ messages: [{ ...running[0], tool_name: 'verify', args: {} }] }));
  expect(streamEvents({ messages: running })[0].tool).toBe('verify');
});

test('the Go-side mirror shape is not touched by the projection', () => {
  const msgs = [mirror('b', 'book', { action: 'list' })];
  projectStream({ messages: msgs });
  expect(msgs[0].tool_name).toBe('antigravity');
  expect(msgs[0].args.title).toBe('Run mcp_moa_book');
});
