import { describe, test, expect } from 'bun:test';
import DOMPurify from 'dompurify';
import { sessionPanelView } from './session-panel.js';
import { selectLiveTrayAgents } from './stream-model.js';
import { rosterSessions } from './roster.js';
import {
  parseAssistantMarkdown,
  renderStreamingAssistantMarkdown,
  streamingHtml,
  renderAssistantMarkdownWithCaret,
} from './util/markdown.js';
import { wsState } from './ws/shared.js';
import { handleWsToolCallDelta, handleWsToolStart, handleWsToolEnd } from './ws/tools.js';
import { flushDeltas, handleWsRunEnd } from './ws/stream.js';
import { handleWsInit } from './ws/init.js';
import { store, setState } from './store.js';

describe('neon frontend streaming & selector optimizations', () => {
  test('sessionPanelView returns stable object references across unrelated store updates', () => {
    const closedA = sessionPanelView({ sessionPanel: { open: false, page: 'root', ownerSessionId: null } }, 's1');
    const closedB = sessionPanelView({ sessionPanel: { open: false, page: 'root', ownerSessionId: null } }, 's1');
    expect(closedA).toBe(closedB);
    expect(closedA).toEqual({ open: false, page: 'root' });

    const slice = { open: true, page: 'tasks', ownerSessionId: 's1', direct: true };
    const openA = sessionPanelView({ sessionPanel: slice, tick: 1 }, 's1');
    const openB = sessionPanelView({ sessionPanel: slice, tick: 2 }, 's1');
    expect(openA).toBe(openB);
    expect(openA).toEqual({ open: true, page: 'tasks', direct: true });

    const otherPane = sessionPanelView({ sessionPanel: slice }, 's2');
    expect(otherPane).toBe(closedA);
  });

  test('selectLiveTrayAgents preserves array identity across streaming token updates', () => {
    const messages = [{ _type: 'user', text: 'hi' }];
    const subagents = {
      j1: { jobId: 'j1', async: true, status: 'running', task: 'audit backend' },
    };
    const owners = [];
    const roster = {};

    const s1 = { id: 'sess-1', messages, subagents, streamingText: 'a' };
    const s2 = { id: 'sess-1', messages, subagents, streamingText: 'ab' };

    const a = selectLiveTrayAgents(s1, roster, owners);
    const b = selectLiveTrayAgents(s2, roster, owners);
    expect(a).toHaveLength(1);
    expect(b).toBe(a);

    const emptyA = selectLiveTrayAgents({ id: 'sess-empty', messages: [], subagents: {} }, roster, owners);
    const emptyB = selectLiveTrayAgents({ id: 'sess-empty', messages: [], subagents: {} }, roster, owners);
    expect(emptyA).toHaveLength(0);
    expect(emptyB).toBe(emptyA);
  });

  test('rosterSessions ignores runTokens updates and detects key-name swaps with undefined values', () => {
    const base = { s1: { id: 's1', state: 'running', runTokensUp: 10, runTokensDown: 20, runEpoch: 1 } };
    const r1 = rosterSessions(base);
    const r2 = rosterSessions({
      s1: { id: 's1', state: 'running', runTokensUp: 99, runTokensDown: 120, runEpoch: 2 },
    });
    expect(r2).toBe(r1);

    const r3 = rosterSessions({ s1: { id: 's1', state: 'running', a: undefined } });
    const r4 = rosterSessions({ s1: { id: 's1', state: 'running', b: undefined } });
    expect(r4).not.toBe(r3);
  });

  test('parseAssistantMarkdown matches with and without Book delta; renderStream handles CRLF incrementally', () => {
    const plain = 'Hello **world**\n\n- one\n- two';
    expect(parseAssistantMarkdown(plain)).toContain('<strong>world</strong>');
    expect(parseAssistantMarkdown(plain)).not.toContain('zl-book-delta');

    const withDelta = 'Summary.\n\n## Book delta\n- none\n';
    const html = parseAssistantMarkdown(withDelta);
    expect(html).toContain('zl-book-delta');
    expect(html).toContain('<li>none</li>');

    // CRLF text must still commit stable prefixes incrementally and match full render.
    const origSanitize = DOMPurify.sanitize;
    DOMPurify.sanitize = (s) => s;
    try {
      const crlf = 'First paragraph.\r\n\r\nSecond paragraph.\r\n\r\nThird';
      const frame = renderStreamingAssistantMarkdown(crlf);
      expect(frame.stable.length).toBeGreaterThan(0);
      expect(streamingHtml(frame)).toBe(renderAssistantMarkdownWithCaret(crlf.replace(/\r\n/g, '\n')));
    } finally {
      DOMPurify.sanitize = origSanitize;
    }
  });

  test('handleWsToolCallDelta batches args through flushDeltas and yields to handleWsToolStart', () => {
    const origRAF = globalThis.requestAnimationFrame;
    const origSessions = store.get().sessions;
    globalThis.requestAnimationFrame = () => 1;
    try {
      wsState.flushScheduled = false;
      delete wsState.pendingToolCallArgs['s-batch'];
      setState({
        sessions: {
          ...origSessions,
          's-batch': {
            id: 's-batch',
            messages: [{ _type: 'tool_start', tool_call_id: 'tc1', tool_name: 'write', status: 'generating', args: {} }],
          },
        },
      });

      handleWsToolCallDelta('s-batch', { tool_call_id: 'tc1', args: { content: 'part1' } });
      handleWsToolCallDelta('s-batch', { tool_call_id: 'tc1', args: { content: 'part1+part2' } });
      // Not applied synchronously before RAF flush.
      expect(store.get().sessions['s-batch'].messages[0].args).toEqual({});

      flushDeltas();
      expect(store.get().sessions['s-batch'].messages[0].args).toEqual({ content: 'part1+part2' });

      // If tool_start arrives while a delta is buffered, stale buffered args must not overwrite it on flush.
      handleWsToolCallDelta('s-batch', { tool_call_id: 'tc1', args: { content: 'stale' } });
      handleWsToolStart('s-batch', { tool_call_id: 'tc1', tool_name: 'write', args: { content: 'final' } });
      expect(wsState.pendingToolCallArgs['s-batch']).toBeUndefined();
      flushDeltas();
      expect(store.get().sessions['s-batch'].messages[0].args).toEqual({ content: 'final' });

      // flushDeltas must not overwrite args once a tool is no longer in 'generating' status.
      wsState.pendingToolCallArgs['s-batch'] = { tc1: { content: 'late' } };
      flushDeltas();
      expect(store.get().sessions['s-batch'].messages[0].args).toEqual({ content: 'final' });

      // handleWsToolEnd, handleWsRunEnd, and handleWsInit all clear pendingToolCallArgs.
      wsState.pendingToolCallArgs['s-batch'] = { tc1: { content: 'end' } };
      handleWsToolEnd('s-batch', { tool_call_id: 'tc1', result: 'ok' });
      expect(wsState.pendingToolCallArgs['s-batch']).toBeUndefined();

      wsState.pendingToolCallArgs['s-batch'] = { tc1: { content: 'runend' } };
      handleWsRunEnd('s-batch', {});
      expect(wsState.pendingToolCallArgs['s-batch']).toBeUndefined();

      wsState.pendingToolCallArgs['s-batch'] = { tc1: { content: 'init' } };
      handleWsInit('s-batch', { state: 'idle', messages: [] });
      expect(wsState.pendingToolCallArgs['s-batch']).toBeUndefined();
    } finally {
      wsState.flushScheduled = false;
      delete wsState.pendingToolCallArgs['s-batch'];
      setState({ sessions: origSessions });
      globalThis.requestAnimationFrame = origRAF;
    }
  });

  test('onOnline restarts session and usage pollers after superseding a short return probe', async () => {
    const appSrc = await Bun.file(new URL('../app.jsx', import.meta.url)).text();
    const onOnlineBody = appSrc.slice(appSrc.indexOf('const onOnline = () => {'), appSrc.indexOf('window.addEventListener("online", onOnline)'));
    expect(onOnlineBody).toContain('returns++');
    expect(onOnlineBody).toContain('startPolling()');
    expect(onOnlineBody).toContain('startUsagePolling()');
  });
});
