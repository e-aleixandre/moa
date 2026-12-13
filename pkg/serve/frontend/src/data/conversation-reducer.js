// conversation-reducer.js — pure conversation state transitions.
//
// These functions turn a stream of (already-parsed) conversation events into
// a message list, WITHOUT touching the global store or producing side effects
// (no notifications, no flashing). They operate on a plain "target" object:
//
//   { messages: [], streamingText: string|null, thinkingText: string|null }
//
// plus a per-target "buffers" object used to stitch streaming state across
// events (materialized text, buffered tool-call args). The session handlers
// and the subagent handlers share these so a subagent's transcript renders
// exactly like the main conversation.
//
// Each reducer mutates `target`/`buffers` in place and returns `target`.
// Callers are responsible for persisting the result (e.g. updateSession) and
// for any batching of high-frequency deltas.

import { toolImageRefs } from './util/tool-images.js';
import { BUDGET_NOTICE_TEXT, COMPACTION_NOTICE_TEXT } from './ws/history.js';

export function newBuffers() {
  return {
    materializedText: '', // text already flushed into a message this turn
    toolCallArgs: {},      // toolCallId → args, buffered before tool_call_start
  };
}

export function ensureTarget(target) {
  if (!target) return { messages: [], streamingText: null, thinkingText: null };
  if (!Array.isArray(target.messages)) target.messages = [];
  return target;
}

export function reduceMessageStart(target, buffers) {
  target = ensureTarget(target);
  target.streamingText = null;
  target.thinkingText = null;
  buffers.materializedText = '';
  return target;
}

export function reduceTextDelta(target, buffers, delta) {
  target = ensureTarget(target);
  if (delta) target.streamingText = (target.streamingText || '') + delta;
  return target;
}

export function reduceThinkingDelta(target, buffers, delta) {
  target = ensureTarget(target);
  if (delta) target.thinkingText = (target.thinkingText || '') + delta;
  return target;
}

function stampMaterializedAssistant(messages, timestamp, source, msgID) {
  if (!timestamp) return messages;
  let next = messages;
  for (let i = messages.length - 1; i >= 0; i--) {
    const row = messages[i];
    if (row?.role === 'user' || row?._type === 'system') break;
    if (row?.timestamp) break;
    if (row?.role !== 'assistant' && !(row?._type === 'tool_start' && row.status === 'generating')) continue;
    if (next === messages) next = [...messages];
    next[i] = { ...row, timestamp, ...(source ? { provider_source: source, _msg_id: msgID || row._msg_id } : {}) };
  }
  return next;
}

// reduceToolCallStart materializes any pending streaming text into a message
// (to keep chronological order) then appends a generating tool block.
export function reduceToolCallStart(target, buffers, data) {
  target = ensureTarget(target);

  // If a block already exists for this tool call, only advance from generating.
  const existingIdx = target.messages.findIndex(
    m => m._type === 'tool_start' && m.tool_call_id === data.tool_call_id,
  );
  if (existingIdx >= 0) {
    const existing = target.messages[existingIdx];
    if (existing.status === 'generating') {
      target.messages = target.messages.map((m, i) =>
        i === existingIdx ? { ...m, tool_name: data.tool_name } : m);
    }
    return target;
  }

  const textToMaterialize = target.streamingText || '';
  if (textToMaterialize) {
    target.messages = [...target.messages, {
      role: 'assistant',
      content: [{ type: 'text', text: textToMaterialize }],
    }];
    target.streamingText = null;
    buffers.materializedText = (buffers.materializedText || '') + textToMaterialize;
  }
  if (target.thinkingText) target.thinkingText = null;

  const buffered = buffers.toolCallArgs[data.tool_call_id];
  target.messages = [...target.messages, {
    _type: 'tool_start',
    tool_call_id: data.tool_call_id,
    tool_name: data.tool_name,
    args: buffered || {},
    status: 'generating',
    result: null,
  }];
  if (buffered) delete buffers.toolCallArgs[data.tool_call_id];
  return target;
}

export function reduceToolCallDelta(target, buffers, data) {
  target = ensureTarget(target);
  const idx = target.messages.findIndex(
    m => m._type === 'tool_start' && m.tool_call_id === data.tool_call_id,
  );
  if (idx >= 0) {
    target.messages = target.messages.map((m, i) =>
      i === idx ? { ...m, args: data.args } : m);
  } else {
    buffers.toolCallArgs[data.tool_call_id] = data.args;
  }
  return target;
}

