// WebSocket streaming and run event handling.

import { wsState } from './shared.js';
import { store, setState, updateSession } from '../store.js';
import { markUnseen, acknowledgeVisibleLiveAttention } from './attention.js';
import { BUDGET_NOTICE_TEXT, COMPACTION_NOTICE_TEXT, parseSubagentNotification, skillForkLaunchRow, skillRow } from './history.js';
import { nextRunEpoch } from './init.js';
import { endOperation, isOwnOperation, restoreDiscarded } from '../steer-restore.js';

export function scheduleFlush() {
  if (wsState.flushScheduled) return;
  wsState.flushScheduled = true;
  requestAnimationFrame(flushDeltas);
}

export function flushDeltas() {
  wsState.flushScheduled = false;
  const state = store.get();

  const sessionIds = new Set([
    ...Object.keys(wsState.pendingTextDeltas),
    ...Object.keys(wsState.pendingThinkingDeltas),
    ...Object.keys(wsState.pendingToolDeltas),
    ...Object.keys(wsState.pendingToolCallArgs),
    ...Object.keys(wsState.pendingBashDeltas),
  ]);

  const patches = {};
  for (const id of sessionIds) {
    const sess = state.sessions[id];
    if (!sess) {
      delete wsState.pendingTextDeltas[id];
      delete wsState.pendingThinkingDeltas[id];
      delete wsState.pendingToolDeltas[id];
      delete wsState.pendingToolCallArgs[id];
      delete wsState.pendingBashDeltas[id];
      continue;
    }
    const patch = {};

    if (wsState.pendingTextDeltas[id]) {
      patch.streamingText = (sess.streamingText || '') + wsState.pendingTextDeltas[id];
      delete wsState.pendingTextDeltas[id];
    }

    if (wsState.pendingThinkingDeltas[id]) {
      patch.thinkingText = (sess.thinkingText || '') + wsState.pendingThinkingDeltas[id];
      delete wsState.pendingThinkingDeltas[id];
    }

    if (wsState.pendingToolDeltas[id]) {
      let messages = patch.messages || sess.messages;
      let changed = false;
      for (const [toolCallId, delta] of Object.entries(wsState.pendingToolDeltas[id])) {
        messages = messages.map(m => {
          if (m._type === 'tool_start' && m.tool_call_id === toolCallId) {
            changed = true;
            return { ...m, streamingResult: (m.streamingResult || '') + delta };
          }
          return m;
        });
      }
      if (changed) patch.messages = messages;
      delete wsState.pendingToolDeltas[id];
    }

    if (wsState.pendingToolCallArgs[id]) {
      let messages = patch.messages || sess.messages;
      let changed = false;
      for (const [toolCallId, args] of Object.entries(wsState.pendingToolCallArgs[id])) {
        messages = messages.map(m => {
          if (m._type === 'tool_start' && m.tool_call_id === toolCallId && m.status === 'generating') {
            changed = true;
            return { ...m, args };
          }
          return m;
        });
      }
      if (changed) patch.messages = messages;
      delete wsState.pendingToolCallArgs[id];
    }

    if (wsState.pendingBashDeltas[id]) {
      const subagents = { ...(patch.subagents || sess.subagents || {}) };
      for (const [jobId, pending] of Object.entries(wsState.pendingBashDeltas[id])) {
        const existing = subagents[pending.ownerAgentId || jobId];
        if (!existing) continue;
        const messages = existing.messages.map(m => m._type === 'tool_start' && m.tool_call_id === jobId
          ? { ...m, streamingResult: (m.streamingResult || '') + pending.delta }
          : m);
        subagents[pending.ownerAgentId || jobId] = {
          ...existing,
          messages,
        };
      }
      patch.subagents = subagents;
      delete wsState.pendingBashDeltas[id];
    }

    if (Object.keys(patch).length > 0) {
      patches[id] = patch;
    }
  }
  if (Object.keys(patches).length > 0) {
    const sessions = { ...state.sessions };
    for (const [id, patch] of Object.entries(patches)) {
      sessions[id] = { ...sessions[id], ...patch };
    }
    setState({ sessions });
  }
}

// --- WS event handlers ---

