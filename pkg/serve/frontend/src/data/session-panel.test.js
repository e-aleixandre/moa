// session-panel.test.js — the dossier's controller and its pure model. Run
// with `bun test`.
//
// The two rules worth a test are the ones a reviewer cannot see in a diff:
// (1) the panel belongs to ONE conversation, so another pane never renders a
// neighbour's dossier, and (2) a fact with no datum is ABSENT, never a
// fabricated zero — the same house rule the usage panel keeps.

import { test, expect, beforeEach } from 'bun:test';
import { store, setState, SESSION_PANEL_CLOSED } from '../data/store.js';
import {
  PANEL_PAGES, artifactsVerdict, closeSessionPanel, closeSessionPanelForSession, isPanelPage, mcpVerdict,
  panelPageTitle, parsePanelPage, sessionPanelBack, taskMovePanelPage, taskPanelPage,
  openSessionPanel, panelPageParent, runFacts, sessionPanelSlice, sessionPanelView,
  setSessionPanelPage, toggleSessionPanel, usageVerdict, ownerIdentity,
} from '../data/session-panel.js';

beforeEach(() => {
  setState({ sessionPanel: SESSION_PANEL_CLOSED });
});

test('a closed panel is closed for everyone', () => {
  expect(sessionPanelView(store.get(), 'A')).toEqual({ open: false, page: 'root' });
});

test('the panel belongs to one conversation', () => {
  openSessionPanel('A');
  expect(sessionPanelView(store.get(), 'A').open).toBe(true);
  expect(sessionPanelView(store.get(), 'B').open).toBe(false);
});

test('opening it for another conversation moves it rather than stacking', () => {
  openSessionPanel('A');
  openSessionPanel('B', 'usage');
  expect(sessionPanelView(store.get(), 'A').open).toBe(false);
  expect(sessionPanelView(store.get(), 'B')).toEqual({ open: true, page: 'usage', direct: true });
});

test('the crumb toggles: the tap that opened it closes it', () => {
  toggleSessionPanel('A');
  expect(sessionPanelView(store.get(), 'A').open).toBe(true);
  toggleSessionPanel('A');
  expect(sessionPanelView(store.get(), 'A').open).toBe(false);
});

test('the ring promotes an open root to Usage instead of closing it', () => {
  toggleSessionPanel('A');
  toggleSessionPanel('A', 'usage');
  expect(sessionPanelView(store.get(), 'A')).toEqual({ open: true, page: 'usage' });
  // …and tapping the ring again, with Usage already showing, closes it.
  toggleSessionPanel('A', 'usage');
  expect(sessionPanelView(store.get(), 'A').open).toBe(false);
});

test('an unknown page falls back to the root rather than an empty body', () => {
  openSessionPanel('A', 'nonsense');
  expect(sessionPanelView(store.get(), 'A').page).toBe('root');
  openSessionPanel('A', 'mcp');
  setSessionPanelPage('nonsense');
  expect(sessionPanelView(store.get(), 'A').page).toBe('root');
});

test('closing resets the page, so the next open starts at the root', () => {
  openSessionPanel('A', 'mcp');
  closeSessionPanel();
  expect(sessionPanelSlice(store.get()).page).toBe('root');
});

/* ── The steps inside the panel ───────────────────────────────────────── */

test('Edit owner is a page of the panel, not a surface of its own', () => {
  // It used to be a modal opened over the panel, which on a phone stacked a
  // second bottom sheet — two grabbers, two headers, two ✕ — over the first.
  expect(PANEL_PAGES.ownerEdit).toBe('Edit owner');
  openSessionPanel('A', 'ownerEdit');
  expect(sessionPanelView(store.get(), 'A')).toEqual({ open: true, page: 'ownerEdit' });
});

test('back from Edit owner lands on Overview, and every other page on the root', () => {
  expect(panelPageParent('ownerEdit')).toBe('overview');
  expect(panelPageParent('overview')).toBe('root');
  expect(panelPageParent('book')).toBe('root');
  expect(panelPageParent('usage')).toBe('root');
  expect(panelPageParent('mcp')).toBe('root');
  // An unknown page still has somewhere to go back to.
  expect(panelPageParent('nonsense')).toBe('root');
  expect(panelPageParent(undefined)).toBe('root');
});

test('a deleted conversation loses its dossier, and only its own', () => {
  openSessionPanel('A');
  closeSessionPanelForSession('B');
  expect(sessionPanelView(store.get(), 'A').open).toBe(true);
  closeSessionPanelForSession('A');
  expect(sessionPanelView(store.get(), 'A').open).toBe(false);
});