export function reduceToolStart(target, buffers, data) {
  target = ensureTarget(target);
  const existingIdx = target.messages.findIndex(
    m => m._type === 'tool_start' && m.tool_call_id === data.tool_call_id,
  );
  if (existingIdx >= 0) {
    target.messages = target.messages.map((m, i) =>
      i === existingIdx
        ? { ...m, tool_name: data.tool_name, args: data.args, start_line: data.start_line, status: 'running' }
        : m);
    return target;
  }
  target.messages = [...target.messages, {
    _type: 'tool_start',
    tool_call_id: data.tool_call_id,
    tool_name: data.tool_name,
    args: data.args,
    start_line: data.start_line,
    status: 'running',
    result: null,
  }];
  return target;
}

export function reduceToolUpdate(target, buffers, data) {
  target = ensureTarget(target);
  target.messages = target.messages.map(m => {
    if (m._type === 'tool_start' && m.tool_call_id === data.tool_call_id) {
      return { ...m, streamingResult: (m.streamingResult || '') + data.delta };
    }
    return m;
  });
  return target;
}

export function reduceToolEnd(target, buffers, data, extractNote) {
  target = ensureTarget(target);
  const nextStatus = data.rejected === true
    ? 'rejected'
    : (data.is_error ? 'error' : 'done');
  const note = extractNote ? extractNote(data.result, data.rejected === true) : null;
  target.messages = target.messages.map(m => {
    if (m._type === 'tool_start' && m.tool_call_id === data.tool_call_id) {
      return { ...m, status: nextStatus, result: data.result, images: toolImageRefs(data.images), streamingResult: null, note, ...(data.patch_files ? { patchFiles: data.patch_files } : {}) };
    }
    return m;
  });
  return target;
}

// reduceMessageEnd finalizes the assistant message. fullText is authoritative
// (repairs deltas dropped under backpressure). When tool calls already
// materialized part of the text, derive the remaining tail from fullText; if
// they diverge, fall back to the streamed tail rather than duplicate.
//
// NOTE: buffers.materializedText is a string (possibly ""). Storing a boolean
// here would break startsWith/slice — a fullText starting with "true" would be
// silently truncated. Keep it a string.
//
// msgID, when the server sends one, becomes the row's identity, so a
// transcript later fetched over REST can recognize this same message instead
// of appending a second copy of it.
export function reduceMessageEnd(target, buffers, fullText, msgID, timestamp, source) {
  target = ensureTarget(target);
  // Stamping gives live prose and tools the same ID. Only a pre-existing
  // assistant row can be the hydrated copy to complete in place.
  const existingIdx = msgID
    ? target.messages.findIndex(m => m.role === 'assistant' && m._msg_id === msgID)
    : -1;
  target.messages = stampMaterializedAssistant(target.messages, timestamp, source, msgID);
  const streamed = target.streamingText || '';
  const materialized = buffers.materializedText || '';
  let assistantText;
  if (!materialized) {
    assistantText = fullText || streamed;
  } else if (fullText && fullText.startsWith(materialized)) {
    assistantText = fullText.slice(materialized.length);
  } else {
    assistantText = streamed;
  }
  target.streamingText = null;
  target.thinkingText = null;
  // A hydration that overlapped this turn already spliced the server's copy of
  // it into the transcript. That copy is the same message (msg_id is what says
  // so), but it is not necessarily the same TEXT: the REST projection caps
  // text at a byte budget and flags it truncated, while fullText here is
  // authoritative. So this is an update by identity, not a discard: the single
  // existing row keeps its position and receives the complete live text.
  if (existingIdx >= 0) {
    // With text already materialized by a tool call, assistantText is only the
    // remaining tail of this turn, so the whole row is fullText when we have
    // it; otherwise keep what is already rendered rather than shortening it.
    const complete = materialized ? (fullText || '') : assistantText;
    if (complete) {
      target.messages = target.messages.map((m, i) => (
        i === existingIdx ? {
          ...m,
          content: [{ type: 'text', text: complete }],
          ...(timestamp && !m.timestamp ? { timestamp } : {}),
		  ...(source ? { provider_source: source } : {}),
        } : m
      ));
    }
    buffers.materializedText = '';
    return target;
  }
  if (assistantText) {
    target.messages = [...target.messages, {
      role: 'assistant',
      ...(msgID ? { _msg_id: msgID } : {}),
      ...(timestamp ? { timestamp } : {}),
	  ...(source ? { provider_source: source } : {}),
      content: [{ type: 'text', text: assistantText }],
    }];
  }
  buffers.materializedText = '';
  return target;
}

export function reduceRunEnd(target, buffers) {
  target = ensureTarget(target);
  target.messages = target.messages.map(m => {
    if (m._type === 'tool_start' && m.status === 'generating') {
      return { ...m, status: 'error', result: 'Run ended before execution' };
    }
    return m;
  });
  target.streamingText = null;
  target.thinkingText = null;
  buffers.materializedText = '';
  return target;
}