export function handleWsMessageStart(id) {
  delete wsState.pendingTextDeltas[id];
  delete wsState.pendingThinkingDeltas[id];
  delete wsState.materializedTextDuringMessage[id];
  if (!store.get().sessions[id]) return;
  updateSession(id, {
    streamingText: null,
    thinkingText: null,
  });
}

export function handleWsTextDelta(id, delta) {
  if (!store.get().sessions[id]) return;
  wsState.pendingTextDeltas[id] = (wsState.pendingTextDeltas[id] || '') + delta;
  scheduleFlush();
}

export function handleWsThinkingDelta(id, delta) {
  if (!store.get().sessions[id]) return;
  wsState.pendingThinkingDeltas[id] = (wsState.pendingThinkingDeltas[id] || '') + delta;
  scheduleFlush();
}

function stampMaterializedAssistant(messages, timestamp, source, msgId) {
  if (!timestamp) return messages;
  let next = messages;
  for (let i = messages.length - 1; i >= 0; i--) {
    const row = messages[i];
    if (row?.role === 'user' || row?._type === 'system') break;
    if (row?.timestamp) break;
    if (row?.role !== 'assistant' && !(row?._type === 'tool_start' && row.status === 'generating')) continue;
    if (next === messages) next = [...messages];
    next[i] = { ...row, timestamp, ...(source ? { provider_source: source, _msg_id: msgId || row._msg_id } : {}) };
  }
  return next;
}

export function handleWsMessageEnd(id, fullText, msgId = '', timestamp, source) {
  const pendingText = wsState.pendingTextDeltas[id] || '';
  delete wsState.pendingTextDeltas[id];
  delete wsState.pendingThinkingDeltas[id];
  const sess = store.get().sessions[id];
  if (!sess) {
    delete wsState.materializedTextDuringMessage[id];
    return;
  }

  if (msgId && sess.messages.some(m => m._msg_id === msgId)) {
    if (timestamp || source) {
      const messages = sess.messages.map(m => m._msg_id === msgId ? { ...m, ...(timestamp && !m.timestamp ? { timestamp } : {}), ...(source ? { provider_source: source } : {}) } : m);
      if (messages.some((m, i) => m !== sess.messages[i])) updateSession(id, { messages });
    }
    delete wsState.materializedTextDuringMessage[id];
    updateSession(id, { streamingText: null, thinkingText: null });
    return;
  }

  // fullText is authoritative: it repairs deltas dropped under bus
  // backpressure and clients that connected mid-message. When tool calls
  // already materialized part of the text, derive the remaining tail from
  // fullText (it concatenates all text blocks with no separator); if they
  // diverge — a delta was lost before materializing — fall back to the
  // streamed tail rather than duplicate text.
  const streamed = (sess.streamingText || '') + pendingText;
  const materialized = wsState.materializedTextDuringMessage[id] || '';
  let assistantText;
  if (!materialized) {
    assistantText = fullText || streamed;
  } else if (fullText && fullText.startsWith(materialized)) {
    assistantText = fullText.slice(materialized.length);
  } else {
    assistantText = streamed;
  }

  const patch = {
    streamingText: null,
    thinkingText: null,
  };
  const timestampedMessages = stampMaterializedAssistant(sess.messages, timestamp, source, msgId);
  if (timestampedMessages !== sess.messages) patch.messages = timestampedMessages;
  if (assistantText) {
    const msg = {
      role: 'assistant',
      _msg_id: msgId || undefined,
      ...(timestamp ? { timestamp } : {}),
	  ...(source ? { provider_source: source } : {}),
      content: [{ type: 'text', text: assistantText }],
    };
    patch.messages = [...timestampedMessages, msg];
  }

  delete wsState.materializedTextDuringMessage[id];
  updateSession(id, patch);
}

export function handleWsRunTokens(id, data) {
  updateSession(id, { runTokensUp: data.up || 0, runTokensDown: data.down || 0, runEpoch: nextRunEpoch(id) });
}


