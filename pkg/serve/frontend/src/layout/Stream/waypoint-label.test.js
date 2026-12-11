import { expect, test } from 'bun:test';
import { projectStream } from '../../data/stream-model.js';
import { quoteAuthor, waypointLabel } from './waypoint-label.js';

const session = (messages) => ({ messages, subagents: [] });
const user = (text, extra = {}) => ({ role: 'user', content: [{ type: 'text', text }], timestamp: 1, ...extra });
const custom = { source: 'remote_mcp', client_name: 'Grok Bot' };

test('a remote MCP message reads "Via <client>"', () => {
  const [wp] = projectStream(session([user('deploy it', { custom })]));
  expect(wp.fromRemoteMCP).toEqual({ name: 'Grok Bot' });
  expect(waypointLabel(wp)).toBe('Via Grok Bot');
  expect(quoteAuthor(wp)).toBe('Via Grok Bot');
});

test('a remote MCP steer says so', () => {
  const [wp] = projectStream(session([user('wait', { custom, _steer_id: 's1' })]));
  expect(waypointLabel(wp)).toBe('Via Grok Bot — steer');
});

test('a client with no name falls back to Remote MCP', () => {
  const [wp] = projectStream(session([user('hi', { custom: { source: 'remote_mcp' } })]));
  expect(waypointLabel(wp)).toBe('Via Remote MCP');
});

test('ordinary and owner messages are unchanged', () => {
  const [plain] = projectStream(session([user('hi')]));
  expect(waypointLabel(plain)).toBeUndefined();
  expect(quoteAuthor(plain)).toBe('you');
  const [owner] = projectStream(session([user('hi', { custom: { source: 'owner', owner_name: 'Alpha' } })]));
  expect(waypointLabel(owner)).toBe('From the owner · Alpha');
});
