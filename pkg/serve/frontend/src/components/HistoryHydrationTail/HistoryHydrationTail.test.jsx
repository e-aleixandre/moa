import { expect, test } from 'bun:test';
import { Button, Spinner } from '../../primitives/index.js';
import { StreamingSkeleton } from '../StreamingSkeleton/StreamingSkeleton.jsx';
import { HistoryHydrationTail } from './HistoryHydrationTail.jsx';

function renderTail(props) {
  const view = HistoryHydrationTail(props);
  const nodes = [];
  const walk = node => {
    if (Array.isArray(node)) return node.forEach(walk);
    if (node == null) return;
    nodes.push(node);
    walk(node.props?.children);
  };
  walk(view);
  expect(view.props.role).toBe('status');
  return {
    text: nodes.filter(node => typeof node === 'string').join(''),
    find: type => nodes.filter(node => node.type === type),
  };
}

test('cached history syncs quietly without skeletons or a retry prompt', () => {
  const { text, find } = renderTail({ hasCachedTranscript: true });
  expect(text).toBe('Syncing…');
  expect(find(Spinner)).toHaveLength(1);
  expect(find(StreamingSkeleton)).toHaveLength(0);
  expect(find(Button)).toHaveLength(0);
});

test('a session without cached history renders conversation skeleton blocks, not a loading line', () => {
  const { text, find } = renderTail({ hasCachedTranscript: false });
  expect(text).toBe('Loading conversation');
  expect(find(StreamingSkeleton)).toHaveLength(4);
  expect(find(Spinner)).toHaveLength(0);
});

test('persistent failure offers one working Retry action with or without cache', () => {
  for (const hasCachedTranscript of [true, false]) {
    let retries = 0;
    const { text, find } = renderTail({ hasCachedTranscript, stale: true, onRetry: () => retries++ });
    expect(text).toContain(hasCachedTranscript ? 'Messages may be out of date' : 'Couldn’t load messages');
    expect(find(StreamingSkeleton)).toHaveLength(0);
    expect(find(Button)).toHaveLength(1);
    const [button] = find(Button);
    expect(button.props.children).toBe('Retry');
    button.props.onClick();
    expect(retries).toBe(1);
  }
});
