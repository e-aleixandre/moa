// rewind-model.test.js — run with `bun test`
import { test, expect } from 'bun:test';
import {
  normalizeBranchPoint, normalizeBranchPoints, groupDays,
  currentPathTipId, isJumpable,
} from './rewind-model.js';

test('normalizeBranchPoint maps snake_case to camelCase and coerces seconds to ms', () => {
  const p = normalizeBranchPoint({
    entry_id: 'e1', label: 'hi', role: 'assistant',
    timestamp: 1700000000, branch_count: 2, is_current_path: true,
  });
  expect(p).toEqual({
    entryId: 'e1', label: 'hi', role: 'assistant', source: '', editable: false,
    timestampMs: 1700000000000, parentId: undefined, midTurn: false, isCurrentPath: true,
  });
});

test('normalizeBranchPoint defaults role to user and tolerates a missing timestamp', () => {
  const p = normalizeBranchPoint({ entry_id: 'e2', label: '' });
  expect(p.role).toBe('user');
  expect(p.timestampMs).toBe(0);
  expect(p.midTurn).toBe(false);
  expect(p.isCurrentPath).toBe(false);
});

test('normalizeBranchPoints tolerates a non-array (empty list)', () => {
  expect(normalizeBranchPoints(null)).toEqual([]);
  expect(normalizeBranchPoints(undefined)).toEqual([]);
  expect(normalizeBranchPoints([])).toEqual([]);
});

test('groups by calendar day across midnight and the new year', () => {
  const now = new Date(2026, 0, 1, 0, 5).getTime();
  const points = [0, 1, 10, 3000].map(minutes => ({ timestampMs: now - minutes * 60000 }));
  const days = groupDays(points, now);
  expect(days.map(d => d.title)).toEqual(['Today', 'Yesterday', 'Dec 29, 2025']);
  expect(days[0].points).toHaveLength(2);
});

test('currentPathTipId picks the LAST current-path point (the tip)', () => {
  const points = [
    { entryId: 'a', isCurrentPath: true },
    { entryId: 'b', isCurrentPath: false },
    { entryId: 'c', isCurrentPath: true },
  ];
  expect(currentPathTipId(points)).toBe('c');
});

test('currentPathTipId returns null when nothing is on the current path', () => {
  expect(currentPathTipId([{ entryId: 'a', isCurrentPath: false }])).toBe(null);
});

test('isJumpable rejects an assistant tip and accepts everything else', () => {
  const tip = 'c';
  expect(isJumpable({ entryId: 'c', role: 'assistant', editable: false }, tip)).toBe(false);
  expect(isJumpable({ entryId: 'a', role: 'assistant', editable: false }, tip)).toBe(true);
});

test('isJumpable accepts a user message even as the tip: rewinding goes before it', () => {
  expect(isJumpable({ entryId: 'c', role: 'user', editable: true }, 'c')).toBe(true);
});

test('a point carries its source and only the user\'s own messages are editable', () => {
  expect(normalizeBranchPoint({ entry_id: 'a', role: 'user' }).editable).toBe(true);
  const owner = normalizeBranchPoint({ entry_id: 'b', role: 'user', source: 'owner' });
  expect(owner.source).toBe('owner');
  expect(owner.editable).toBe(false);
  expect(normalizeBranchPoint({ entry_id: 'c', role: 'user', source: 'subagent_parent' }).editable).toBe(false);
  expect(normalizeBranchPoint({ entry_id: 'd', role: 'assistant' }).editable).toBe(false);
});

test('an injected user point as the tip is not jumpable: there is nothing to edit', () => {
  expect(isJumpable(normalizeBranchPoint({ entry_id: 'c', role: 'user', source: 'owner' }), 'c')).toBe(false);
});