export function handleWsRunEnd(id, data = {}, seq = 0) {
  delete wsState.pendingTextDeltas[id];
  delete wsState.pendingThinkingDeltas[id];
  delete wsState.pendingToolDeltas[id];
  delete wsState.pendingToolCallArgs[id];
	delete wsState.pendingBashDeltas[id];
  delete wsState.pendingToolCallBuffers[id];
  delete wsState.materializedTextDuringMessage[id];

  // Mark any generating tools as cancelled.
  const sess = store.get().sessions[id];
  if (sess) {
    let changed = false;
    const messages = sess.messages.map(m => {
      if (m._type === 'tool_start' && m.status === 'generating') {
        changed = true;
        return { ...m, status: 'error', result: 'Run ended before execution' };
      }
      return m;
    });
    updateSession(id, {
      messages: changed ? messages : sess.messages,
      streamingText: null,
      thinkingText: null,
      // Do NOT clear pendingSteers here: a steer that arrived during the run's
      // last turn stays genuinely queued (it will be delivered on the next
      // run). The chip must reflect the truth and is removed only by a Steered
      // event (real consumption) or the authoritative reconnect snapshot.
      runningTool: null,
      compacting: false,
    });
  } else {
    updateSession(id, { streamingText: null, thinkingText: null, runningTool: null, compacting: false });
  }
  // The backend tracker marks only a non-cancelled, non-error RunEnded.
  // Errors were already marked by their StateChanged(error) event.
  if (data.cancelled || data.has_error || seq === 0) return;
  markUnseen(id, seq, sess?.state !== 'error');
  acknowledgeVisibleLiveAttention(id, seq);
}

// handleWsUserMessage renders a user prompt that started a new run on EVERY
// client, not just the one that issued it (another tab, or an external API
// client such as the voice app). Dedup is by MsgID, which the server shares
// with the message it appends to history: the sending tab already painted it
// optimistically under the same ID, and a reconnect snapshot may already
// contain it too.
export function handleWsUserMessage(id, data) {
	const sess = store.get().sessions[id];
	if (!sess || !data) return;
	const messages = sess.messages || [];
	if (data.msg_id && messages.some(m => m._msg_id === data.msg_id)) {
    if (data.timestamp) {
      const enriched = messages.map(m => m._msg_id === data.msg_id && !m.timestamp ? { ...m, timestamp: data.timestamp } : m);
      if (enriched.some((m, i) => m !== messages[i])) updateSession(id, { messages: enriched });
    }
    return;
  }
  const secretBatch = secretBatchFromMessage(data);
  // Notes of an API-key dispatch stay in the record but not in the conversation:
  // the status line says when the key is in use.
  if (data.custom?.type === 'provider_source_note') return;
  // The record of a minutes wake a Stop dropped: content-less, never drawn.
  if (data.custom?.source === 'voice_call' && data.custom.kind === 'minutes_wake_stopped') return;
  if (data.custom?.source === 'provider_wait') {
    updateSession(id, { messages: [...messages, { _type: 'system', _msg_id: data.msg_id,
      timestamp: data.timestamp, text: (data.content || []).filter(c => c.type === 'text').map(c => c.text).join('') || data.text || '' }] });
    return;
  }
  if (secretBatch) {
    updateSession(id, { messages: [...messages, {
      _type: 'secret_batch',
      _msg_id: data.msg_id || undefined,
      ...(data.timestamp ? { timestamp: data.timestamp } : {}),
      aliases: secretBatch,
    }] });
    return;
  }
  const content = Array.isArray(data.content) && data.content.length > 0
    ? data.content
    : [{ type: 'text', text: data.text || '' }];
  // Completion notifications are still delivered to the parent model as user
  // messages. The structured child lifecycle owns their presentation, though:
  // while its live/terminal job exists, rendering this envelope as another
  // user turn would duplicate the terminal outcome and diverge from reload.
	if (isStructuredSubagentNotification(sess, data.text || '')) return;
  // moa's own reminder, not something the user typed: same thin system line
  // the reloaded transcript shows, instead of a user turn full of markup.
  if (data.custom?.source === 'compaction_notice') {
    updateSession(id, { messages: [...messages, {
      _type: 'system',
      _msg_id: data.msg_id || undefined,
      ...(data.timestamp ? { timestamp: data.timestamp } : {}),
      text: COMPACTION_NOTICE_TEXT,
    }] });
    return;
  }
  if (data.custom?.source === 'budget_notice') {
    updateSession(id, { messages: [...messages, {
      _type: 'system',
      _msg_id: data.msg_id || undefined,
      ...(data.timestamp ? { timestamp: data.timestamp } : {}),
      text: BUDGET_NOTICE_TEXT,
    }] });
    return;
  }
  if (data.custom?.source === 'stop_hook') {
    const raw = content
      .filter(c => c.type === 'text' && typeof c.text === 'string')
      .map(c => c.text)
      .join('\n')
      .replace(/^\[Stop hook feedback\]\s*\n?/, '')
      .trim();
    updateSession(id, { messages: [...messages, {
      _type: 'system',
      systemType: 'stop_hook',
      _msg_id: data.msg_id || undefined,
      ...(data.timestamp ? { timestamp: data.timestamp } : {}),
      text: raw ? `↩ Stop hook: ${raw}` : '↩ Stop hook blocked completion',
    }] });
    return;
  }
  // A skill the user launched with /<name>: same launch row live and on reload.
  const forkRow = skillForkLaunchRow(data);
  if (forkRow) {
    updateSession(id, { messages: [...messages, forkRow] });
    return;
  }
  const inlineSkill = skillRow(data, content.filter(c => c.type === 'text').map(c => c.text).join(''));
  if (inlineSkill) {
    updateSession(id, { messages: [...messages, inlineSkill] });
    return;
  }
	const userMsg = {
    role: 'user',
    _msg_id: data.msg_id || undefined,
    ...(data.timestamp ? { timestamp: data.timestamp } : {}),
    content,
    custom: data.custom,
  };
	updateSession(id, { messages: [...messages, userMsg] });
}