/* ── The run facts ─────────────────────────────────────────────────────── */

const factIds = (session) => runFacts(session).map((f) => f.id);
const factValue = (session, id) => runFacts(session).find((f) => f.id === id)?.value;

test('a session that has done nothing prints no facts at all', () => {
  expect(runFacts({ id: 'A' })).toEqual([]);
  // Explicit zeros are still nothing to report, not a row of noughts.
  expect(runFacts({ id: 'A', costUSD: 0, runTokensUp: 0, runTokensDown: 0, tasks: [] })).toEqual([]);
});

test('every fact the status line sheds is printed when it has a datum', () => {
  const session = {
    id: 'A',
    runTokensUp: 12400,
    runTokensDown: 1800,
    costUSD: 1.84,
    messages: [{ role: 'user' }, { role: 'assistant' }, { role: 'user' }],
    fast: true,
    goalActive: true,
    goalIteration: 3,
    tasks: [{ status: 'done' }, { status: 'done' }, { status: 'pending' }],
  };
  expect(factIds(session)).toEqual(['tokens', 'spend', 'turns', 'fast', 'goal']);
  // fmtTokens is the app's one token formatter and it rounds at 10k, so this
  // reads "12k", not "12.4k". Same number, same rule, as the status line.
  expect(factValue(session, 'tokens')).toBe('↑12k ↓1.8k');
  expect(factValue(session, 'spend')).toBe('$1.84');
  expect(factValue(session, 'turns')).toBe('2');
  expect(factValue(session, 'goal')).toBe('iteration 3');
});

test('tasks are a row of the panel, not a second count among the facts', () => {
  const session = { id: 'A', tasks: [{ status: 'done' }, { status: 'pending' }] };
  expect(factIds(session)).not.toContain('tasks');
});

test('a truncated transcript reports no turn count rather than a wrong one', () => {
  const messages = [{ role: 'user' }, { role: 'assistant' }];
  expect(factIds({ id: 'A', messages })).toContain('turns');
  expect(factIds({ id: 'A', messages, historyTruncated: true })).not.toContain('turns');
  expect(factIds({ id: 'A', messages, olderHistory: { hasMore: true } })).not.toContain('turns');
});

test('fast off is absent, not "off"', () => {
  expect(factIds({ id: 'A', fast: false, costUSD: 1 })).not.toContain('fast');
  expect(factIds({ id: 'A', fast: true, costUSD: 1 })).toContain('fast');
});

test('a goal being verified says so instead of naming an iteration', () => {
  expect(factValue({ id: 'A', goalActive: true, goalVerifying: true, goalIteration: 3 }, 'goal')).toBe('verifying…');
});

/* ── The row verdicts ──────────────────────────────────────────────────── */

test('the usage verdict names the provider, so a quota never reads as global', () => {
  const usage = { available: true, providers: { anthropic: { five_hour: { utilization: 62 } } } };
  expect(usageVerdict({ id: 'A' }, usage).text).toBe('Anthropic · 5h 62%');
  expect(usageVerdict({ id: 'A' }, usage).warn).toBe(false);
});

test('a Gemini session names its quota Gemini', () => {
  const usage = { available: true, providers: { antigravity: { quotas: [{ id: 'gemini-5h', label: '', utilization: 61.5 }] } } };
  expect(usageVerdict({ id: 'G', provider: 'antigravity' }, usage).text).toBe('Gemini · 5h 62%');
});

test('a nearly spent quota is the one usage verdict that wears state colour', () => {
  const hot = { available: true, providers: { anthropic: { five_hour: { utilization: 94 } } } };
  expect(usageVerdict({ id: 'A' }, hot).warn).toBe(true);
});

test('with no quota reported the usage row falls back to spend, never to a fake meter', () => {
  expect(usageVerdict({ id: 'A', costUSD: 2.5 }, null).text).toBe('$2.50');
  expect(usageVerdict({ id: 'A' }, null).text).toBe('no quota reported');
});

test('a session with no MCP servers has no MCP row', () => {
  expect(mcpVerdict({ id: 'A' })).toBe(null);
  expect(mcpVerdict({ id: 'A', mcp: { total: 0 } })).toBe(null);
});

test('MCP wears its state: down is a warning, ready is a plain count', () => {
  expect(mcpVerdict({ mcp: { total: 3, unhealthy: 1 } })).toEqual({ text: '1 down', warn: true });
  expect(mcpVerdict({ mcp: { total: 3, unhealthy: 0 } })).toEqual({ text: '3 ready', warn: false });
  expect(mcpVerdict({ mcp: { total: 3, unhealthy: 0, disabled: 1 } }).text).toBe('3 ready · 1 off');
});

