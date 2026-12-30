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
function Conversation() {
  const session = useStore(s => s.sessions.s1);
  return <>
    <Stream session={session} tail={pendingPromptsTail(session)} />
    {session.pendingPerm && <PermissionPrompt session={session} />}
  </>;
}

test('a broken tool row leaves both permission and the inline question answerable (#9313)', async () => {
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
      id: 's1', state: 'running', messages: [broken],
      pendingPerm: { id: 'p1', tool_name: 'bash', args: { command: 'pwd' } },
      pendingAsk: { id: 'q1', questions: [{ question: 'Continue?', options: ['Yes', 'No'] }] },
    } } });
    const click = name => act(async () => {
      const button = root.byClass(name)[0];
      expect(button.hasAttribute('disabled')).toBe(false);
      button.dispatch('click');
      await new Promise(resolve => setImmediate(resolve)); // Let the 204 reach the store before the next click.
    });
    act(() => render(<Conversation />, root));
    expect(root.all(n => n.getAttribute('data-chat-fallback') === 'step')).toHaveLength(1);
    expect(root.byClass('ask-q')[0].textContent).toBe('Continue?');
    await click('is-primary');
    await click('ask-opt');
    await click('ask-user-prompt-submit');
    expect(posts).toEqual([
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
