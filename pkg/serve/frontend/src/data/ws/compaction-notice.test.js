import { describe, it, expect } from 'bun:test';
import { normalizeHistory } from './history.js';
import { handleWsUserMessage } from './stream.js';
import { store, setState } from '../store.js';
import { projectStream } from '../stream-model.js';

describe('a stop hook feedback message', () => {
  it('reloads as a system line, never as a user bubble', () => {
    const rows = normalizeHistory([
      {
        role: 'user',
        msg_id: 's-1',
        timestamp: 1788359700,
        custom: { source: 'stop_hook', internal: true },
        content: [{ type: 'text', text: '[Stop hook feedback]\nrun go test first' }],
      },
    ]);

    expect(rows).toHaveLength(1);
    expect(rows[0]._type).toBe('system');
    expect(rows[0].systemType).toBe('stop_hook');
    expect(rows[0].text).toBe('↩ Stop hook: run go test first');
    expect(rows[0].role).toBeUndefined();
  });

  it('streams live as the same system line, never as a user bubble', () => {
    const id = 'test-stop-hook-live';
    const prev = store.get().sessions;
    setState({ sessions: { ...prev, [id]: { id, messages: [] } } });
    try {
      handleWsUserMessage(id, {
        msg_id: 's-live-1',
        timestamp: 1788359701,
        custom: { source: 'stop_hook', internal: true },
        content: [{ type: 'text', text: '[Stop hook feedback]\nfix lint errors' }],
      });
      const msgs = store.get().sessions[id].messages;
      expect(msgs).toHaveLength(1);
      expect(msgs[0]._type).toBe('system');
      expect(msgs[0].systemType).toBe('stop_hook');
      expect(msgs[0].text).toBe('↩ Stop hook: fix lint errors');
    } finally {
      setState({ sessions: prev });
    }
  });
});

// The compaction notice is written for the model, but the user reads the
// transcript: it is the reason the model stops mid-task to save work. Persisted
// (pkg/bus/treesync.go no longer hides it), it must come back as the discreet
// system line, never as words attributed to the user.
describe('a persisted compaction notice', () => {
  const rows = normalizeHistory([
    {
      role: 'user',
      msg_id: 'n-1',
      custom: { source: 'compaction_notice', internal: true },
      content: [{ type: 'text', text: '<system-reminder>close to the threshold</system-reminder>' }],
    },
  ]);

  it('reloads as a system line, not as a user turn', () => {
    expect(rows.length).toBe(1);
    expect(rows[0]._type).toBe('system');
    expect(rows[0].text).toContain('Context filling up');
  });

  it('keeps the raw system-reminder text out of the transcript', () => {
    expect(rows[0].text).not.toContain('system-reminder');
  });
});

// When it happened is what lets a session reopened hours later place the
// compaction against the surrounding work. The tree entry carries epoch
// seconds; the projection must not drop them on the way to the card.
describe('the compaction marker', () => {
  it('carries its timestamp through to the rendered block', () => {
    const rows = normalizeHistory([
      {
        role: 'session_event',
        msg_id: 'c-1',
        timestamp: 1788359520,
        custom: { type: 'compaction_marker', summary: 's', tokens_before: 307000, read_files: [], modified_files: [] },
        content: [{ type: 'text', text: 'compacted' }],
      },
    ]);
    expect(rows[0].timestamp).toBe(1788359520);

    const block = projectStream({ messages: rows, subagents: {} }).find(b => b.kind === 'compaction');
    expect(block.timestamp).toBe(1788359520);
  });
});

// A trim leaves the transcript intact — the outputs it elided are still there
// to read — so it renders as the same thin system line as the fill-up notice,
// never as a compaction card that would suggest the history was replaced.
describe('the trim marker', () => {
  it('renders as a system line carrying the server wording', () => {
    const rows = normalizeHistory([
      {
        role: 'session_event',
        msg_id: 't-1',
        timestamp: 1788359600,
        custom: { type: 'trim_marker', results: 42, tokens_removed: 180000 },
        content: [{ type: 'text', text: '✂ ~180K tokens freed from model context — compaction avoided' }],
      },
    ]);

    expect(rows).toHaveLength(1);
    expect(rows[0]._type).toBe('system');
    expect(rows[0].systemType).toBe('trim_marker');
    expect(rows[0]._msg_id).toBe('t-1');
    expect(rows[0].timestamp).toBe(1788359600);
    expect(rows[0].text).toContain('~180K tokens freed');
    expect(rows[0].text).toContain('compaction avoided');
    expect(projectStream({ messages: rows, subagents: {} }).some(b => b.kind === 'compaction')).toBe(false);
  });
});

// A run-limit reminder is moa talking to the agent: a thin system line, live
// and on reload, never the raw reminder under the user's name.
describe('a budget notice', () => {
  const notice = {
    role: 'user',
    msg_id: 'b-1',
    custom: { source: 'budget_notice', internal: true },
    content: [{ type: 'text', text: '<system-reminder>\nActive time: 7m30s of 10m used\n</system-reminder>' }],
  };

  it('reloads as a system line', () => {
    const rows = normalizeHistory([notice]);
    expect(rows).toHaveLength(1);
    expect(rows[0]._type).toBe('system');
    expect(rows[0].text).toContain('run limits');
    expect(rows[0].text).not.toContain('system-reminder');
  });

  it('streams live as the same system line', () => {
    const id = 'test-budget-notice-live';
    const prev = store.get().sessions;
    setState({ sessions: { ...prev, [id]: { id, messages: [] } } });
    try {
      handleWsUserMessage(id, { msg_id: 'b-live', custom: notice.custom, content: notice.content });
      const msgs = store.get().sessions[id].messages;
      expect(msgs).toHaveLength(1);
      expect(msgs[0]._type).toBe('system');
      expect(msgs[0].text).toBe(normalizeHistory([notice])[0].text);
    } finally {
      setState({ sessions: prev });
    }
  });
});