export function handleWsSteer(id, data) {
	const sess = store.get().sessions[id];
	if (!sess) return;
	const messages = sess.messages || [];
  let steers = [...(sess.pendingSteers || [])];
  // Reconcile purely by authoritative ID. Steer IDs are minted client-side
  // before the chip appears, so every chip already has its final identity and
  // two queued messages with identical text never collapse into one chip. A
  // steer from another device carries an ID this client never had, so it just
  // appends the message without touching local chips.
  if (data.id) {
    steers = steers.filter(s => s.id !== data.id);
  }
  // Dedup the injected user message by MsgID: a non-atomic reconnect snapshot
  // may already contain it (the agent appended it to state before the cut),
  // and this Steered event (seq > cut) would otherwise add it a second time.
	const existingIndex = data.msg_id ? messages.findIndex(m => m._msg_id === data.msg_id) : -1;
	const already = existingIndex >= 0;
  const patch = { pendingSteers: steers.length > 0 ? steers : null };
  if (already && data.timestamp && !messages[existingIndex].timestamp) {
    patch.messages = messages.map((m, i) => i === existingIndex ? { ...m, timestamp: data.timestamp } : m);
  }
  // This client's own echo: it guessed the message would start a run, and it
  // went through the queue instead. The echo is the delivered message now, and
  // says so before the send's own answer can take it for a wrong guess.
  if (already && messages[existingIndex]._optimistic) {
    patch.messages = (patch.messages || messages).map((m, i) => i === existingIndex ? { ...m, _steer_id: data.id, _optimistic: false } : m);
  }
  if (!already) {
    const secretBatch = secretBatchFromMessage(data);
    if (secretBatch) {
      patch.messages = [...messages, {
        _type: 'secret_batch',
        _msg_id: data.msg_id || undefined,
        ...(data.timestamp ? { timestamp: data.timestamp } : {}),
        aliases: secretBatch,
      }];
      updateSession(id, patch);
      return;
    }
    // A steer with attachments arrives with its blocks (same projection as
    // user_message), so the delivered message shows its thumbnails live; a
    // text-only steer only carries text.
    const content = Array.isArray(data.content) && data.content.length > 0
      ? data.content
      : [{ type: 'text', text: data.text }];
    // A forked skill launched while the agent was busy arrives on this lane
    // (an internal steer), not as a user_message. Same row either way.
    const forkRow = skillForkLaunchRow(data);
    if (forkRow) {
      patch.messages = [...messages, forkRow];
      updateSession(id, patch);
      return;
    }
    const inlineSkill = skillRow(data, content.filter(c => c.type === 'text').map(c => c.text).join(''));
    if (inlineSkill) {
      patch.messages = [...messages, inlineSkill];
      updateSession(id, patch);
      return;
    }
    if (!isStructuredSubagentNotification(sess, data.text || '')) {
		const userMsg = {
      role: 'user',
      _msg_id: data.msg_id || undefined,
      _steer_id: data.id || undefined,
      ...(data.timestamp ? { timestamp: data.timestamp } : {}),
      content,
      custom: data.custom,
    };
		patch.messages = [...messages, userMsg];
    }
  }
  updateSession(id, patch);
}

