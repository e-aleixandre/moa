import { expect, test } from 'bun:test';
import { render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../../testing/mini-dom.js';
import { setState, store } from '../../data/store.js';
import { useStore } from '../../hooks/useStore.js';
import { PermissionPrompt } from '../../components/PermissionCard/PermissionPrompt.jsx';
import { Stream } from './Stream.jsx';
import { pendingPromptsTail } from './pending-prompts.jsx';

// As in ConversationScreen, the question scrolls with the transcript; permission sits outside it.
function Conversation({ panel }) {
  const session = useStore(s => s.sessions.s1);
  return <>
    <Stream session={panel ? { ...session, get messages() { throw new Error('panel'); } } : session} tail={pendingPromptsTail(session)} />
    {session.pendingPerm && <PermissionPrompt session={session} />}
  </>;
}

for (const panel of [false, true]) test(`a broken ${panel ? 'transcript' : 'row'} leaves pending actions answerable`, async () => {
  const restore = installMiniDom();
  const root = document.createElement('div');
  const { sessions } = store.get();
  const { fetch, window, requestAnimationFrame } = globalThis;
  const posts = [];
  globalThis.__MOA_TEST_CHAT_ERRORS__ = true;
  globalThis.window = Object.assign(new EventTarget(), { setTimeout, clearTimeout });
  globalThis.requestAnimationFrame = fn => fn();
  globalThis.fetch = async (url, init) => {
    if (init?.method !== 'POST') return Response.json({});
    posts.push([url, JSON.parse(init.body)]);
    return new Response(null, { status: 204 });
  };
  try {
    const broken = {
      _type: 'tool_start', tool_call_id: 't1', tool_name: 'antigravity', status: 'done',
      args: { get title() { throw new TypeError('broken row'); } },
    };
    setState({ sessions: { s1: {
      id: 's1', state: 'running',
      messages: [broken],
      pendingSecrets: [{ id: 'sec', kind: 'command', command: 'sudo -v', fields: [{ index: 0, label: 'Password', kind: 'password' }] }],
      pendingPerm: { id: 'p1', tool_name: 'bash', args: { command: 'pwd' } },
      pendingAsk: { id: 'q1', questions: [{ question: 'Continue?', options: ['Yes', 'No'] }] },
    } } });
    const click = name => act(async () => {
      const button = root.byClass(name)[0];
      expect(button.hasAttribute('disabled')).toBe(false);
      button.dispatch('click');
      await new Promise(resolve => setImmediate(resolve)); // Let the 204 reach the store before the next click.
    });
    act(() => render(<Conversation panel={panel} />, root));
    expect(root.all(n => n.getAttribute('data-chat-fallback') === (panel ? 'conversation' : 'step'))).toHaveLength(1);
    expect(root.byClass('zl-sx')).toHaveLength(1);
    expect(root.byClass("chat-tail")).toHaveLength(panel ? 1 : 0);
    expect(root.byClass('ask-q')[0].textContent).toBe('Continue?');
    const form = root.byClass('zl-sx')[0];
    const field = form.all(n => n.localName === 'input')[0];
    act(() => { field.value = 'test'; field.dispatch('input'); });
    await act(async () => { form.dispatch('submit'); await new Promise(resolve => setImmediate(resolve)); });
    await click('is-primary');
    await click('ask-opt');
    await click('ask-user-prompt-submit');
    expect(posts).toEqual([
      ['/api/sessions/s1/secret-requests/sec', { action: 'allow', values: [{ index: 0, value: 'test' }] }],
      ['/api/sessions/s1/permission', { id: 'p1', approved: true, feedback: '', allow: '' }],
      ['/api/sessions/s1/ask', { id: 'q1', answers: ['Yes'] }],
    ]);
    expect(store.get().sessions.s1).toMatchObject({ pendingPerm: null, pendingAsk: null });
  } finally {
    act(() => render(null, root));
    setState({ sessions });
    Object.assign(globalThis, { fetch, window, requestAnimationFrame });
    delete globalThis.__MOA_TEST_CHAT_ERRORS__;
    restore();
  }
});

test('each prompt fails independently, with a way forward', () => {
  const restore = installMiniDom();
  const root = document.createElement('div');
  const crash = () => { throw new Error('card'); };
  const session = {
    id: 's1', messages: [{ _type: 'system', text: 'Still here' }],
    pendingAsk: { id: 'q', get questions() { return crash(); } },
    pendingSecrets: [{ id: 's', get fields() { return crash(); } }],
    pendingPerm: { id: 'p', get args() { return crash(); } },
  };
  const { window, requestAnimationFrame } = globalThis;
  globalThis.window = Object.assign(new EventTarget(), { setTimeout, clearTimeout });
  globalThis.requestAnimationFrame = fn => fn();
  globalThis.__MOA_TEST_CHAT_ERRORS__ = true;
  try {
    act(() => render(<>
      <Stream session={session} tail={pendingPromptsTail(session)} />
      <PermissionPrompt session={session} />
    </>, root));
    expect(root.byClass('chat-retry')).toHaveLength(0);
    expect(root.textContent).toContain('Still here');
    expect(root.textContent).toContain('question. Answer in For you.');
    expect(root.textContent).toContain('permission request. Answer in For you.');
    expect(root.textContent).toContain('password request. Reopen this conversation');
  } finally {
    act(() => render(null, root));
    delete globalThis.__MOA_TEST_CHAT_ERRORS__;
    Object.assign(globalThis, { window, requestAnimationFrame });
    restore();
  }
});

test('the failed transcript reserves retry space and scrolls prompts without shrinking cards', async () => {
  const css = await Bun.file(new URL('../../components/ChatBoundary/ChatBoundary.css', import.meta.url)).text();
  expect(css).toMatch(/\.chat-retry:has\(\+ \.chat-tail\)\s*\{[^}]*flex: 1 0 auto/);
  expect(css).toMatch(/\.chat-retry \+ \.chat-tail\s*\{[^}]*overflow-y: auto/);
  expect(css).toMatch(/\.chat-tail > \*\s*\{[^}]*flex: none/);
});
