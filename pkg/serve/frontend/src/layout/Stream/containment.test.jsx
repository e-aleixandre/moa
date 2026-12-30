import { afterEach, beforeEach, expect, test } from 'bun:test';
import { render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../../testing/mini-dom.js';
import { projectStream, selectLiveTrayAgents } from '../../data/stream-model.js';
import { extractSessionMilestones } from '../../components/CommandPalette/command-palette-model.js';
import { ActivityLedger } from '../../components/ActivityLedger/ActivityLedger.jsx';
import { Stream } from './Stream.jsx';
import { docChildren } from './ConversationStream.jsx';

let root, restore;
beforeEach(() => {
  restore = installMiniDom();
  root = document.createElement('div');
  globalThis.__MOA_TEST_CHAT_ERRORS__ = true;
});
afterEach(() => {
  act(() => render(null, root));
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
