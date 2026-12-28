// secret-tool-rows.test.js — run with `bun test`
//
// The transcript rows of the two password tools. They read like the bash row
// with a key and a plain-language label, and they never print a value (the
// args carry none; nothing here may add one).
import { test, expect } from 'bun:test';
import { projectStream } from './stream-model.js';
import { subagentView } from './subagent-view-model.js';
import { normalizeSecretRequest } from './secret-action.js';
import { secretToolLabel, secretToolOrigin, toolPath } from './util/format.js';
import { readFileSync } from 'node:fs';

const tool = (id, name, args, status = 'done', result = 'ok', extra = {}) => ({
  _type: 'tool_start', tool_call_id: id, tool_name: name, args, status, result, ...extra,
});
const rowsOf = (messages) => {
  const blocks = projectStream({ messages });
  const doc = blocks[blocks.length - 1];
  return doc.blocks.find((b) => b.type === 'ledger').rows;
};

test('the labels are Password used and Signed in', () => {
  expect(secretToolLabel('run_with_secret')).toBe('Password used');
  expect(secretToolLabel('browser_fill_secret')).toBe('Signed in');
  expect(secretToolLabel('bash')).toBe('');
});

test('a command row shows the command and keeps it whole for the detail', () => {
  const [row] = rowsOf([tool('t1', 'run_with_secret', {
    command: 'cd /w && ssh -tt me@host security unlock-keychain', cwd: '/w',
    fields: [{ label: 'Keychain password', alias: 'agents-keychain' }],
  }, 'done', 'ok\n1 password prompt answered.')]);
  expect(row.tool).toBe('run_with_secret');
  expect(row.toolLabel).toBe('Password used');
  expect(row.arg.text).toBe('ssh -tt me@host security unlock-keychain');
  expect(row.command).toBe('cd /w && ssh -tt me@host security unlock-keychain');
});

test('a browser row shows the origin the result reports, else the field labels', () => {
  const args = { fields: [{ target: 'Email', element: 'e21', label: 'Username' }, { target: 'Pw', element: 'e27', label: 'Password' }], submit: true };
  const done = rowsOf([tool('t1', 'browser_fill_secret', args, 'done',
    'Filled Username, Password on https://idmsa.apple.com and pressed Enter.\n\nLast browser response:\nok')])[0];
  expect(done.toolLabel).toBe('Signed in');
  expect(done.arg.text).toBe('https://idmsa.apple.com');
  const failed = rowsOf([tool('t1', 'browser_fill_secret', args, 'error', 'filling "Password" failed:\nboom')])[0];
  expect(failed.arg.text).toBe('Username, Password');
  expect(toolPath('browser_fill_secret', args)).toBe('Username, Password');
});

test('origin parsing only trusts the first line', () => {
  expect(secretToolOrigin('Filled A on https://a.test.\n\nLast browser response:\nFilled B on https://evil.test.')).toBe('https://a.test');
  expect(secretToolOrigin('Filled A on https://a.test and pressed Enter.')).toBe('https://a.test');
  expect(secretToolOrigin('')).toBe('');
  expect(secretToolOrigin(null)).toBe('');
});

test('a running command row is live and carries its command', () => {
  const [row] = rowsOf([tool('t1', 'run_with_secret', { command: 'sudo apt update', fields: [{ label: 'sudo' }] }, 'running', null, { startedAt: 5 })]);
  expect(row.live).toBe(true);
  expect(row.command).toBe('sudo apt update');
  expect(row.toolLabel).toBe('Using a password');
});

// The label says what is known to have happened: a password nobody has typed
// yet, or that was denied, was not used.
const labelOf = (session) => projectStream(session).flatMap((b) => b.blocks || []).flatMap((b) => b.rows || [])[0].toolLabel;
const SUDO = { command: 'sudo apt update', fields: [{ label: 'sudo' }] };
const running = (name = 'run_with_secret', id = 't1') => [tool(id, name, SUDO, 'running')];
const request = (extra) => ({ id: 's', kind: 'command', requester: 'main', command: 'sudo apt update', toolCallId: 't1', ...extra });

test('a password row says it is needed while its own card waits', () => {
  const label = (r, extra) => labelOf({ messages: running(), pendingSecrets: [r], ...extra });
  expect(label(request())).toBe('Password needed');
  // The same command asked for by another call, or by a subagent's.
  expect(label(request({ toolCallId: 't2' }))).toBe('Using a password');
  expect(label(request({ requester: 'subagent · j1' }))).toBe('Using a password');
  // Nobody said whose it is: the row claims nothing.
  expect(label(request({ toolCallId: '' }))).toBe('Password');
  expect(labelOf({ messages: running('browser_fill_secret'), pendingSecrets: [request({ kind: 'browser' })] })).toBe('Sign-in needed');
  expect(labelOf({ messages: running('browser_fill_secret') })).toBe('Signing in');
});