// reduceSteer appends a steer that the agent has taken into its context as the
// user message it is. Without this a message steered into a RUNNING subagent
// stayed invisible until the transcript was refetched, even though the server
// had accepted, queued and delivered it.
//
// Deduplicated by msg_id: the same message can arrive both live and again in a
// snapshot, and the id is what makes them the same message (the text is not —
// the same words are often sent more than once).
export function reduceSteer(target, data) {
  target = ensureTarget(target);
  const msgID = data.msg_id || undefined;
  const existingIdx = msgID ? target.messages.findIndex(m => m._msg_id === msgID) : -1;
  if (existingIdx >= 0) {
    if (data.timestamp && !target.messages[existingIdx].timestamp) {
      target.messages = target.messages.map((m, i) => i === existingIdx ? { ...m, timestamp: data.timestamp } : m);
    }
    return target;
  }
  const content = Array.isArray(data.content) && data.content.length > 0
    ? data.content
    : [{ type: 'text', text: data.text }];
  target.messages = [...target.messages, {
    role: 'user',
    _msg_id: msgID,
    _steer_id: data.id || undefined,
    ...(data.timestamp ? { timestamp: data.timestamp } : {}),
    content,
    custom: data.custom,
  }];
  return target;
}

// reduceUserMessage appends a user-role message that the agent has just taken
// into its history (user_message). For a subagent this is how the delegated
// task becomes visible from the very first frame: the backend announces it
// from the point it reaches the child's transcript, so a client watching
// before the child's first message_end no longer has to wait for a reconnect
// snapshot to learn what was delegated.
//
// Deduplicated by msg_id, like reduceSteer: the same message also arrives in
// the REST backfill and in an init snapshot, and the id — not the text — is
// what makes them the same message.
export function reduceUserMessage(target, data) {
  target = ensureTarget(target);
  const msgID = data.msg_id || undefined;
  const existingIdx = msgID ? target.messages.findIndex(m => m._msg_id === msgID) : -1;
  if (existingIdx >= 0) {
    if (data.timestamp && !target.messages[existingIdx].timestamp) {
      target.messages = target.messages.map((m, i) => i === existingIdx ? { ...m, timestamp: data.timestamp } : m);
    }
    return target;
  }
  // moa's own reminders ride as user messages but are not the user's words:
  // the same thin system line the session view shows.
  const notice = { budget_notice: BUDGET_NOTICE_TEXT, compaction_notice: COMPACTION_NOTICE_TEXT }[data.custom?.source];
  if (notice) {
    target.messages = [...target.messages, { _type: 'system', _msg_id: msgID,
      ...(data.timestamp ? { timestamp: data.timestamp } : {}), text: notice }];
    return target;
  }
  if (data.custom?.source === 'provider_wait') {
    target.messages = [...target.messages, { _type: 'system', _msg_id: msgID, timestamp: data.timestamp,
      text: (data.content || []).filter(c => c.type === 'text').map(c => c.text).join('') || data.text || '' }];
    return target;
  }
  const content = Array.isArray(data.content) && data.content.length > 0
    ? data.content
    : [{ type: 'text', text: data.text }];
  target.messages = [...target.messages, {
    role: 'user',
    _msg_id: msgID,
    ...(data.timestamp ? { timestamp: data.timestamp } : {}),
    content,
    custom: data.custom,
  }];
  return target;
}

// applyNestedEvent routes one nested WS event ({type, data}) to the right
// reducer for a target. Used by the subagent handlers, where events arrive
// wrapped inside subagent_event. Returns the updated target.
export function applyNestedEvent(target, buffers, evt, extractNote) {
  const data = evt.data || {};
  switch (evt.type) {
    case 'message_start': return reduceMessageStart(target, buffers);
    case 'text_delta':    return reduceTextDelta(target, buffers, data.delta);
    case 'thinking_delta':return reduceThinkingDelta(target, buffers, data.delta);
    case 'message_end':   return reduceMessageEnd(target, buffers, data.text, data.msg_id, data.timestamp, data.provider_source);
    case 'tool_call_start':return reduceToolCallStart(target, buffers, data);
    case 'tool_call_delta':return reduceToolCallDelta(target, buffers, data);
    case 'tool_start':    return reduceToolStart(target, buffers, data);
    case 'tool_update':   return reduceToolUpdate(target, buffers, data);
    case 'tool_end':      return reduceToolEnd(target, buffers, data, extractNote);
    case 'run_end':       return reduceRunEnd(target, buffers);
    case 'steer':         return reduceSteer(target, data);
    case 'user_message':  return reduceUserMessage(target, data);
    default:              return ensureTarget(target);
  }
}
