import { afterEach, expect, test } from 'bun:test';
import { store, setState } from './store.js';
import { ARTIFACTS_CLOSED } from './artifacts-model.js';
import { artifactAge } from './artifacts-model.js';
import { artifactsSlice } from './artifacts.js';
import { askToResend } from './artifacts-compose.js';

afterEach(() => setState({ artifacts: ARTIFACTS_CLOSED, composerDrops: {} }));

test('askToResend closes the drawer and leaves the request in the owner composer draft', () => {
  setState({ artifacts: { ...ARTIFACTS_CLOSED, view: 'reader', ownerSessionId: 'S1', fileId: 'f1' }, composerDrops: {} });
  askToResend('report.md');
  expect(artifactsSlice(store.get()).view).toBe(null);
  expect(store.get().composerDrops.S1).toEqual({ text: 'Please send me report.md again.', focus: true });
});

test('artifactAge is short in rows and says "ago" in the reader', () => {
  const now = Date.parse('2026-12-07T12:00:00Z');
  const at = (ms) => ({ updatedAt: new Date(now - ms).toISOString() });
  expect(artifactAge(at(30_000), { now })).toBe('now');
  expect(artifactAge(at(5 * 60_000), { now })).toBe('5m');
  expect(artifactAge(at(3 * 3600_000), { now, long: true })).toBe('3h ago');
  expect(artifactAge(at(2 * 86400_000), { now })).toBe('2d');
  expect(artifactAge(at(15 * 86400_000), { now })).toBe('2w');
  expect(artifactAge({}, { now })).toBe('');
});
