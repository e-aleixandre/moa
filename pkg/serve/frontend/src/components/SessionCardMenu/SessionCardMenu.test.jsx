import { test, expect, mock } from 'bun:test';

mock.module('preact/hooks', () => ({
  useState(initial) { return [typeof initial === 'function' ? initial() : initial, () => {}]; },
  useEffect() {},
  useLayoutEffect() {},
  useRef(initial) { return { current: initial }; },
  useCallback(cb) { return cb; },
  useMemo(f) { return f(); },
}));

const { SessionCardMenu, cardMenuActions } = await import('./SessionCardMenu.jsx');

function actionsOf(props) {
  const tree = SessionCardMenu({ session: { id: 'o1', saved: false }, owner: true, ...props });
  return tree.props.children.props.actions;
}

test('an open owner offers Call, first in its ⋯ menu', () => {
  let called = 0;
  const actions = actionsOf({ onCall: () => { called += 1; } });
  expect(actions[0].id).toBe('call');
  expect(actions[0].label).toBe('Call');
  expect(actions[0].disabled).toBe(false);
  actions[0].onClick();
  expect(called).toBe(1);
});

test('a closed owner offers no Call', () => {
  const actions = actionsOf({ session: { id: 'o1', saved: true }, onCall: () => {} });
  expect(actions.map((a) => a.id)).not.toContain('call');
});

test('while on a call with this owner the menu has no Call; with another call it rests', () => {
  expect(actionsOf({ onCall: () => {}, callState: 'here' }).map((a) => a.id)).not.toContain('call');
  const resting = actionsOf({ onCall: () => {}, callState: 'elsewhere' })[0];
  expect(resting.disabled).toBe(true);
  expect(resting.title).toBe('Hang up your other call first');
});

test('without onCall (call unsupported) there is no Call', () => {
  expect(actionsOf({}).map((a) => a.id)).not.toContain('call');
});

test('the builder behind the ⋯ menu also feeds the phone sheet: same ids, two-step delete', () => {
  const ids = (a) => a.map((x) => x.id);
  const base = { session: { id: 's1', saved: false } };
  expect(ids(cardMenuActions(base))).toEqual(['close', 'copy', 'delete']);
  expect(ids(cardMenuActions({ session: { id: 's1', saved: true } }))).toEqual(['reopen', 'copy', 'delete']);

  let asked = 0;
  let deleted = 0;
  const first = cardMenuActions({ ...base, onAskDelete: () => { asked += 1; }, onDelete: () => { deleted += 1; } }).at(-1);
  expect(first.label).toBe('Delete…');
  expect(first.closeOnClick).toBe(false);
  first.onClick();
  expect([asked, deleted]).toEqual([1, 0]);

  const confirm = cardMenuActions({ ...base, confirmingDelete: true, onDelete: () => { deleted += 1; } }).at(-1);
  expect(confirm.label).toBe('Delete — this cannot be undone');
  confirm.onClick();
  expect(deleted).toBe(1);
});

test('an owner sheet offers Call, Close or Reopen, Copy ID and never Delete', () => {
  const open = cardMenuActions({ session: { id: 'o1', saved: false }, owner: true, onCall: () => {} });
  expect(open.map((x) => x.label)).toEqual(['Call', 'Close owner', 'Copy owner ID']);
  const closed = cardMenuActions({ session: { id: 'o1', saved: true }, owner: true });
  expect(closed.map((x) => x.label)).toEqual(['Reopen owner', 'Copy owner ID']);
});