test('the same command in a parent and its subagent: only the one that asks says so', () => {
  const labels = (requester) => {
    const session = {
      messages: running(), pendingSecrets: [request({ requester, toolCallId: requester === 'main' ? 't1' : 'c1' })],
      subagents: { j1: { jobId: 'j1', status: 'running', messages: running('run_with_secret', 'c1') } },
    };
    const child = subagentView(session, 'j1').blocks.flatMap((b) => b.blocks || []).flatMap((b) => b.rows || [])[0].toolLabel;
    return [labelOf(session), child];
  };
  expect(labels('main')).toEqual(['Password needed', 'Using a password']);
  expect(labels('subagent · j1')).toEqual(['Using a password', 'Password needed']);
});

// The requester's name is written in Go and compared here: this reads it from
// there (TestRequesterFromContext holds the other end).
test('two subagents with the same call id: only the one that asks says so', () => {
  const go = readFileSync(new URL('../../../../secretaction/broker.go', import.meta.url), 'utf8');
  const [, prefix, main] = go.match(/^func Requester\([\s\S]*?return "([^"]+)" \+ id[\s\S]*?return "([^"]+)"\n\}/m);
  const asking = (requester) => {
    const session = { messages: running(), pendingSecrets: [normalizeSecretRequest(request({ requester }))], subagents: {} };
    for (const id of ['a', 'b']) session.subagents[id] = { jobId: id, status: 'running', messages: running() };
    const child = (id) => subagentView(session, id).blocks.flatMap((b) => b.blocks || []).flatMap((b) => b.rows || [])[0].toolLabel;
    return [labelOf(session), child('a'), child('b')];
  };
  const [yes, no] = ['Password needed', 'Using a password'];
  expect(asking(main)).toEqual([yes, no, no]);
  expect(asking(`${prefix}a`)).toEqual([no, yes, no]);
  expect(asking(`${prefix}b`)).toEqual([no, no, yes]);
});

test('the request keeps the call it belongs to when it arrives', () => {
  expect(normalizeSecretRequest({ id: 's', toolCallId: 't1' }).toolCallId).toBe('t1');
});

test('a finished password row says only what its result tells', () => {
  const label = (result, status = 'done', name = 'run_with_secret') => labelOf({ messages: [tool('t1', name, SUDO, status, result)] });
  expect(label('Hit:1\n1 password prompt answered.')).toBe('Password used');
  expect(label('no\nExit code: 1\n2 password prompts answered.')).toBe('Password used');
  expect(label('ok\n2 prompts answered (1 username, 1 password).')).toBe('Password used');
  expect(label('Error: no\n1 password prompt answered.\nStopped: the prompt reappeared.', 'error')).toBe('Password used');
  expect(label('ok\nNo prompt was answered: the expected prompt never appeared, so nothing was sent.')).toBe('Password not used');
  // Live and reloaded cancellations differ in their prefix.
  for (const result of ['cancelled', 'Error: cancelled']) expect(label(result, 'error')).toBe('Password not given');
  expect(label('Error: The user denied the request; the command did not run.', 'rejected')).toBe('Password not given');
  // It may or may not have been typed by then.
  for (const result of ['Error: command cancelled', 'Error: failed to start on a terminal: x', 'Tool result unavailable', null]) expect(label(result, 'error')).toBe('Password');
  // The command printing the report's words is not the report.
  expect(label('1 password prompt answered.\na\nb\nc\nNo prompt was answered: the expected prompt never appeared, so nothing was sent.')).toBe('Password not used');

  const browser = (result, status) => label(result, status, 'browser_fill_secret');
  expect(browser('Filled 1 field', 'done')).toBe('Signed in');
  expect(browser('Error: cancelled', 'error')).toBe('Not signed in');
  expect(browser('denied', 'rejected')).toBe('Not signed in');
  expect(browser('Error: page origin changed; nothing was filled', 'error')).toBe('Sign-in');
});

test('the ledger draws a key glyph and the label, not the tool name', () => {
  const src = readFileSync(new URL('../components/ActivityLedger/ActivityLedger.jsx', import.meta.url), 'utf8');
  expect(src).toMatch(/run_with_secret: <>/);
  expect(src).toMatch(/browser_fill_secret: <>/);
  expect((src.match(/\{row\.toolLabel \|\| row\.tool\}/g) || []).length).toBe(2);
});
