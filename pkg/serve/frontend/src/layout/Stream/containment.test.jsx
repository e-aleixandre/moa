import { LivePreview } from '../../components/LivePreview/LivePreview.jsx';
import { store, setState } from '../../data/store.js';
import { afterEach, beforeEach, expect, test } from 'bun:test';
import DOMPurify from 'dompurify';
import { render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../../testing/mini-dom.js';
import { projectStream, selectLiveTrayAgents } from '../../data/stream-model.js';
import { extractSessionMilestones } from '../../components/CommandPalette/command-palette-model.js';
import { ActivityLedger } from '../../components/ActivityLedger/ActivityLedger.jsx';
import { Stream } from './Stream.jsx';
import { docChildren } from './ConversationStream.jsx';
import { DelegationBlock } from '../../components/DelegationBlock/DelegationBlock.jsx';
import { LiveBar } from '../LiveBar/LiveBar.jsx';
import { subagentView } from '../../data/subagent-view-model.js';

let root, restore, sanitize;
beforeEach(() => {
  restore = installMiniDom();
  sanitize = DOMPurify.sanitize;
  DOMPurify.sanitize = html => html;
  root = document.createElement('div');
  globalThis.__MOA_TEST_CHAT_ERRORS__ = true;
});
afterEach(() => {
  act(() => render(null, root));
  DOMPurify.sanitize = sanitize;
  restore();
  delete globalThis.__MOA_TEST_CHAT_ERRORS__;
});
const tool = (id, name = 'read') => ({ _type: 'tool_start', tool_call_id: id, tool_name: name, status: 'done', args: { path: id }, result: 'ok' });
const crash = () => { throw new TypeError('broken row'); };
const broken = () => ({ ...tool('b', 'antigravity'), args: { get title() { return crash(); } } });

test('ordinary tests fail on projection and paint exceptions', () => {
  delete globalThis.__MOA_TEST_CHAT_ERRORS__;
  expect(() => projectStream({ messages: [broken()] })).toThrow('broken row');
  expect(() => render(<ActivityLedger rows={[{ id: 'x', get detail() { return crash(); } }]} />, root)).toThrow('broken row');
});

test('a broken running call is prepared once across output deltas, search and the live tally', () => {
  let attempts = 0;
  const args = { get command() { attempts++; return crash(); } };
  for (let i = 1; i <= 50; i++) {
    const call = { ...tool('running', 'bash'), args, status: 'running', streamingResult: 'x'.repeat(i) };
    const session = { id: 'live', state: 'running', messages: [tool('before'), call, tool('after')], streamingText: `still live ${i}` };
    const [doc] = projectStream(session);
    expect(doc.blocks[0].rows.map(r => r.id)).toEqual(['before', 'running', 'after']);
    expect(doc.blocks[0].rows[1].failed).toBe(true);
    expect(doc.blocks.at(-1).text).toBe(session.streamingText);
    extractSessionMilestones(session);
    selectLiveTrayAgents(session);
  }
  expect(attempts).toBe(1);
});

test('a failure before grouping or in a skill leaves the rest in order', () => {
  const badSkill = { ...tool('s', 'skill'), get args() { return crash(); } };
  const blocks = projectStream({ messages: [tool('a'), broken(), tool('c'), badSkill, tool('d')] });
  const rows = blocks.flatMap(b => b.blocks?.flatMap(child => child.rows || []) || [b]);
  expect(rows.map(r => r.failed ? 'failed' : r.id)).toEqual(['a', 'failed', 'c', 'failed', 'd']);
});

test('preparation preserves plain text for both speakers', () => {
  const content = [{ type: 'text', text: '<img> words' }];
  const blocks = projectStream({ messages: [
    { role: 'user', content, get custom() { return crash(); } },
    { role: 'assistant', content, get requested_model() { return crash(); } },
  ] });
  expect(blocks.map(b => b.text)).toEqual(['<img> words', '<img> words']);
});

test('a row throwing in paint loses neither sibling and is not retried on each frame', () => {
  let attempts = 0;
  const rows = [{ id: 'a', tool: 'read' }, { id: 'b', tool: 'bash', get detail() { attempts++; return crash(); } }, { id: 'c', tool: 'edit' }];
  for (let i = 0; i < 10; i++) act(() => render(<ActivityLedger rows={rows} />, root));
  expect(root.byClass('zl-lg-row').map(n => n.textContent)).toMatchObject([expect.stringContaining('read'), "Couldn't show this step", expect.stringContaining('edit')]);
  expect(attempts).toBe(1);
});

test('a failed rich response stays plain alongside its tool rows', () => {
  const blocks = [{ type: 'prose', id: 'p', text: '<img> words', get caret() { return crash(); } }, { type: 'ledger', id: 'l', rows: [{ id: 'r', tool: 'read' }] }];
  act(() => render(<div>{docChildren(blocks)}</div>, root));
  expect(root.textContent).toContain('<img> words');
  expect(root.textContent).toContain('read');
});

test('the transcript boundary includes projection and retries only on request or session change', () => {
  let attempts = 0;
  const draw = (id = 'one') => {
    const session = { id, get messages() { attempts++; return crash(); } };
    act(() => render(<Stream session={session} />, root));
  };
  draw(); draw();
  expect(root.textContent).toContain("Couldn't show this conversation.");
  expect(attempts).toBe(1);
  act(() => root.all(n => n.localName === 'button')[0].dispatch('click'));
  expect(attempts).toBe(2);
  draw('two');
  expect(attempts).toBe(3);
});

test('preparing inline tool details cannot break a sibling', () => {
  const rows = [{ id: 'a', tool: 'read' }, { id: 'b', tool: 'edit', get body() { return crash(); } }];
  act(() => render(<div>{docChildren([{ type: 'ledger', id: 'l', rows }])}</div>, root));
  expect(root.textContent).toContain('read');
  expect(root.textContent).toContain("Couldn't show this step");
});

const draw = v => act(() => render(v, root));
const fallbacks = () => root.all(n => n.hasAttribute('data-chat-fallback')).length;

test('a row that broke while live is drawn once it finishes sane', () => {
  draw(<ActivityLedger rows={[{ id: 'a', tool: 'bash', live: true, get liveLines() { return crash(); }, get arg() { return crash(); } }]} />);
  expect(fallbacks()).toBe(1);
  draw(<ActivityLedger rows={[{ id: 'a', tool: 'bash', arg: { text: 'ls' }, status: 'ok' }]} />);
  expect(fallbacks()).toBe(0);
});
test('a failed subagent row recovers on completion', () => {
  draw(<DelegationBlock agents={[{ id: 'j', state: 'running', get name() { return crash(); } }]} summary={{ total: 1 }} />);
  expect(fallbacks()).toBe(1);
  draw(<DelegationBlock agents={[{ id: 'j', state: 'done', name: 'Kid', accent: 'sky', bashJobs: [] }]} summary={{ total: 1, done: 1 }} />);
  expect(fallbacks()).toBe(0);
});

test('a healthy expanded subagent stays open on completion', () => {
  const agent = { id: 'j', name: 'Kid', message: { target: 'new subagent', text: 'Check it' } };
  const show = state => draw(<DelegationBlock agents={[{ ...agent, state }]} summary={{ total: 1 }} />);
  show('running');
  act(() => root.byClass('dlg-outcome-summary')[0].dispatch('click'));
  expect(root.byClass('dlg-result-body')).toHaveLength(1);
  show('done');
  expect(root.byClass('dlg-result-body')).toHaveLength(1);
});

test("a reused provider call id does not inherit another message's failure", () => {
  const call = { ...tool('call_0', 'bash'), status: 'running' };
  const row = msg => projectStream({ id: 'reuse', messages: [msg] })[0].blocks[0].rows[0];
  expect(row({ ...call, _msg_id: 'a', get result() { return crash(); } }).failed).toBe(true);
  expect(row({ ...call, _msg_id: 'b' }).failed).not.toBe(true);
});

const malformed = { id: 's', state: 'running', messages: [{ ...tool('x', 42), status: 'running' }] };
test('a broken live bar leaves navigation mounted', () => {
  draw(<><button>Back</button><LiveBar session={malformed} /></>);
  expect(root.textContent).toBe('Back');
});

test('a subagent with a broken activity label returns to the parent', () => {
  const sub = { ...malformed, jobId: 'j', title: 'Review', status: 'running' };
  expect(subagentView({ id: 's', subagents: { j: sub } }, 'j')).toBeNull();
});

test('a diff failure leaves only the fallback, even in the first frame', () => {
  const bad = { ...tool('e', 'edit'), result: '--- a/x\n+++ b/x\n@@ -1 +1 @@\n-o\n+n\n', get _msg_id() { return crash(); } };
  const session = { messages: [tool('a'), bad, tool('c')] };
  const rows = () => projectStream(session)[0].blocks.flatMap(b => (b.rows || []).map(r => [r.id, !!r.failed]));
  expect(rows()).toEqual([['a', false], ['e', true], ['c', false]]);
  expect(rows()).toEqual([['a', false], ['e', true], ['c', false]]);
});

test('a waypoint never takes the blame for its predecessor', () => {
  let armed = false;
  const prev = { ...tool('p'), get role() { if (armed) return crash(); } };
  const next = { role: 'user', content: [{ type: 'text', text: 'hi' }], get custom() { armed = true; } };
  expect(projectStream({ messages: [prev, next] })[1]).toMatchObject({ kind: 'waypoint', midTurn: true });
});

test('closed preview failures stay local until opening or switching sessions', () => {
  const { sessions } = store.get();
  const reads = [];
  const bad = id => ({ id, get messages() { reads.push(id); return crash(); } });
  let closes = 0;
  const show = (sessionId, open) => draw(<><button>Back</button><LivePreview sessionId={sessionId} open={open} onClose={() => closes++} /></>);
  try {
    setState({ sessions: { a: bad('a'), b: bad('b') } });
    show('a', false);
    show('a', false);
    expect(root.textContent).toBe('Back');
    expect(reads).toEqual(['a']);
    expect(closes).toBe(0);
    show('a', true);
    expect(closes).toBe(1);
    show('a', false);
    show('a', true);
    expect(closes).toBe(2);
    show('b', true);
    expect(reads).toEqual(['a', 'a', 'a', 'a', 'b']);
  } finally { setState({ sessions }); }
});

test('a broken live bar still requires confirmation to stop the run', () => {
  let calls = 0;
  draw(<LiveBar session={malformed} onStop={() => calls++} />);
  const tap = () => act(() => root.byClass('zl-live-stop')[0].dispatch('click'));
  tap();
  expect(calls).toBe(0);
  tap();
  expect(calls).toBe(1);
});