test('MCP sign-in needs you in amber and never reads as down', () => {
  expect(mcpVerdict({ mcp: { total: 3, unhealthy: 0, auth_required: 1 } }))
    .toEqual({ text: '1 needs sign-in', warn: true, tone: 'warn' });
  expect(mcpVerdict({ mcp: { total: 3, unhealthy: 2, auth_required: 1 } }))
    .toEqual({ text: '2 down · 1 needs sign-in', warn: true });
  // A summary from a backend without the field still reads as before.
  expect(mcpVerdict({ mcp: { total: 3, unhealthy: 0 } }).text).toBe('3 ready');
});

test('the artifacts verdict counts files and never colours', () => {
  expect(artifactsVerdict(0, 'ready').text).toBe('none yet');
  expect(artifactsVerdict(1, 'ready').text).toBe('1 file');
  expect(artifactsVerdict(3, 'ready')).toEqual({ text: '3 files', warn: false });
  expect(artifactsVerdict(0, 'loading').text).toBe('…');
});

test('Tasks → task → Move: back walks one level at a time to the root', () => {
  expect(panelPageParent('tasks')).toBe('root');
  expect(panelPageParent(taskPanelPage(12))).toBe('tasks');
  expect(panelPageParent(taskMovePanelPage(12))).toBe('task:12');
  expect(panelPageParent('taskNew')).toBe('tasks');

  openSessionPanel('A', taskMovePanelPage(12));
  const visited = [];
  for (let back = sessionPanelBack(sessionPanelSlice(store.get()).page); back; back = sessionPanelBack(sessionPanelSlice(store.get()).page)) {
    back();
    visited.push(sessionPanelSlice(store.get()).page);
  }
  expect(visited).toEqual(['task:12', 'tasks', 'root']);
  expect(sessionPanelSlice(store.get()).open).toBe(true);
});

test('task pages carry their id, are valid pages and are titled', () => {
  expect(parsePanelPage('taskMove:7')).toEqual({ kind: 'taskMove', id: 7 });
  expect(isPanelPage('task:7')).toBe(true);
  expect(isPanelPage('task:x')).toBe(false);
  expect(panelPageTitle('task:7')).toBe('Task');
  expect(panelPageTitle('taskMove:7')).toBe('Move to');
});

test('Waits for is a page after its task, and back returns to that task', async () => {
  const { taskDepsPanelPage } = await import('../data/session-panel.js');
  expect(isPanelPage(taskDepsPanelPage(12))).toBe(true);
  expect(panelPageParent(taskDepsPanelPage(12))).toBe('task:12');
  expect(panelPageTitle(taskDepsPanelPage(12))).toBe('Waits for');
  expect(panelPageParent('taskNewDeps')).toBe('taskNew');
  openSessionPanel('A', taskDepsPanelPage(12));
  sessionPanelBack(sessionPanelSlice(store.get()).page)();
  expect(sessionPanelSlice(store.get()).page).toBe('task:12');
});

test('Usage opened from the ring is a root page: no back, Escape closes', () => {
  toggleSessionPanel('A', 'usage');
  const view = sessionPanelView(store.get(), 'A');
  expect(view).toMatchObject({ open: true, page: 'usage', direct: true });
  expect(sessionPanelBack(view.page, view.direct)).toBe(null);
});

test('Usage reached from the open root keeps its back to the root', () => {
  openSessionPanel('A');
  toggleSessionPanel('A', 'usage');
  const view = sessionPanelView(store.get(), 'A');
  expect(view).toMatchObject({ page: 'usage' });
  expect(view.direct).toBeUndefined();
  expect(typeof sessionPanelBack(view.page, view.direct)).toBe('function');
  setSessionPanelPage('root');
  expect(sessionPanelView(store.get(), 'A').direct).toBeUndefined();
});

test('a direct Usage that is pushed past loses its directness; closing clears it', () => {
  openSessionPanel('A', 'usage');
  closeSessionPanel();
  openSessionPanel('A', 'mcp');
  expect(sessionPanelView(store.get(), 'A').direct).toBeUndefined();
});

test('the owner panel names the owner and its folder', () => {
  expect(ownerIdentity({ name: 'Moa', root: '/home/u/dev/moa/main' }, { title: 'x', cwd: '/y' })).toMatchObject({ name: 'Moa', base: 'main' });
  expect(ownerIdentity(null, { title: 'Winerim', cwd: '/srv/winerim' })).toMatchObject({ name: 'Winerim', base: 'winerim' });
});