export function secretBatchFromMessage(data) {
  if (data?.custom?.source === 'secret_batch') {
    return Array.isArray(data.custom.secret_aliases) ? data.custom.secret_aliases : [];
  }
  return null;
}

export function isStructuredSubagentNotification(session, text) {
  const notification = parseSubagentNotification(text);
  if (!notification?.jobId) return false;
  if (session?.subagents?.[notification.jobId]) return true;
  return (session?.messages || []).some(m =>
    m?._type === 'tool_start' && m.tool_call_id === `subagent-${notification.jobId}`,
  );
}

// Sidecar storage historically returns newest-first. Terminal cards are parent
// timeline entries, so restore them from their actual completion anchors, not
// reverse directory/list order. Unknown old timestamps stay after dated rows
// in their stable source order.
function chronologicalSubagentOutcomes(outcomes) {
  return [...(outcomes || [])].sort((a, b) => {
    const at = a?.finished_at_ms || 0;
    const bt = b?.finished_at_ms || 0;
    if (!at) return bt ? 1 : 0;
    if (!bt) return -1;
    return at - bt;
  });
}

// handleWsSteerQueued puts a message another party queued behind the running
// turn (a voice call's relay or question, an incoming event) in this client's queue, so it shows
// before the agent reads it. The steer event that delivers it carries the same
// ID and retires the line; it can overtake this frame, so a message already
// delivered under that ID is not queued again.
export function handleWsSteerQueued(id, data) {
  const sess = store.get().sessions[id];
  if (!sess || !data?.id) return;
  if ((sess.messages || []).some(m => m._steer_id === data.id)) return;
  const steers = sess.pendingSteers || [];
  if (steers.some(s => s.id === data.id)) return;
  updateSession(id, {
    pendingSteers: [...steers, {
      id: data.id, text: data.text || '', confirmed: true, non_recallable: !!data.non_recallable,
      // An event, scheduled run, other owner or report: listed by its label.
      ...(data.system ? { system: true, label: data.label || data.text || '' } : {}),
    }],
  });
}

// handleWsSteersRedirected marks queued messages as redirecting on every client
// of the session: one client asked for the whole queue to redirect, and the
// marker everywhere must say so rather than keep offering the gesture. Ids no
// longer queued (already read or recalled) are simply not found.
export function handleWsSteersRedirected(id, steerIds) {
  const sess = store.get().sessions[id];
  if (!sess?.pendingSteers || !Array.isArray(steerIds) || steerIds.length === 0) return;
  const marked = new Set(steerIds);
  let changed = false;
  const pendingSteers = sess.pendingSteers.map((s) => {
    if (!s || !marked.has(s.id) || s.redirect) return s;
    changed = true;
    return { ...s, redirect: true };
  });
  if (changed) updateSession(id, { pendingSteers });
}

// handleWsSteersCanceled clears the shared queue on every client when the
// queued (not yet delivered) steers were dropped (e.g. dequeued for editing).
// `opId` is the stop_id or recall_id the server echoes: when it is one of this
// client's, the chips may be the last copy of the text (the reply can come
// later, or never), so they go back to the composer first.
export function handleWsSteersCanceled(id, discardedSteerIDs, opId) {
  const sess = store.get().sessions[id];
  if (!sess || !sess.pendingSteers) return;
  if (Array.isArray(discardedSteerIDs)) {
    const discarded = new Set(discardedSteerIDs);
    if (isOwnOperation(opId)) {
      restoreDiscarded(id, discardedSteerIDs, sess.pendingSteers);
      endOperation(opId);
    }
    const pendingSteers = sess.pendingSteers.filter((steer) => !discarded.has(steer.id));
    updateSession(id, { pendingSteers: pendingSteers.length > 0 ? pendingSteers : null });
    return;
  }
  updateSession(id, { pendingSteers: null });
}

// handleWsCommandQueued adds a queued slash-command barrier to the shared queue
// on every client. The command was enqueued mid-run (policy = queue) and will
// run at the next idle point, preserving strict send order. Reconciled by ID:
// the client that issued it minted the ID for its optimistic chip, so this
