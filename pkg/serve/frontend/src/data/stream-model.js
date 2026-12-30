// stream-model.js — PURE projection from the data-engine message model to the
// ordered list of BLOCKS the Studio frontend renders. No preact, no JSX, no
// components, no store: it takes the plain `session` object (as produced by the
// ws-handlers / conversation-reducer) and returns a serializable array. This is
// the single place that decides how tool calls group into ledgers, how live
// subagents become a fanout, and how live async bash jobs become background
// strips. Everything downstream consumes this contract, so the
// grouping rules live here — isolated and exhaustively tested.
//
// ── OUTPUT CONTRACT (array of plain objects, each with a `kind`) ─────────────
//
//   { kind:'system', text }
//       A system line (clear/compact/branch/goal marker, or the truncation
//       notice "Older messages…"). Rendered as a thin separator. A system line
//       closes the current assistant turn: assistant content after it starts a
//       fresh document.
//
//   { kind:'compaction', id, summary, tokensBefore, readFiles, modifiedFiles }
//       A durable context-compaction tree event. Its id is derived from the
//       entry msg_id (plus an ordinal only if malformed history repeats it),
//       never from the transcript index, so an expandable card retains state
//       while earlier history is loaded.
//
//   { kind:'event', id, source, title, body, time, steer, autorun }
//       wake-on-event: an external event delivered into this conversation. It
//       arrives as a user-role message carrying `custom.source === 'event'`,
//       and it gets its OWN block instead of a waypoint: a waypoint means the
//       owner spoke, and nobody did. Its id follows the msg_id like the
//       compaction card's, so the collapsed body survives loading older
//       history.
//
//   { kind:'voice_minutes', id, callId, time, text, minutes, attachments }
//       The record a call left at hangup (custom.kind 'minutes'): Decided,
//       Passed and Still open, with transcript.md attached. Its wake
//       (kind 'minutes_wake') is the model's input and draws nothing.
//
//   { kind:'voice_call', id, callId, time, exchanges:[{ id, voiceKind?, question, answer, time, streaming? }] }
//       voiceKind 'relay' is a request the call passed on (question holds the
//       voice model's summary; the session's work after it is not absorbed),
//       'brief' the call asking for a brief; absent, a question.
//       One voice call, with every question the delegate asked this session and
//       the answer this session gave. The question arrives as a user-role
//       message carrying `custom.source === 'voice_call'` (the only role the
//       model can receive it in), so it would otherwise read as something the
//       owner typed — which is exactly the thing a conversation reopened days
//       later must not believe. Consecutive questions sharing `custom.call_id`
//       EXTEND this block: one call is one block, not one per question. The
//       assistant prose that follows a question, up to the next user message,
//       is absorbed as that exchange's answer; tool activity is not, so a
//       session that had to work for its answer still shows its ledger.
//       An answer still being written streams into the exchange it belongs to
//       (`streaming:true`) instead of opening a document: otherwise the owner
//       reads it as ordinary conversation prose and then watches it jump into
//       this block when the message settles — live and cold disagreeing about
//       whose words those are.
//
//   { kind:'waypoint', time, text, msgId?, attachments? }
//       A user turn. `text` is the joined text of the user message. `time` is
//       the message's `timestamp` when present (else undefined — we never
//       invent one). It is epoch SECONDS, the shape core.Message travels in;
//       data/util/clock.js is what turns it into an hour.
//       `attachments` is the list of non-text content items (images/files),
//       passed through untouched so a photo message renders as an attachment
//       instead of breaking. `msgId` is the server's message id, which is also
//       the session-tree entry id (session/tree.go Append sets `e.ID` from
//       `Message.MsgID`) — i.e. exactly the `entry_id` the branch API takes, so
//       a waypoint can offer "rewind here" without any lookup. Absent for
//       messages that arrived without one; the affordance just doesn't render.
//
//   { kind:'document', blocks:[...] }        // a FINISHED assistant turn
//   { kind:'streaming', blocks:[...] }       // the LIVE assistant turn
//       One assistant turn = everything the assistant produced between one user
//       message (or the start) and the next user message. A `document` also
//       carries `time`: the latest timestamp in the turn, i.e. when it ENDED,
//       which is what the turn foot stamps. A `streaming` turn has not ended,
//       so it has no foot and needs no time. `blocks` is the
//       assistant's prose and activity INTERLEAVED IN ORDER. A turn is
//       `streaming` when there is live output at the
//       tail: session.streamingText, session.thinkingText, a trailing
//       tool_start still in status generating/running, or live subagents/bash
//       jobs in session.subagents. Otherwise it is a `document`. Sub-block
//       types:
//
//         { type:'prose', text }
//             A run of assistant markdown text (raw; markdown rendered downstream).
//
//         (thinking is intentionally NOT projected — see the live-work section
//          below: it streams then vanishes on turn end, so we don't draw it.)
//
//         { type:'ledger', rows:[...] }
//             A batch of CONSECUTIVE tool calls (no prose between them). Each
//             row matches the ActivityLedger row prop shape:
//               { tool, arg:{text,detail}|string, out, status:'ok'|'err'|'warn'|'unknown',
//                 body?, id, live?, startedAt? }
//             `id` is the tool_call_id (stable key). `status` maps
//             done→ok, error→err, rejected→warn, running/generating→ok.
//             `live:true` marks each running/generating call, even if a
//             later sibling already finished (see toLedgerRow). `startedAt` is
//             the ms epoch the tool call started (ws-handlers.js), used for
//             the live row's elapsed timer — the "Tail" direction (B) of
//             TOOLCALLS-ALT-SPEC-FABLE.md.
//
//         { type:'diff', filename, diffText, startLine }
//             A full-width diff for an edit that carries a REAL unified diff
//             (headers ---/+++/@@). Emitted as a SIBLING after the ledger so
//             ConversationStream can fuse each diff into its edit row.
//             Consecutive tools, including edits with diffs, stay in ONE ledger.
//             Edits WITHOUT a server unified diff emit no diff block.
//
//         { type:'file', file:{name,size,mime,url} }
//             A full-width download card for a FINISHED send_file call whose
//             result ends in a valid JSON file descriptor (see
//             data/util/file-card.js#parseFileCardData). Its generic tool row
//             is omitted; it closes a preceding ledger and is emitted in its
//             chronological place. A send_file call that errored keeps its raw
//             ledger text instead (no file block).
//
//         { type:'fanout', task?, agents:[...] }
//             2+ LIVE subagents running in parallel right now. Matches the
//             FanoutBlock prop shape; each agent:
//               { id, name, accent, state:'running', action?, time? }
//             (`id`=jobId key, `accent` cycles the palette, `result`/
//             `resultDesc` only apply to done agents, which come from messages,
//             not here — so live fanout agents are always 'running').
//
// ── GROUPING DECISIONS (documented, see report) ─────────────────────────────
//   • Consecutive tool calls → one ledger; the first prose after them closes it.
//   • One turn = user→next user; all assistant output in between = one document.
//   • TERMINATED subagents/bash are already pushed into session.messages (by
//     handleWsSubagentComplete / handleWsBashComplete) as tool_start rows in
//     their real chronological position, so they flow through the normal ledger
//     pipeline — no special-casing, no fanout invented for sequential work.
//   • Only LIVE subagents/bash (status running/cancelling) are read from
//     session.subagents; they have no message yet. SYNC/ASYNC split (async in
//     the dock, sync inline — see the report): a SYNC subagent (async===false)
//     blocks the conversation, so it joins this turn's delegation block like a
//     terminated one; an ASYNC subagent, and ALL bash (kind:'bash' is always
//     async background work), never appear inline — they only surface through
//     liveTrayAgents() for the LiveBar. There is NO `background` block: async
//     bash lives in the dock permanently, never as a loose inline strip. Anything
//     whose job_id already appears in messages is skipped (dedup — completed
//     entries also linger in the map).
//   • Edit diff = sibling block after the ledger (full width), only for real
//     unified diffs; never a fallback that renders empty.
//   • Per-message `timestamp` IS reliable (epoch seconds, set by the server on
//     append), but date separators are still not emitted: the turn foot and the
//     waypoint gutter carry the time where it is read, and a `tick` row between
//     turns would be a third place saying the same thing.

const SYSTEM_REMINDER = /^\s*<system-reminder>([\s\S]*)<\/system-reminder>\s*$/;
// The text inside a message that is wholly a <system-reminder>, else null.
export function systemReminderBody(text) {
  const m = SYSTEM_REMINDER.exec(text || '');
  if (!m || m[1].includes('<system-reminder>')) return null;
  return m[1].trim();
}

import { containChatErrors, reportChatError } from './chat-error.js';
import { unwrapMoaMcpRow } from './util/mirror-mcp.js';
import { callBlockModel } from './call-requests-model.js';
import {
  toolInputLine,
  toolPath,
  secretToolLabel,
  secretToolOrigin,
  toolPreview,
  bookWrites,
  shortModel,
  modelCodename,
  idleWithBackgroundJobs,
} from './util/format.js';
import { formatElapsed } from './util/activity.js';
import { splitAskResponder, answererLabel } from './ask-user-machine.js';
import { parseHistoryResult, historyOut } from './history-result.js';
import { parseFileCardData } from './util/file-card.js';
import { parseUnifiedDiff } from './util/unified-diff.js';
import { toolMessage, messagePreview, subagentTaskLine } from './util/message-tools.js';
import { converseResultThread } from './util/converse-result.js';
import { ackOf, toolPhrase, taskTitleGiven, taskTitleIn } from './util/tool-phrase.js';
import { parseReports } from './util/owner-report.js';
import { parseHeartbeat } from './util/heartbeat.js';
import { stripDecoration } from './util/owner-message.js';

export const LIVE_FULL_MAX_LINES = 400;
export const LIVE_FULL_MAX_CHARS = 20000;

// Fanout accent palette, cycled by agent index (see FanoutBlock.css). Exported
// so the SubagentView assigns the SAME accent a subagent had in the fanout
// (single source of truth for the sky/teal/mauve identity) instead of inventing
// its own palette.
export const FANOUT_ACCENTS = ['sky', 'teal', 'mauve', 'peach', 'blue', 'lavender'];

// projectStream is the single entry point. Given the store's `session` object
// it returns the ordered block array described in the contract above. It never
// mutates the input.
// A block ID built from a message's position, not its identity. A prepend
// shifts every index, so the same ID then names a different block: anchoring
// scroll to one of these silently moves the reader to unrelated content.
export const unstableBlockIDs = new Set();

export function isStableBlockID(id) {
  return !!id && !unstableBlockIDs.has(id);
}

// turnFinalResponse — what the turn foot's copy puts on the clipboard.
//
// The rule the owner set: "solo el último de sus mensajes, lo que sería la
// response final, no todo". A turn is prose, tool rows, more prose, maybe a
// fence. What is copied is the LAST RUN OF WORDS: the prose that comes after
// the last tool row. Everything before it is the work of getting there, and
// the work already has its own rows with their own detail.
//
// A turn that ends in a tool row has no closing prose, so its last run of
// words is the prose ABOVE that row -- the last thing actually said. That
// keeps the rule defined everywhere instead of leaving some turns with a foot
// that copies nothing.
//
// Only 'prose' carries words. A ledger, a delegation, a diff and a file card
// are activity, and the fence inside a prose run comes along with it because
// it is part of what was said -- the fence's own `copy` button is a different
// unit with a narrower scope (the code alone), which is why both exist.
function finalRun(blocks) {
  const list = Array.isArray(blocks) ? blocks : [];
  let lastActivity = -1;
  for (let i = 0; i < list.length; i++) {
    if (list[i] && list[i].type !== 'prose') lastActivity = i;
  }
  const after = list.slice(lastActivity + 1).filter((b) => b && b.type === 'prose');
  // Ends in activity: fall back to the prose immediately above it.
  const run = after.length > 0
    ? after
    : (() => {
      const before = [];
      for (let i = lastActivity - 1; i >= 0; i--) {
        if (!list[i] || list[i].type !== 'prose') break;
        before.unshift(list[i]);
      }
      return before;
    })();
  return run;
}

export function turnFinalResponse(blocks) {
  return finalRun(blocks).map((b) => b.text || '').filter(Boolean).join('\n\n');
}

// turnFinalMessageId — the message that holds the end of that same response:
// what `history read id=…` takes, and what a quote of it points back to. A
// turn's document spans several messages, so it is not the first one's.
export function turnFinalMessageId(blocks) {
  const run = finalRun(blocks).filter((b) => b.text);
  return run.length ? run[run.length - 1].msgId || '' : '';
}

function uniqueBy(list, key) {
  const seen = new Set();
  return list.filter((x) => { const k = key(x); if (seen.has(k)) return false; seen.add(k); return true; });
}

// Only failures are memoized. History keeps the same message objects; live
// output replaces a running call on every delta, so remember its phase too.
const brokenMessages = new WeakSet();
const brokenCalls = new Map();
function runningKey(session, msg) {
  if (!session.id || !msg?.tool_call_id || (msg.status !== 'running' && msg.status !== 'generating')) return null;
  return `${session.id}:${session.secretRequester || ''}:${msg._msg_id || msg.msg_id || ''}:${msg.tool_call_id}:${msg.status}`;
}

function rememberFailure(session, msg, error) {
  if (!containChatErrors()) throw error;
  if (msg && typeof msg === 'object') brokenMessages.add(msg);
  const key = runningKey(session, msg);
  if (key) {
    if (brokenCalls.size >= 64) brokenCalls.delete(brokenCalls.keys().next().value);
    // A live start can reuse both the id and the old row. Output deltas keep
    // the same arguments object, but the next start replaces it.
    const args = msg.status === 'running' && Object.getOwnPropertyDescriptor(msg, 'args')?.value;
    brokenCalls.set(key, args && typeof args === 'object' ? new WeakSet([args]) : true);
  }
  reportChatError(error, session.id, msg?.tool_name || msg?.role || msg?._type);
}

function plainWords(msg) {
  try {
    const content = msg.content;
    if (typeof content === 'string') return content;
    return Array.isArray(content) ? content.filter(c => c?.type === 'text' && typeof c.text === 'string').map(c => c.text).join('') : '';
  } catch { return ''; }
}

export function projectStream(session, canRetry = true) {
  if (!session) return [];
  const source = Array.isArray(session.messages) ? session.messages : [];
  const messages = source.map(msg => {
    if (brokenMessages.has(msg)) return null;
    const failed = brokenCalls.size && brokenCalls.get(runningKey(session, msg));
    if (failed === true || (failed && failed.has(msg.args))) return null;
    try { return unwrapMoaMcpRow(msg); }
    catch (error) { rememberFailure(session, msg, error); return null; }
  });
  // Positional IDs are only meaningful for the projection that produced them:
  // the same index names a different block once messages are prepended.
  unstableBlockIDs.clear();

  const blocks = [];
  // The model the previous assistant response was requested with, so the
  // move off the retired Daybreak alias is marked once, where it happened.
  let prevRequested = '';

  // The server tells us whether this snapshot omitted older history. Future
  // pagination also uses olderHistory.hasMore for the same leading marker.
  if (session.historyTruncated || session.olderHistory?.hasMore) {
    blocks.push({ kind: 'system', id: 'sys-truncated', text: 'Older messages…' });
  }

  // Collect every tool_call_id already present in messages so we can dedup
  // live subagents/bash whose terminated card was already pushed here. The
  // completion handlers key current cards as `subagent-<job_id>` /
  // `bash-complete-<job_id>`; legacy cards may retain `subagent_<index>`, so
  // index their bare suffix too.
  const seenJobIds = seenJobIdsOf(messages);
  const canonicalSubagentJobIds = canonicalSubagentJobIdsOf(messages);
  const originToolCalls = originToolCallsOf(session.subagents);
  // What each child was told, from the model's own call: the live entry and the
  // completion card both carry the task cut to the wire's bound and neither
  // knows `resume`, while the call (hidden once the job exists) is whole.
  const subagentCalls = subagentCallMessages(messages, originToolCalls, session);

  const taskTitles = taskTitlesOf(messages, session);

  // currentDoc = the document object for the turn currently being built; reset
  // to null at every user message (and system line) so the next assistant
  // content starts a fresh document. currentLedger = the open ledger inside
  // currentDoc, or null when the last thing pushed was prose/diff.
  let currentDoc = null;
  let currentLedger = null;
  // currentDelegation = the open delegation block for this turn (SUBAGENTS-
  // REDESIGN-SPEC §1), or null. Reset at every turn boundary like currentDoc.
  let currentDelegation = null;
  // currentVoiceCall = the voice-call block still taking exchanges: the next
  // question of the same call joins it, and the assistant prose after a
  // question is its answer. Closed by anything that is not that pair.
  let currentVoiceCall = null;
  const compactionOrdinals = new Map();

  // Persisted messages identify blocks by message and type, plus an ordinal
  // for multiple blocks of one type emitted from the same message. Messages
  // without an ID fall back to their position, which a prepend shifts — the
  // block keeps the ID of whatever now sits at that index. unstableBlockIDs
  // records those so scroll anchoring can refuse to anchor to them.
  const blockOrdinals = new Map();
  const blockID = (type, msg, index) => {
    const msgID = msg?._msg_id || msg?.msg_id;
    if (!msgID) {
      const positional = `${type}-${index}`;
      unstableBlockIDs.add(positional);
      return positional;
    }
    const key = `${type}\u0000${msgID}`;
    const ordinal = blockOrdinals.get(key) || 0;
    blockOrdinals.set(key, ordinal + 1);
    return `${type}-${msgID}-${ordinal}`;
  };

  function ensureDoc(msg, index) {
    if (!currentDoc) {
      currentDoc = { kind: 'document', id: blockID('doc', msg, index), message: msg, blocks: [] };
      blocks.push(currentDoc);
      currentLedger = null;
    }
    // The turn's clock is the latest thing that happened in it, so the foot
    // stamps when the turn ENDED rather than when it began. Measured on a live
    // session: every assistant message carries `timestamp`, so this is the
    // server's time and never the client's.
    if (msg && Number.isFinite(msg.timestamp) && msg.timestamp > 0) {
      currentDoc.time = Math.max(currentDoc.time || 0, msg.timestamp);
    }
    return currentDoc;
  }

  function addLedgerRow(doc, msg, index, row = toLedgerRow(msg, taskTitles, session)) {
    if (!currentLedger) {
      currentLedger = { type: 'ledger', id: blockID('ledger', msg, index), rows: [] };
      doc.blocks.push(currentLedger);
    }
    currentLedger.rows.push(row);
  }

  function closeLedger() {
    currentLedger = null;
  }

  function closeDelegation() {
    currentDelegation = null;
  }

  let retry = false, midTurn = false;
  for (let i = 0; i < messages.length; i++) {
    if (i > 0) spanMessage(blocks, i - 1);
    const msg = messages[i];
    if (!source[i]) continue;
    if (msg && !brokenMessages.has(msg)) {
      try { projectMessage(msg, i); continue; }
      catch (error) { rememberFailure(session, source[i], error); retry = true; }
    }
    const original = source[i];
    currentDelegation = currentVoiceCall = null;
    if (original._type === 'tool_start' && original.tool_name !== 'skill') {
      addLedgerRow(ensureDoc(original, i), original, i, { id: original.tool_call_id, failed: true });
    } else {
      currentDoc = currentLedger = null;
      const text = original.role === 'user' || original.role === 'assistant' ? plainWords(original) : '';
      blocks.push({ kind: 'failed', failed: true, id: blockID('failed', original, i), text });
    }
  }

  function projectMessage(msg, i) {
    if (msg.role !== 'user') midTurn = msg._type === 'tool_start' || msg.role === 'tool_result';
    if (msg?._type === 'reaction') {
      currentDoc = currentLedger = currentDelegation = currentVoiceCall = null;
      return;
    }
    // The reaction itself is the visible result, not a work ledger.
    if (msg?._type === 'tool_start' && msg.tool_name === 'react' && msg.status !== 'error' && msg.status !== 'rejected') return;
    if (msg && msg._type === 'system') {
      // System line breaks the turn: emit at top level, start fresh doc after.
      blocks.push({ kind: 'system', id: blockID('sys', msg, i), text: msg.text || '', systemType: msg.systemType });
      currentDoc = null;
      currentLedger = null;
      closeDelegation();
      currentVoiceCall = null;
      return;
    }

    if (msg && msg._type === 'compaction_marker') {
      currentDoc = null;
      currentLedger = null;
      closeDelegation();
      currentVoiceCall = null;
      const msgId = String(msg._msg_id || msg.msg_id || 'legacy');
      const ordinal = compactionOrdinals.get(msgId) || 0;
      compactionOrdinals.set(msgId, ordinal + 1);
      blocks.push({
        kind: 'compaction',
        id: `compaction-${msgId}-${ordinal}`,
        summary: typeof msg.summary === 'string' ? msg.summary : '',
        tokensBefore: Number.isFinite(msg.tokensBefore) ? msg.tokensBefore : 0,
        // When it happened, so a session reopened hours later can place the
        // compaction against the work around it.
        timestamp: Number.isFinite(msg.timestamp) ? msg.timestamp : 0,
        readFiles: Array.isArray(msg.readFiles) ? msg.readFiles : [],
        modifiedFiles: Array.isArray(msg.modifiedFiles) ? msg.modifiedFiles : [],
      });
      return;
    }

    // A skill the user invoked with /<name> starts its own turn, as the message
    // they typed would have: the previous document closes (keeping its foot)
    // and the compact row stands alone above the response it started.
    if (msg && msg._type === 'tool_start' && msg.tool_name === 'skill') {
      currentDoc = null;
      currentLedger = null;
      closeDelegation();
      currentVoiceCall = null;
      const args = typeof msg.args === 'string' ? tryParse(msg.args) : msg.args;
      blocks.push({
        kind: 'skill',
        id: blockID('skill', msg, i),
        msgId: msg._msg_id || msg.msg_id || undefined,
        row: toLedgerRow(msg),
        // What the user typed, which is what a rewind puts back.
        command: args?.command || ('/' + (args?.name || '') + (args?.arguments ? ' ' + args.arguments : '')),
      });
      return;
    }

    if (msg && msg._type === 'tool_start') {
      // subagent_wait is pure mechanism (launch + wait are two tool calls); it
      // only feeds the "parent is blocked waiting" state, never a row
      // (SUBAGENTS-REDESIGN-SPEC §4). Drop it from the projection entirely.
      if (msg.tool_name === 'subagent_wait') return;

      const doc = ensureDoc(msg, i);

      // Without a result, specialized cards could imply a delivery, a
      // completed child or a diff we have not actually loaded.
      if (msg.outputNotLoaded || msg.status === 'unknown') {
        closeDelegation();
        addLedgerRow(doc, msg, i);
        return;
      }

      // A terminated subagent card folds into the turn's delegation block
      // (SUBAGENTS-REDESIGN-SPEC §1) — sync AND async alike. The sync/async
      // split only governs LIVE work: a RUNNING async subagent shows in the
      // dock instead of inline, but once it ENDS its card is history and lives
      // inline like any other, so the user can always find what it did.
      // Keyed `subagent-<jobId>` (or a legacy `subagent_<index>`), tool_name
      // 'subagent'.
      if (msg.tool_name === 'subagent') {
        const rawToolCallID = String(msg.tool_call_id || '');
        // A completion card carries the job in its own key; the model's own
        // tool call does not — its ID belongs to the provider, so the job comes
        // from the live entry it spawned or, once nothing is live, from the ID
        // the tool recorded on its result (subagentJobId). Without that a
        // restored card would point at a job the server has never heard of, and
        // opening it would do nothing.
        // A completion card is terminal by construction. A slash-launched fork
        // shares that key shape while it is still RUNNING (the anchor row), and
        // treating it as a completion would paint a live child as finished with
        // no result, so the status decides, not the key alone.
        const completionCard = /^subagent[-_]/.test(rawToolCallID) && msg.status !== 'running';
        const origin = originToolCalls.byID.get(rawToolCallID) || null;
        const jobId = origin
          ? String(origin.jobId)
          : (msg.subagentJobId || rawToolCallID.replace(/^subagent[-_]/, ''));
        // Whether that job id actually names a child the server can serve.
        // The two fallbacks above do not: a provider tool-call ID, and the
        // synthetic `subagent_<msgId>` key normalizeHistory mints for a legacy
        // notification it could not match to a job. Offering Conversation on
        // those renders a button whose only possible outcome is nothing.
        const openable = !!(origin || msg.subagentJobId || rawToolCallID.startsWith('subagent-'));
        if (!completionCard) {
          // The live job is authoritative while it runs — the dock or the
          // running row shows it. Once terminal, an async job gets its own
          // completion card and this tool call is a duplicate of it; sync jobs
          // never get one, so their tool call becomes the one done row.
          if (origin && !isTerminalSubagent(origin)) return;
          if (canonicalSubagentJobIds.has(jobId)) return;
        }
        const agent = delegationDoneAgent(
          msg,
          subagentAccent(session.subagents, jobId, msg.accentIndex),
          jobId,
          openable,
          subagentIdentityOf(session.subagents, jobId),
          subagentCalls.get(jobId),
        );
        if (!currentDelegation) {
          currentDelegation = { type: 'delegation', id: blockID('delegation', msg, i), agents: [], settled: true };
          doc.blocks.push(currentDelegation);
        }
        currentDelegation.agents.push(agent);
        closeLedger();
        return;
      }

      // An owner writing to another owner is not a tool row: it reads as a
      // centered "Wrote to ◉ X" after the turn, which opens the thread
      // (decisions/conversaciones-entre-owners). A refused call keeps its row,
      // so the failure stays visible.
      // A message kept on a stopped or paused thread was not delivered: its
      // row says so instead.
      if (msg.tool_name === 'converse' && msg.status === 'done' && !/^Not delivered/.test(String(msg.result || ''))) {
        const args = typeof msg.args === 'string' ? tryParse(msg.args) : (msg.args || {});
        const to = String(args?.to || '').trim();
        if (to) {
          const { threadId, subject } = converseResultThread(msg.result);
          (doc.ownerWrites ||= []).push({ ref: to, threadId, subject, time: msg.timestamp });
          return;
        }
      }

      closeDelegation();
      // A valid completed delivery has its own card. Do not also retain its
      // generic ledger row; failed/rejected/invalid deliveries have no file
      // block and therefore keep their feedback row.
      const file = toFileBlock(msg);
      // The owner talking to one of its sessions is a MESSAGE, not a tool
      // result: "Sent to 66f1… ()" named neither the session nor what was
      // said. It gets its own block for the same reason a delivery does.
      const sessionMessage = toSessionMessageBlock(msg);
      // The pending card is the live ask_user interaction. Keep its durable
      // completed row after resolution, but do not repeat the question while
      // the card is asking it.
      const liveAskShownAsCard = msg.tool_name?.toLowerCase() === 'ask_user'
        && session.pendingAsk && !session.pendingAsk.async
        && ((msg.status === 'running' || msg.status === 'generating')
          || (msg.openQuestionId && msg.openQuestionId === session.pendingAsk.id));
      const diff = toDiffBlock(msg);
      if (!file && !sessionMessage && !liveAskShownAsCard) {
        addLedgerRow(doc, msg, i);
      }

      // An edit carrying a real unified diff emits a sibling for fusion into
      // that row. It must not close the ledger: consecutive edits belong in
      // the same tool-group card.
      if (diff) {
        diff.id = blockID('diff', msg, i);
        doc.blocks.push(diff);
      }

      // A finished send_file result renders as a download card instead of a
      // generic ledger row.
      if (file) {
        file.id = blockID('file', msg, i);
        doc.blocks.push(file);
        closeLedger();
      }
      if (sessionMessage) {
        sessionMessage.id = blockID('sessionmsg', msg, i);
        doc.blocks.push(sessionMessage);
        closeLedger();
      }
      return;
    }

    if (msg && msg._type === 'secret_batch') {
      currentDoc = null;
      currentLedger = null;
      closeDelegation();
      currentVoiceCall = null;
      blocks.push({ kind: 'secret_batch', id: blockID('secret', msg, i), aliases: msg.aliases || [] });
      return;
    }

    if (msg && msg.role === 'assistant') {
      const migrated = daybreakMigrationLine(prevRequested, msg);
      if (msg.requested_model) prevRequested = String(msg.requested_model);
      if (migrated) {
        currentDoc = null;
        blocks.push({ kind: 'system', id: blockID('daybreak', msg, i), text: migrated });
      }
      const text = joinText(msg.content);
      if (text) {
        // What this session said back to the delegate belongs INSIDE the call,
        // next to the question it answers: two machines talking is one
        // exchange, not a turn of the conversation the owner is having.
        const pending = answerableExchange(currentVoiceCall);
        if (pending) {
          pending.answer = pending.answer ? `${pending.answer}\n\n${text}` : text;
          return;
        }
        // A response served by a model other than the one requested is durable
        // provenance, not an alert: it rides as the same quiet system line the
        // rest of the transcript uses, above the turn it explains, instead of
        // a coloured pill wedged into the assistant's prose.
        const redirect = modelRedirectLine(msg);
        if (redirect) {
          currentDoc = null;
          blocks.push({ kind: 'system', id: blockID('redirect', msg, i), text: redirect });
        }
        const doc = ensureDoc(msg, i);
        closeLedger();
        closeDelegation();
        doc.blocks.push({ type: 'prose', id: blockID('prose', msg, i), text, msgId: msg._msg_id || msg.msg_id || '' });
      }
      return;
    }

    if (msg && msg.role === 'user') {
      // User turn boundary: close the previous assistant document.
      currentDoc = null;
      currentLedger = null;
      closeDelegation();
      // Every user message closes the open call; only the next question of the
      // SAME call reopens it, just below.
      const openVoiceCall = currentVoiceCall;
      currentVoiceCall = null;
      // A question a voice delegate asked this session mid-call. Like an
      // event, it is a user-role message nobody typed, so it never becomes a
      // waypoint; unlike an event, it is half of an exchange, so it joins the
      // block its call already opened.
      if (msg.custom?.source === 'voice_call') {
        const callId = String(msg.custom.call_id || '');
        const voiceKind = msg.custom.kind || 'question';
        // The wake that hands the minutes to the model is the model's input,
        // shown as the minutes block it carries, never as a message.
        if (voiceKind === 'minutes_wake' || voiceKind === 'minutes_wake_stopped') return;
        // The record a call leaves at hangup: its own block, with the
        // transcript to download. Not a waypoint and never a draft.
        if (voiceKind === 'minutes') {
          blocks.push({
            kind: 'voice_minutes',
            id: blockID('voiceminutes', msg, i),
            callId,
            time: msg.timestamp * 1000,
            text: joinText(msg.content),
            minutes: msg.custom.minutes || null,
            attachments: (msg.content || []).filter((c) => c && (c.type === 'document' || c.type === 'image') && c.attachment_id),
          });
          return;
        }
        // The raw question, when the server recorded it: the body of the
        // message is the prompt scaffolding wrapped around it.
        const question = voiceKind === 'relay'
          ? String(msg.custom.model_summary || '')
          : voiceKind === 'brief'
            ? ''
            : typeof msg.custom.question === 'string' && msg.custom.question
              ? msg.custom.question
              : joinText(msg.content);
        // A call with no id cannot claim to be the same call as anything, so
        // it never merges: better two blocks than one that fuses two calls.
        currentVoiceCall = callId && openVoiceCall?.callId === callId
          ? openVoiceCall
          : null;
        if (!currentVoiceCall) {
          currentVoiceCall = {
            kind: 'voice_call',
            id: blockID('voicecall', msg, i),
            callId,
            // Message timestamps are Unix seconds; eventAge reads milliseconds.
            // Handing it seconds dated every call to 1970 and printed an age of
            // twenty thousand days on the one line that is always visible.
            time: msg.timestamp * 1000,
            exchanges: [],
          };
          blocks.push(currentVoiceCall);
        }
        currentVoiceCall.exchanges.push({
          id: blockID('voiceask', msg, i),
          ...(voiceKind === 'relay' || voiceKind === 'brief' ? { voiceKind } : {}),
          question,
          answer: '',
          time: msg.timestamp * 1000,
        });
        return;
      }
      // wake-on-event: an event is a user-role message only because that is
      // how the model must receive it; it is not the owner's turn, so it never
      // becomes a waypoint. The custom envelope is set by the server on
      // delivery and survives resumes and reloads (like subagent_parent).
      // A message another owner wrote to this one: the centered
      // "Message from ◉ X" that opens their thread, not an event card.
      if (msg.custom?.source === 'event' && msg.custom.kind === 'owner_message') {
        blocks.push({
          kind: 'owner_note',
          id: blockID('ownernote', msg, i),
          direction: 'in',
          owners: [{
            id: msg.custom.owner_id || '',
            name: msg.custom.owner_name || '',
            threadId: Number(msg.custom.thread_id) || 0,
            subject: msg.custom.thread_subject || '',
          }],
          time: msg.timestamp,
        });
        currentDoc = null;
        currentLedger = null;
        closeDelegation();
        return;
      }
      // What the user asked about a question: one line for the whole talk,
      // where it last went on. It opens the question, with what was said.
      if (msg.custom?.source === 'event' && msg.custom.kind === 'question_message') {
        const questionId = String(msg.custom.question_id || '');
        const before = questionId ? blocks.findIndex((b) => b.kind === 'talk' && b.questionId === questionId) : -1;
        if (before >= 0) blocks.splice(before, 1);
        blocks.push({
          kind: 'talk',
          id: questionId ? `talk-${questionId}` : blockID('talk', msg, i),
          questionId,
          question: String(msg.custom.question || '').split('\n')[0],
          message: String(msg.custom.message || '').replace(/\s+/g, ' ').trim(),
          time: msg.timestamp,
        });
        return;
      }
      if (msg.custom?.source === 'event') {
        // A scheduled task's run arrives as its assignment notice. The server
        // wrote its title in the schedule's own zone ("Scheduled task · … ·
        // due 03:00, sent 09:14 after your OK"), so it is shown as written.
        const scheduled = !!msg.custom.occurrence_id;
        blocks.push({
          kind: 'event',
          id: blockID('event', msg, i),
          source: scheduled ? 'scheduled' : (msg.custom.source_name || 'event'),
          ...(scheduled ? { taskId: msg.custom.task_id, parentTaskId: msg.custom.parent_task_id } : null),
          title: msg.custom.title || '',
          body: joinText(msg.content),
          time: msg.timestamp,
          // A steered delivery is seen after the current tool, not at once —
          // worth saying, because it explains a visible delay.
          steer: !!(msg.custom.steer || msg._steer_id),
          // Absent means autorun ran: only an explicit false says otherwise,
          // so older transcripts do not all claim they were skipped.
          autorun: msg.custom.autorun !== false,
        });
        return;
      }
      // The late answer to an asynchronous ask_user: a user-role message only
      // because that is how the model receives it. Who answered and what comes
      // from the recorded metadata, never from the XML in the text.
      if (msg.custom?.source === 'question_answer') {
        const answers = Array.isArray(msg.custom.answers) ? msg.custom.answers : [];
        // The event carries the questions as asked; the call that posted them
        // is looked for only in an event recorded before it did, and may be on
        // a page of the history that is not loaded.
        const questions = Array.isArray(msg.custom.questions)
          ? msg.custom.questions.map(String)
          : askedQuestions(messages, msg.custom.question_id);
        blocks.push({
          kind: 'event',
          id: blockID('answer', msg, i),
          source: 'answer',
          title: answerTitle(answererLabel(msg.custom.ask_responder), answers),
          body: answers
            .map((a, n) => (questions[n] ? `${questions[n]}\n→ ${a}` : String(a)))
            .concat(askedAs(msg.custom))
            .join('\n\n'),
          time: msg.timestamp,
          autorun: msg.custom.autorun !== false,
        });
        return;
      }
      // A prompt the scheduler delivered: something the user queued earlier,
      // not something they typed now. Shown as an event mark that says when it
      // was meant to run and, when it ran late, when it did.
      if (msg.custom?.source === 'schedule') {
        const text = joinText(msg.content);
        blocks.push({
          kind: 'event',
          id: blockID('schedule', msg, i),
          source: 'scheduled',
          title: text.split('\n')[0].slice(0, 200),
          body: text,
          time: msg.timestamp,
          autorun: true,
          scheduledFor: msg.custom.scheduled_for || '',
          deliveredAt: msg.custom.delivered_at || '',
        });
        return;
      }
      // A batch of reports from the sessions of a project reaches its owner as
      // a user-role message for the same reason an event does. It renders as
      // an event block: something arrived, the owner did not say it.
      if (msg.custom?.source === 'report') {
        const count = Number(msg.custom.count) || 0;
        blocks.push({
          kind: 'event',
          id: blockID('report', msg, i),
          source: 'reports',
          title: count > 1 ? `${count} sessions` : (msg.custom.sessions?.[0]?.title || 'Report from a session'),
          body: joinText(msg.content),
          time: msg.timestamp,
          autorun: true,
          // One row per session: a batch can carry two reports of the same
          // session (it stopped twice), and the row is a door, not a log.
          sessions: uniqueBy(Array.isArray(msg.custom.sessions) ? msg.custom.sessions : [], (x) => x.id),
          // What each session said, read from the text. Empty for a text in no
          // known shape, which is then shown as it came.
          reports: reportsOf(msg),
        });
        return;
      }
      // The owner's own clock: a deterministic evaluator woke it because
      // something in the project changed while nobody was talking to it. Same
      // block as a report — it arrived, the owner did not say it.
      if (msg.custom?.source === 'heartbeat') {
        const facts = Number(msg.custom.facts) || 0;
        blocks.push({
          kind: 'event',
          id: blockID('heartbeat', msg, i),
          source: 'heartbeat',
          title: facts > 1 ? `${facts} things` : '',
          body: joinText(msg.content),
          time: msg.timestamp,
          autorun: true,
          // What it found, read from the text. Empty for a text in no known
          // shape, which is then shown as it came.
          count: facts,
          facts: factsOf(msg, facts),
        });
        return;
      }
      // moa woke this session after a restart cut its turn: the note arrived,
      // nobody typed it. Same block as a heartbeat.
      if (msg.custom?.source === 'restart') {
        blocks.push({
          kind: 'event',
          id: blockID('restart', msg, i),
          source: 'restart',
          title: msg.custom.crashed ? 'Resumed after moa crashed' : 'Resumed after moa restarted',
          body: joinText(msg.content),
          time: msg.timestamp,
          autorun: true,
        });
        return;
      }
      const attachments = attachmentsOf(msg.content);
      const msgId = msg.msg_id || msg._msg_id || '';
      const wp = {
        kind: 'waypoint',
        id: blockID('wp', msg, i),
        msgId,
        // `timestamp`, not `ts`: the server sends core.Message, whose field is
        // `timestamp` (pkg/core/message.go:164). `ts` is the SESSION LOG's name
        // for it (pkg/session/entry.go:25) and never leaves the server, so this
        // read was always undefined and the hour never painted — measured on a
        // live session: 4 user messages, 4 time rows, 0 hours.
        time: msg.timestamp,
        text: joinText(msg.content),
      };
      // moa's own <system-reminder> (doom loop, ...) rides as a user message.
      // Newer ones are stamped; older transcripts carry only the wrapper, and
      // only a message that is entirely the wrapper counts.
      const reminder = systemReminderBody(wp.text);
      if (msg.custom?.source === 'doom_loop_nudge' || msg.custom?.source === 'system' || (!msg.custom?.source && reminder !== null)) {
        wp.fromSystem = true;
        wp.text = reminder ?? wp.text;
      }
      if (attachments.length > 0) wp.attachments = attachments;
      // Sent while moa was working: what precedes it is a tool, not a finished
      // answer. Rewinding it has to go back past that unfinished work.
      if (midTurn) wp.midTurn = true;
      // A task injected by the parent is a genuine child user-role message,
      // but it is not authored by the owner steering this child from the UI.
      // Its explicit backend provenance survives resumes and reconnects.
      if (msg.custom?.source === 'subagent_parent') wp.fromParent = true;
      // Sent through a remote MCP client; the server stamps the name from the
      // authenticated connection.
      if (msg.custom?.source === 'remote_mcp') wp.fromRemoteMCP = { name: msg.custom.client_name || 'Remote MCP' };
      if (msg.custom?.source === 'owner') wp.fromOwner = { name: msg.custom.owner_name || 'owner' };
      // A steered user message (injected mid-run) is labeled distinctly in the
      // transcript so it reads as a course-correction, not a fresh turn. Live
      // steers carry _steer_id; messages replayed from the persisted REST
      // transcript don't, so the label shows for live-session steers only.
      if (msg._steer_id) wp.steer = true;
      blocks.push(wp);
      return;
    }
    // Unknown message shapes are ignored (robustness).
  }
  // Discard partially built groups once, skipping all newly failed messages.
  if (retry && canRetry) return projectStream(session, false);
  if (messages.length > 0) spanMessage(blocks, messages.length - 1);

  // ── Live work: streaming text/thinking, a trailing running tool, and the
  // in-flight subagents/bash still living in session.subagents (only those,
  // terminated ones are already in messages above). ─────────────────────────
  const { subs: liveSubs, bash: liveBash } = liveSubagents(session.subagents, seenJobIds);

  const lastMsg = messages.length > 0 ? messages[messages.length - 1] : null;
  const trailingRunningTool = !!(lastMsg && lastMsg._type === 'tool_start' &&
    (lastMsg.status === 'running' || lastMsg.status === 'generating'));
  const hasStreamingText = !!session.streamingText;
  const hasThinking = !!session.thinkingText;
  const hasLiveWork = liveSubs.length > 0 || liveBash.length > 0;
  const live = hasStreamingText || hasThinking || trailingRunningTool || hasLiveWork;

  // An open voice exchange owns the model's live output: the answer is being
  // written FOR that question, so it streams into it. Letting it open a
  // document instead made the owner watch the answer arrive as ordinary
  // conversation prose and then jump into the call block the moment the
  // message settled — the live and the cold transcript disagreeing about
  // whose words those are, which is the whole point of the block.
  const liveVoiceAnswer = currentVoiceCall && (hasStreamingText || hasThinking)
    ? answerableExchange(currentVoiceCall)
    : null;

  if (live) {
    if (liveVoiceAnswer) {
      // Joined exactly as a settled message is absorbed above, so the text
      // does not reflow when the stream ends.
      if (hasStreamingText) {
        liveVoiceAnswer.answer = liveVoiceAnswer.answer
          ? `${liveVoiceAnswer.answer}\n\n${session.streamingText}`
          : session.streamingText;
      }
      // The answer is on its way: an exchange with no text yet is being
      // thought about, not left unanswered.
      liveVoiceAnswer.streaming = true;
    }
    // Live work that is not the answer itself — a tool still running, live
    // subagents — keeps the document it has always had.
    if (!liveVoiceAnswer || trailingRunningTool || hasLiveWork) {
      const doc = ensureDoc(lastMsg, messages.length);
      closeLedger();
      if (hasStreamingText || hasThinking) closeDelegation();
      // Thinking is intentionally NOT projected to a rendered block: it streams
      // live and is then dropped when the turn ends (never persisted in
      // `messages`), so painting it made a block appear, be expandable, then
      // vanish unrecoverably — confusing. The backend keeps sending it
      // (`session.thinkingText` still drives the live caret + auto-scroll below);
      // we just don't draw it. Revisit if thinking ever gets persisted.
      if (hasStreamingText && !liveVoiceAnswer) doc.blocks.push({ type: 'prose', id: `${doc.id}-stream`, text: session.streamingText, caret: true });

      // SYNC live subagents merge into this turn's delegation block (creating
      // one if the turn had none yet), joining any already-terminated agent
      // rows — the conversation is paused on them, so they belong inline
      // ("async in the dock, sync inline"). ASYNC live subagents, and ALL live
      // bash (kind:'bash' is always async background work), are NOT pushed
      // inline: they only surface through liveTrayAgents() for the LiveBar.
      // The block is `settled:false` while at least one agent is still running
      // so the renderer keeps it live (hairline sweep, breathing dots) instead
      // of auto-collapsing (SUBAGENTS-REDESIGN-SPEC §1.3).
      const liveSyncSubs = liveSubs.filter((s) => s.async !== true);
      if (liveSyncSubs.length > 0) {
        if (!currentDelegation) {
          currentDelegation = { type: 'delegation', id: `${doc.id}-delegation`, agents: [] };
          doc.blocks.push(currentDelegation);
        }
        for (const s of liveSyncSubs) {
          currentDelegation.agents.push(
            delegationRunningAgent(s, subagentAccentIndex(session.subagents, s.jobId), subagentCalls.get(s.jobId)),
          );
        }
        currentDelegation.settled = false;
      }

      doc.kind = 'streaming';
      // Whether the MODEL is actively producing text (streaming prose or
      // thinking) — distinct from "some work is live" (a running tool/subagent).
      // The assistant-document caret keys off this so it blinks only while the
      // model writes, not while a tool merely runs (that has its own live row).
      doc.textLive = hasStreamingText || hasThinking;
    }
  }

  // Finalize every delegation block: attach its summary and mark settled ones
  // (all agents terminated) so the renderer auto-collapses them to the header
  // line (SUBAGENTS-REDESIGN-SPEC §1.3).
  finalizeDelegations(blocks);
  markLatestReports(blocks);

  return withNoteTimes(withOwnerWrites(blocks));
}

// spanMessage records that message `index` ended up in the last block: blocks
// carry msgFirst/msgLast, the range of session.messages they draw, so the
// reader's place (read-cursor.js) can be told in blocks and back in messages.
// A message that drew nothing counts toward the block before it.
function spanMessage(blocks, index) {
  const block = blocks[blocks.length - 1];
  if (!block) return;
  if (block.msgFirst === undefined) block.msgFirst = index;
  block.msgLast = index;
}

// withNoteTimes stamps the hour on an owner event only when it is the first
// thing in a while (ten minutes): a run of them reads as one moment.
function withNoteTimes(blocks) {
  let prev = 0;
  for (const b of blocks) {
    const t = Number(b.time) || 0;
    if (b.kind === 'owner_note') b.showTime = !!t && (!prev || t - prev > 600);
    if (t) prev = Math.max(prev, t);
  }
  return blocks;
}

// withOwnerWrites puts, after each turn in which the owner wrote to other
// owners, one "Wrote to" event naming them (a turn writing to two names two).
// Owners are named as the call named them (name or id); the renderer resolves
// faces from the roster.
function withOwnerWrites(blocks) {
  if (!blocks.some((b) => b.ownerWrites)) return blocks;
  const out = [];
  for (const b of blocks) {
    if (!b.ownerWrites) {
      out.push(b);
      continue;
    }
    const writes = b.ownerWrites;
    const { ownerWrites: _, ...doc } = b;
    // A turn that only wrote to owners is just the event.
    if ((doc.blocks || []).length > 0) out.push(doc);
    // One entry per conversation written in: two topics with one owner
    // are two conversations to open.
    const seen = new Set();
    const owners = [];
    for (const w of writes) {
      const key = `${w.ref.toLowerCase()}#${w.threadId || 0}`;
      if (seen.has(key)) continue;
      seen.add(key);
      owners.push({ ref: w.ref, threadId: w.threadId || 0, subject: w.subject || '' });
    }
    out.push({ kind: 'owner_note', id: `${b.id}-wrote`, direction: 'out', owners, time: writes[writes.length - 1].time });
  }
  return out;
}

// ── helpers ────────────────────────────────────────────────────────────────

// subagentAccentIndex is the STABLE fanout-accent index for one subagent.
// Prefers the backend-assigned per-session creation ordinal (sub.accentIndex,
// propagated over WS in subagent_start / the init snapshot — see
// ws-handlers.js), which is deterministic and survives WS reconnects. Falls
// back to this subagent's position in session.subagents' insertion order (or
// array order) only when no backend ordinal is available (older payload,
// catalog/specimen mocks), matching the previous behavior for those cases.
// A sibling finishing and dropping out of the live set must never repaint the
// remaining siblings' colors, so every caller that needs "this subagent's
// color" (fanout, tray, SubagentView) goes through here instead of indexing
// into the live-only array.
export function subagentAccentIndex(subagents, jobId) {
  if (!subagents) return 0;
  if (Array.isArray(subagents)) {
    const sub = subagents.find((s) => s && String(s.jobId) === String(jobId));
    if (sub && Number.isInteger(sub.accentIndex)) return sub.accentIndex;
    const i = subagents.findIndex((s) => s && String(s.jobId) === String(jobId));
    return i >= 0 ? i : 0;
  }
  const sub = subagents[jobId];
  if (sub && Number.isInteger(sub.accentIndex)) return sub.accentIndex;
  const i = Object.keys(subagents).indexOf(jobId);
  return i >= 0 ? i : 0;
}

// jobIdAccentIndex deterministically derives a palette slot from a job id, so a
// terminated card whose live entry is gone (e.g. after reconnect) keeps a stable
// color instead of collapsing to slot 0.
function jobIdAccentIndex(jobId) {
  const s = String(jobId || '');
  let h = 0;
  for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) | 0;
  return Math.abs(h) % FANOUT_ACCENTS.length;
}

// subagentAccent resolves a terminated card's accent token, preferring an
// explicit accentIndex saved on the card, then the live session entry, then a
// deterministic hash of the job id (never a blind slot 0).
function subagentAccent(subagents, jobId, cardAccentIndex) {
  let idx;
  if (Number.isInteger(cardAccentIndex)) idx = cardAccentIndex;
  else if (hasSubagentEntry(subagents, jobId)) idx = subagentAccentIndex(subagents, jobId);
  else idx = jobIdAccentIndex(jobId);
  return FANOUT_ACCENTS[idx % FANOUT_ACCENTS.length];
}

function hasSubagentEntry(subagents, jobId) {
  if (!subagents) return false;
  if (Array.isArray(subagents)) return subagents.some((s) => s && String(s.jobId) === String(jobId));
  return Object.prototype.hasOwnProperty.call(subagents, jobId);
}

// subagentIdentityOf returns the session entry that holds a job's identity, so
// a TERMINATED card keeps the identity its live row had: the title, task and
// model live on that entry, not on the card message. One lookup returning one
// object, rather than more positional arguments on the card projector.
function subagentIdentityOf(subagents, jobId) {
  if (!subagents || !jobId) return null;
  const sub = Array.isArray(subagents)
    ? subagents.find((s) => s && String(s.jobId) === String(jobId))
    : subagents[jobId];
  return sub || null;
}

// modelRedirectLine describes a response the provider served with a model other
// than the one asked for. It returns '' for the ordinary case, so callers can
// call it unconditionally.
//
// It reads only durable message provenance (requested_model vs model), which is
// why the line survives a reload. Names are rendered the way the rest of the UI
// names models ('Fable → Opus'), not as raw ids.
export function modelRedirectLine(msg) {
  const requested = String(msg?.requested_model || '').trim();
  const served = String(msg?.model || '').trim();
  if (!requested || !served || requested === served) return '';
  const from = modelName(requested);
  const to = modelName(served);
  // Two variants of one family share a codename ('grok-4.6' vs
  // 'grok-4.6-build'), and "Grok → Grok" says nothing. Fall back to the raw
  // ids, which is exactly the case where the detail is the whole point.
  if (from === to) return `⤳ ${shortModel(requested)} → ${shortModel(served)}`;
  return `⤳ ${from} → ${to}`;
}

// The retired model alias Daybreak sessions used before it became a mode.
export const LEGACY_DAYBREAK_MODEL = 'gpt-daybreak-blue-latest';

// daybreakMigrationLine marks the first response after a session moved from
// the retired Daybreak alias to GPT-6 Sol with the Daybreak mode.
export function daybreakMigrationLine(prevRequested, msg) {
  const prev = String(prevRequested || '').replace(/^openai\//, '');
  const requested = String(msg?.requested_model || '').replace(/^openai\//, '');
  if (prev !== LEGACY_DAYBREAK_MODEL || !requested || requested === LEGACY_DAYBREAK_MODEL) return '';
  return msg?.access_program ? 'Daybreak now runs on GPT-6 Sol' : '';
}

function modelName(spec) {
  return modelCodename(spec) || shortModel(spec);
}

// seenJobIdsOf collects every tool_call_id present in a message list, indexing
// the bare job_id for the terminated subagent/bash cards keyed as
// `subagent-<id>` / `subagent_<id>` / `bash-complete-<id>` (see projectStream's
// dedup). Exported so the AgentTray uses the exact same dedup set the stream does.
//
// A row that is still RUNNING is not a representation of the child's outcome —
// the slash-launched fork's anchor shares the `subagent-<id>` key while its
// child works. Counting it here would hide the live child from BOTH places at
// once: the dock skips a job already "seen", and the inline block only shows
// terminal ones.
export function seenJobIdsOf(messages) {
  const seenJobIds = new Set();
  const list = Array.isArray(messages) ? messages : [];
  for (const msg of list) {
    if (msg && msg._type === 'tool_start' && msg.tool_call_id && msg.status !== 'running') {
      const id = String(msg.tool_call_id);
      seenJobIds.add(id);
      if (id.startsWith('subagent-')) seenJobIds.add(id.slice('subagent-'.length));
      if (id.startsWith('subagent_')) seenJobIds.add(id.slice('subagent_'.length));
      if (id.startsWith('bash-complete-')) seenJobIds.add(id.slice('bash-complete-'.length));
    }
  }
  return seenJobIds;
}

// canonicalSubagentJobIdsOf returns job IDs represented by completion cards,
// distinct from raw model subagent tool calls whose IDs belong to the provider.
function canonicalSubagentJobIdsOf(messages) {
  const jobIDs = new Set();
  for (const msg of (Array.isArray(messages) ? messages : [])) {
    if (!msg || msg._type !== 'tool_start' || msg.tool_name !== 'subagent') continue;
    const id = String(msg.tool_call_id || '');
    if (id.startsWith('subagent-')) jobIDs.add(id.slice('subagent-'.length));
    if (id.startsWith('subagent_')) jobIDs.add(id.slice('subagent_'.length));
  }
  return jobIDs;
}

// originToolCallsOf indexes live and terminal subagents by the exact model
// tool-call ID that created them. Empty IDs from older servers are ignored.
function originToolCallsOf(subagents) {
  const byID = new Map();
  const list = Array.isArray(subagents) ? subagents : Object.values(subagents || {});
  for (const sub of list) {
    const id = sub && sub.originToolCallId;
    if (!id) continue;
    byID.set(String(id), sub);
  }
  return { byID };
}

function isTerminalSubagent(subagent) {
  return subagent.status === 'completed' || subagent.status === 'failed' || subagent.status === 'cancelled';
}

// liveTrayAgents projects a session into the LiveBar's chip descriptors: the
// LIVE ASYNC subagents (each carrying its fanout identity accent) followed by
// ALL live bash jobs (no identity accent: spinner overlay1 + mono
// `bash`; kind:'bash' is always async background work). An owner's live child
// sessions follow those jobs. `permission` and `error` children are included
// too: although stopped, they wait on the owner (waitsOnYou), unlike idle/saved
// sessions, so the tally counts them and turns amber exactly as the owner row
// does. An errored child says so rather than repeating its last progress line,
// and carries no clock: it is not running. SYNC subagents are
// excluded — they block the conversation, so they stay inline in the
// delegation block instead ("async in the dock, sync inline"). It reuses the
// SAME liveSubagents/liveAgent rules the stream projection uses, so the dock
// never diverges from the delegation block it complements. Each descriptor:
//   { id, kind:'subagent'|'bash'|'session', name, accent?, action?, time? }
export function liveTrayAgents(session, sessions = {}, owners = []) {
  if (!session) return [];
  const seen = seenJobIdsOf(session.messages);
  const { subs, bash } = liveSubagents(session.subagents, seen);
  const calls = subagentCallMessages(session.messages || [], originToolCallsOf(session.subagents), session);
  const chips = subs
    .filter((sub) => sub.async === true)
    .map((sub) => {
      const a = liveAgent(sub, subagentAccentIndex(session.subagents, sub.jobId));
      const chip = { id: a.id, kind: 'subagent', name: a.name, accent: a.accent, action: a.action, time: a.time };
      // What it was told, beside its name: the dock is where an async child
      // lives, so it is where the owner looks for the assignment.
      const sent = calls.get(String(sub.jobId)) || toolMessage('subagent', { task: sub.task });
      if (sent) chip.task = subagentTaskLine(sent);
      return chip;
    });
  for (const job of bash) {
    const chip = { id: job.jobId, kind: 'bash', name: 'bash', action: bashAction(job) };
    const time = job.usage && formatElapsed(job.usage.elapsedMs);
    if (time) chip.time = time;
    chips.push(chip);
  }
  const owner = (owners || []).find((candidate) => candidate?.session_id === session.id);
  if (!owner) return chips;
  for (const child of Object.values(sessions || {})) {
    if (!child || (child.ownerId || child.owner_id) !== owner.id) continue;
    // An idle child whose turn ended with async jobs still alive stays in the
    // list: the owner reads these names as "what is moving".
    const lingering = idleWithBackgroundJobs(child);
    if (child.state !== 'running' && child.state !== 'permission' && child.state !== 'error' && !lingering) continue;
    const chip = {
      id: child.id,
      kind: 'session',
      name: child.title || child.id,
      action: child.state === 'error' ? 'Stopped with an error'
        : child.state === 'permission' && child.secretIds?.length > 0 ? 'Needs password'
        : (child.briefProgress || child.briefAttempting || '').trim() ||
          (child.state === 'permission' ? 'Waiting for permission' : lingering ? 'Idle' : 'Running'),
      state: child.state,
      lock: child.state === 'permission' && child.secretIds?.length > 0,
    };
    if (child.state !== 'error' && !lingering && child.runStartedAtMs > 0) {
      chip.time = formatElapsed(Math.max(0, Date.now() - child.runStartedAtMs));
    }
    chips.push(chip);
  }
  return chips;
}

const EMPTY_TRAY_AGENTS = Object.freeze([]);
const trayAgentsCache = new Map();

function sameTrayAgents(a, b) {
  if (a === b) return true;
  if (!a || !b || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const x = a[i];
    const y = b[i];
    if (
      x.id !== y.id ||
      x.kind !== y.kind ||
      x.name !== y.name ||
      x.accent !== y.accent ||
      x.action !== y.action ||
      x.time !== y.time ||
      x.task !== y.task ||
      x.state !== y.state ||
      x.lock !== y.lock
    ) {
      return false;
    }
  }
  return true;
}

// selectLiveTrayAgents is a memoized wrapper around liveTrayAgents for useStore
// selectors. Streaming tokens replace `session` on every frame while leaving
// `session.messages`, `session.subagents`, the session roster, and `owners`
// unchanged; caching on those inputs avoids scanning messages + the full
// session map and keeps the returned array reference stable.
export function selectLiveTrayAgents(session, roster = {}, owners = []) {
  if (!session) return EMPTY_TRAY_AGENTS;
  const key = session.id;
  const cached = key ? trayAgentsCache.get(key) : null;
  const sec = cached?.hasTimer ? Math.floor(Date.now() / 1000) : 0;
  if (
    cached &&
    cached.messages === session.messages &&
    cached.subagents === session.subagents &&
    cached.owners === owners &&
    (!cached.isOwner || cached.roster === roster) &&
    (!cached.hasTimer || cached.sec === sec)
  ) {
    return cached.value;
  }
  const computed = liveTrayAgents(session, roster, owners);
  const next = computed.length === 0 ? EMPTY_TRAY_AGENTS
    : cached && sameTrayAgents(cached.value, computed) ? cached.value
    : computed;
  if (key) {
    if (trayAgentsCache.size >= 32 && !trayAgentsCache.has(key)) {
      trayAgentsCache.clear();
    }
    const isOwner = (owners || []).some((candidate) => candidate?.session_id === key);
    const hasTimer = isOwner && next.some((chip) => chip.kind === 'session' && chip.time);
    trayAgentsCache.set(key, {
      messages: session.messages,
      subagents: session.subagents,
      roster,
      owners,
      isOwner,
      hasTimer,
      sec: hasTimer ? Math.floor(Date.now() / 1000) : 0,
      value: next,
    });
  }
  return next;
}

// bashAction is the tray's short description of a live bash job: the command.
function bashAction(job) {
  return toolPath('bash', { command: job.task || '' }) || firstLine(job.task) || 'running';
}

// answerableExchange is the exchange the session's next prose answers. A
// request the call passed on is work for the session, not a question: what
// the session then writes is ordinary conversation, outside the call block.
function answerableExchange(call) {
  const last = call?.exchanges[call.exchanges.length - 1];
  return last && last.voiceKind !== 'relay' ? last : null;
}

function joinText(content) {
  if (!Array.isArray(content)) return '';
  return content
    .filter(c => c && c.type === 'text' && c.text)
    .map(c => c.text)
    .join('');
}

function attachmentsOf(content) {
  if (!Array.isArray(content)) return [];
  return content.filter(c => c && c.type && c.type !== 'text');
}

function firstLine(str) {
  if (!str) return '';
  const nl = str.indexOf('\n');
  return nl < 0 ? str : str.slice(0, nl);
}

// shortLabel trims a single-line label to a readable length for fanout names.
function shortLabel(str, max = 40) {
  if (!str) return '';
  return str.length > max ? str.slice(0, max - 1) + '…' : str;
}

// firstMeaningfulLine returns the first NON-EMPTY line of a task, with the
// Markdown heading marker stripped for display. A skill's task commonly starts
// with a blank line before its `# Heading` (stripFrontmatter keeps it), and
// taking the literal first line then yields '' — which used to collapse the
// whole identity to the raw model id.
function firstMeaningfulLine(str) {
  if (!str) return '';
  for (const line of String(str).split('\n')) {
    const trimmed = line.trim().replace(/^#{1,6}\s+/, '').trim();
    if (trimmed) return trimmed;
  }
  return '';
}

// subagentLabel is the ONE identity rule for a subagent across every surface
// (LiveBar chip, inline delegation row, terminated card, SubagentView
// breadcrumb): the backend-generated title first, then the first meaningful
// line of the task, then the model, then the job id. Surfaces used to
// reimplement it and diverged — a titled child showed its title only in
// SubagentView while the dock and the delegation showed `gpt-6-astra`.
export function subagentLabel(sub, max = 40) {
  if (!sub) return 'subagent';
  const title = typeof sub.title === 'string' ? sub.title.trim() : '';
  if (title) return shortLabel(title, max);
  const task = shortLabel(firstMeaningfulLine(sub.task), max);
  if (task) return task;
  return shortModel(sub.model) || sub.jobId || 'subagent';
}

// mapStatus normalizes a tool_start status to the ledger row status class.
function mapStatus(status) {
  if (status === 'unknown') return 'unknown';
  if (status === 'error') return 'err';
  if (status === 'rejected') return 'warn';
  return 'ok'; // done, running, generating
}

// PATH_ARG_TOOLS are the tools whose argument is a filesystem path. A path's
// distinguishing part is its END — the file name — so these rows ellipsise
// from the head instead of the tail, and `.../MobileStream.jsx` survives where
// `pkg/serve/frontend/src/lay…` said nothing. Everything else (commands,
// patterns, URLs, queries) reads left to right and keeps the normal tail cut.
const PATH_ARG_TOOLS = new Set(['read', 'write', 'edit', 'multiedit', 'ls', 'send_file', 'book']);

// toLedgerRow builds one ActivityLedger row prop object from a tool_start message. This
// is also the path terminated subagent/bash cards take (they arrive as
// tool_start rows in messages), so a subagent/bash card produces a normal,
// legible ledger row: arg = first line of task/command, out = summary.
// askedQuestions finds the question texts an asynchronous ask_user posted, by
// the id its acknowledgement carries.
function askedQuestions(messages, questionId) {
  if (!questionId) return [];
  for (const m of messages) {
    if (m?._type !== 'tool_start' || m.openQuestionId !== questionId) continue;
    const args = typeof m.args === 'string' ? tryParse(m.args) : m.args;
    return Array.isArray(args?.questions) ? args.questions.map((q) => String(q?.question || '')) : [];
  }
  return [];
}

// answerTitle is the row's one line: who answered and, when there is a single
// answer, what it was; the full text is in the body.
function answerTitle(who, answers) {
  const by = `Answered by ${who}`;
  if (answers.length === 1) {
    const one = String(answers[0]).replace(/\s+/g, ' ').trim();
    return one ? `${by}: ${one.length > 100 ? one.slice(0, 99) + '…' : one}` : by;
  }
  return answers.length > 1 ? `${by} · ${answers.length} answers` : by;
}

const ASYNC_ASK_ACK = /^Question\s+q_\S+\s+is open\./;

function toLedgerRow(msg, taskTitles = null, session = null) {
  const name = msg.tool_name || 'tool';
  // An answer given on the user's behalf starts with a label line for the
  // model; the row measures and quotes the answer itself.
  const measured = name.toLowerCase() === 'ask_user' && msg.result
    ? { ...msg, result: splitAskResponder(msg.result, msg.askResponder).body }
    : msg;
  const status = mapStatus(msg.status);
  const preview = toolPreview(name, msg.args, msg.result, msg.status, msg.start_line);
  // Diffs and answered questions have dedicated detail renderers, so neither
  // becomes a generic code-block row body.
  const body = preview && preview.kind !== 'diff' && preview.kind !== 'ask-user'
    ? preview.text
    : undefined;
  const row = {
    tool: toolToken(name),
    arg: { text: toolPath(name, msg.args) },
    out: deriveOut(measured),
    status,
    id: msg.tool_call_id,
  };
  if (msg.outputNotLoaded || status === 'unknown') {
    row.out = msg.outputNotLoaded ? 'Output not loaded' : 'Status unavailable';
    applyPhrase(row, msg, taskTitles);
    return row;
  }
  const echo = deriveEcho(measured);
  if (echo) row.echo = echo;
  if (PATH_ARG_TOOLS.has(name.toLowerCase())) row.argTail = true;
  // Text sent to another agent: the row says what was said, not just that
  // something was sent. The result moves into the detail beside it.
  const sent = toolMessage(name, msg.args);
  if (sent) {
    row.arg = { text: messagePreview(sent) };
    row.message = { ...sent, result: msg.result ? String(msg.result) : '' };
    // The result is shown in the detail; leaving it on the row as well only
    // took width from the message, which is what the row is for. A failure
    // keeps its reason on the row.
    if (status !== 'err' && status !== 'warn') delete row.echo;
  }
  // A skill the user invoked: the name is the subject, what they typed after
  // it is the dim part, and the SKILL.md opens as the detail.
  if (name.toLowerCase() === 'skill') {
    const args = typeof msg.args === 'string' ? tryParse(msg.args) : msg.args;
    row.toolLabel = 'Skill';
    row.arg = { text: args?.name || '', detail: args?.arguments || undefined };
    delete row.echo;
  }
  if (msg.detailUrl) row.detailUrl = msg.detailUrl;
  if (msg.images) row.images = msg.images;
  const inputLine = toolInputLine(name, msg.args);
  if (inputLine) row.inputLine = inputLine;
  if (name.toLowerCase() === 'ask_user') {
    const args = typeof msg.args === 'string' ? tryParse(msg.args) : msg.args;
    const hasQuestions = Array.isArray(args?.questions) && args.questions.length > 0;
    // A list/withdraw call (no questions) has no answers to show; only a post
    // carries a questions card.
    if (hasQuestions) row.askUser = { questions: args.questions, result: msg.result, responder: msg.askResponder };
    // Posted, not answered: the result is the server's acknowledgement, which
    // is neither an answer to quote nor a magnitude to count. The answer
    // arrives later as its own event row.
    // Antigravity's MCP result carries no `custom`, so the acknowledgement text
    // itself is the other signal.
    const acked = msg.openQuestionId || ASYNC_ASK_ACK.test(String(msg.result || ''));
    if (hasQuestions && acked && status !== 'err') {
      row.askUser.posted = true;
      row.echo = 'asked';
      row.out = '';
    }
    if (args?.action === 'reply' && msg.status === 'done') {
      row.echo = 'replied';
      row.out = '';
    }
  }
  // A finished history call shows what it retrieved, message by message,
  // instead of the text the model read; its size is what it found.
  if (name.toLowerCase() === 'history' && msg.status === 'done' && msg.result) {
    const args = typeof msg.args === 'string' ? tryParse(msg.args) : msg.args;
    const parsed = parseHistoryResult(args?.action, msg.result);
    if (parsed) {
      row.history = { action: args?.action, result: msg.result };
      const out = historyOut(parsed);
      if (out) row.out = out;
    }
  }
  if (name.toLowerCase() === 'bash' || name.toLowerCase() === 'run_with_secret') {
    const args = typeof msg.args === 'string' ? tryParse(msg.args) : msg.args;
    if (args && typeof args.command === 'string' && args.command) row.command = args.command;
  }
  const label = secretToolLabel(name);
  if (label) {
    row.toolLabel = label;
    // Agent CLIs (Gemini, ACP) have a label too, but only a password row has
    // states to tell.
    const tool = name.toLowerCase();
    if (SECRET_LABELS[tool]) {
      row.toolLabel = secretStateLabel(tool, msg, session);
      const origin = secretToolOrigin(msg.result);
      if (origin) row.arg = { text: origin };
    }
  }
  // A book write/append is an edit of a file that happens to live in the book,
  // so its detail is fused like an edit's (content panel, insertion diff)
  // without the row pretending to be the `write` tool.
  if (name.toLowerCase() === 'book') {
    const args = typeof msg.args === 'string' ? tryParse(msg.args) : msg.args;
    if (bookWrites(args)) row.detailKind = 'edit';
  }
  // A finished apply_patch carries the diffs of what it actually wrote, recorded
  // by the tool on its result. An older result without them keeps the plain
  // M/A/D text body.
  if (name.toLowerCase() === 'apply_patch' && msg.status === 'done' && Array.isArray(msg.patchFiles) && msg.patchFiles.length) {
    const files = msg.patchFiles;
    // Files past the transcript list's cap are only counted; totals stay true.
    const more = msg.patchMore || null;
    const add = files.reduce((n, f) => n + (f.add || 0), 0) + (more?.add || 0);
    const del = files.reduce((n, f) => n + (f.del || 0), 0) + (more?.del || 0);
    const total = files.length + (more?.files || 0);
    row.patchFiles = files;
    if (more) row.patchMore = more;
    // Files that arrive without their diffs (a persisted child's transcript)
    // fetch them on open from the same detail URL the row would have used.
    if (msg.detailUrl && files.some((f) => f.has_diff && !f.diff)) {
      row.patchDetailUrl = msg.detailUrl;
      delete row.detailUrl;
    }
    row.arg = { text: total === 1 ? '1 file' : `${total} files` };
    row.out = add || del ? `+${add} −${del}` : '';
    delete row.echo;
    return row;
  }
  // An owner's request to talk is one compact line: answered, or missed and why,
  // with its reason. The written question that follows is the ordinary card.
  if (name.toLowerCase() === 'request_call' && msg.callRequest) {
    const mark = callBlockModel({ call_request: msg.callRequest });
    if (mark) {
      row.toolLabel = mark.title;
      row.arg = { text: mark.reason };
      row.argTail = false;
      if (mark.reason) row.detail = mark.reason;
      // A missed or written call is not a success: amber mark, like a rejection.
      row.status = mark.answered ? 'ok' : 'warn';
      row.out = '';
      delete row.echo;
      return row;
    }
  }
  if (body && !row.history) row.body = body;
  applyPhrase(row, msg, taskTitles);
  // The tool currently in flight (status running/generating) is marked `live`
  // so ActivityLedger renders it as the unified card's live row (verb +
  // object + caret + elapsed) instead of a normal terminated row.
  if (msg.status === 'running' || msg.status === 'generating') {
    row.live = true;
    row.startedAt = msg.startedAt || null;
    // Argument-derived previews are the live signal for write/edit tools.
    // They take precedence over a concurrent tool_update tail, which remains
    // the live signal for output-oriented tools such as bash.
    if (preview && (preview.kind === 'input' || preview.kind === 'diff')) {
      if (preview.kind === 'input') {
        const full = liveFullTextLines(preview.text);
        if (full.lines.length) {
          const previewLines = full.lines.slice(-5);
          row.livePreview = {
            kind: 'text', lines: previewLines, start: full.start + full.lines.length - previewLines.length,
          };
          row.liveFull = { kind: 'text', ...full };
        }
      } else {
        // toolPreview bounds live diff input before this parser runs. Parse
        // once, then derive both the full bounded view and five-line tail so
        // unified-diff line types survive in either mode.
        const parsedLines = parseUnifiedDiff(preview.text);
        const lines = parsedLines.slice(-LIVE_FULL_MAX_LINES);
        if (lines.length) {
          const previewLines = lines.slice(-5);
          const start = (preview.totalLines ?? parsedLines.length) - lines.length;
          row.livePreview = {
            kind: 'diff', lines: previewLines, start: start + lines.length - previewLines.length,
          };
          row.liveFull = { kind: 'diff', lines, start };
        }
      }
    }
    // Incremental output of tools without an argument preview (for example,
    // bash) is carried as the last five lines for the mini-logtail.
    if (!row.livePreview && msg.streamingResult) {
      const streamingResult = msg.streamingResult.endsWith('\n')
        ? msg.streamingResult.slice(0, -1)
        : msg.streamingResult;
      const full = liveFullTextLines(streamingResult);
      if (full.lines.length) {
        const tailLines = full.lines.slice(-5);
        row.liveTail = tailLines.join('\n');
        // This is the zero-based index of the first visible line in the
        // bounded stream. The ledger uses it for stable line keys as the tail
        // rolls without splitting the unbounded output again.
        row.liveTailStart = full.start + full.lines.length - tailLines.length;
        row.liveFull = { kind: 'text', ...full };
      }
    }
  }
  return row;
}

const SECRET_LABELS = {
  run_with_secret: { needed: 'Password needed', using: 'Using a password', used: 'Password used', unused: 'Password not used', refused: 'Password not given', unknown: 'Password' },
  browser_fill_secret: { needed: 'Sign-in needed', using: 'Signing in', used: 'Signed in', refused: 'Not signed in', unknown: 'Sign-in' },
};

// secretStateLabel says what is known of a password row: it is being asked for,
// on its way, used, or was never given. When neither the pending requests nor
// the result tell, it names the action and claims nothing.
function secretStateLabel(tool, msg, session) {
  const say = SECRET_LABELS[tool];
  const browser = tool === 'browser_fill_secret';
  if (msg.status === 'generating') return say.unknown;
  if (msg.status === 'running') {
    // A call id belongs to one conversation (some providers count from one), so
    // only what this one asked for counts. The names are the server's:
    // secretaction.Requester.
    const requester = session?.secretRequester ?? 'main';
    const pending = (session?.pendingSecrets || []).filter((r) => (r.kind === 'browser') === browser && r.requester === requester);
    const mine = (r) => r.toolCallId === msg.tool_call_id;
    if (pending.some((r) => r.toolCallId && mine(r))) return say.needed;
    return pending.some((r) => !r.toolCallId) ? say.unknown : say.using;
  }
  const result = typeof msg.result === 'string' ? msg.result.trimEnd() : '';
  if (msg.status === 'rejected' || /^(?:Error: )?cancelled$/.test(result)) return say.refused;
  if (browser) return msg.status === 'done' ? say.used : say.unknown;
  // The tool closes its report with how many prompts it answered; the command's
  // own output comes before.
  const report = result.split('\n').slice(-4).reverse().map((line) => (
    /^\d+ (?:password prompts?|prompts?) answered(?: \(.*\d password.*\))?\.$/.test(line) && line.includes('password') ? say.used
      : line.startsWith('No prompt was answered: ') ? say.unused : ''
  )).find(Boolean);
  return report || say.unknown;
}

// applyPhrase makes the row of one of moa's own tools say what it did. The
// acknowledgement it answered with ("Created task #12: …") only repeats it, so
// it leaves the row; a failure keeps its reason, and an answer keeps its words.
function applyPhrase(row, msg, taskTitles) {
  const args = typeof msg.args === 'string' ? tryParse(msg.args) : msg.args;
  // An answer to a question posted the blocking way is its result, not an
  // acknowledgement. Without its output, or with one that is not what the act
  // answers when it works, a call is not known to have worked: the row names
  // the act only, unmarked, and says what came back.
  const answered = msg.status === 'done' && row.askUser && !row.askUser.posted;
  const ack = msg.status === 'done' && !msg.outputNotLoaded && !answered ? ackOf(msg.tool_name, args, msg.result, taskTitles?.given.get(Number(args?.id))) : null;
  const status = msg.outputNotLoaded || (ack && !ack.known) ? 'unknown' : msg.status;
  const phrase = toolPhrase(msg.tool_name, args, status, msg.result);
  if (!phrase) return;
  row.toolLabel = phrase.label;
  row.arg = { text: phrase.text };
  if (phrase.ref) {
    row.arg.ref = phrase.ref;
    const title = phrase.ref.kind === 'task' && taskTitles?.shown.get(phrase.ref.id);
    if (title) row.arg.text = title;
  }
  if (row.message) row.message = { ...row.message, target: '' };
  if (phrase.detail) row.arg.said = phrase.detail;
  if (!phrase.code) row.arg.prose = true;
  row.argTail = !!phrase.code && String(msg.tool_name).toLowerCase() === 'book';
  row.phrase = true;
  // What the fold counts it as, whatever each call did with it.
  row.countAs = COUNT_AS[toolToken(msg.tool_name)] || toolToken(msg.tool_name);
  if (ack) {
    delete row.echo;
    row.out = ack.read ? searchCount(msg) : '';
    if (row.message) row.message = { ...row.message, result: '' };
    // The acknowledgement repeats the row; anything else in it is a note, on
    // the row and whole when it opens.
    if (!ack.read && row.body === msg.result) delete row.body;
    if (!ack.known) row.status = 'unknown';
    if (ack.rest) {
      row.note = ack.rest;
      row.noteLine = ack.line;
      // The store may know the title this conversation does not.
      if (ack.titleOf) row.ackBy = { id: ack.titleOf, name: msg.tool_name, args, result: msg.result };
    }
  } else if (row.echo) {
    row.echo = row.echo.replace(/^Error: /, '');
  }
}

const COUNT_AS = {
  tasks: 'task', sessions: 'session', book: 'book page', notify: 'post', ask_user: 'question',
  converse: 'message', react: 'reaction', memory: 'memory note',
};

// searchCount is how much a search or a list found, when the tool says it.
function searchCount(msg) {
  if (/^(?:No |Nothing )/.test(msg.result || '')) return 'none';
  const m = /^(?:Showing \d+ of )?(\d+)(?: matching)? (files?|sessions?|memories)\b/.exec(String(msg.result || '').replace(/\(s\)/, 's'));
  return m ? `${m[1]} ${m[1] === '1' ? m[2].replace(/s$/, '').replace(/ie$/, 'y') : m[2]}` : '';
}

// reportsOf reads a report message once: the transcript is projected again on
// every streamed frame and the message does not change.
const parsedReports = new WeakMap();
function reportsOf(msg) {
  let entries = parsedReports.get(msg);
  if (!entries) {
    entries = parseReports(joinText(msg.content), Array.isArray(msg.custom.sessions) ? msg.custom.sessions : []);
    parsedReports.set(msg, entries);
  }
  return entries;
}

// factsOf is reportsOf for a heartbeat.
const parsedHeartbeats = new WeakMap();
function factsOf(msg, count) {
  let facts = parsedHeartbeats.get(msg);
  if (!facts) {
    facts = parseHeartbeat(joinText(msg.content), count);
    parsedHeartbeats.set(msg, facts);
  }
  return facts;
}

// markLatestReports says which is the last report of each question, and of each
// session's errors: only that one can still be waiting. A later report does not
// settle it — a session that left a question open keeps working and reporting.
function markLatestReports(blocks) {
  const seen = new Set();
  for (let i = blocks.length - 1; i >= 0; i--) {
    if (!blocks[i].reports?.length) continue;
    blocks[i].latest = blocks[i].reports.map(() => false);
    for (let n = blocks[i].reports.length - 1; n >= 0; n--) {
      const { id, waits, askId } = blocks[i].reports[n];
      const what = `${waits}:${askId || id}`;
      if (!waits || seen.has(what)) continue;
      seen.add(what);
      blocks[i].latest[n] = true;
    }
  }
}

// taskTitlesOf maps the tasks this conversation names to their titles, for a
// call that only carries the number: the one to show, and every one a call gave
// it, which are the ones an acknowledgement is checked against.
function taskTitlesOf(messages, session) {
  const shown = new Map();
  const given = new Map();
  for (const msg of messages) {
    if (msg?._type !== 'tool_start' || msg.tool_name !== 'tasks' || msg.status !== 'done') continue;
    try {
      const own = taskTitleGiven(typeof msg.args === 'string' ? tryParse(msg.args) : msg.args, msg.result);
      if (own) given.set(own[0], [...(given.get(own[0]) || []), own[1]]);
      const found = own || taskTitleIn(msg.result);
      if (found) shown.set(...found);
    } catch (error) { rememberFailure(session, msg, error); }
  }
  return { shown, given };
}

// liveFullTextLines retains the newest streaming content within a fixed DOM
// budget. Streaming appends, so dropping from the front preserves the useful
// current output while avoiding an unbounded projection or scroll surface.
function liveFullTextLines(text) {
  if (!text) return { lines: [], start: 0 };
  let normalized = String(text);
  if (normalized.endsWith('\n')) normalized = normalized.slice(0, -1);
  if (!normalized) return { lines: [], start: 0 };
  // Count without allocating a full lines array. This remains linear in time
  // but avoids the per-delta split allocation that the bounded tail prevents.
  const totalLines = countLines(normalized);
  const charTail = normalized.length > LIVE_FULL_MAX_CHARS
    ? normalized.slice(-LIVE_FULL_MAX_CHARS)
    : normalized;
  const boundedLines = charTail.split('\n');
  const lines = boundedLines.slice(-LIVE_FULL_MAX_LINES);
  return { lines, start: totalLines - lines.length };
}

function countLines(text) {
  let count = 1;
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) === 10) count++;
  }
  return count;
}

// toolToken maps a raw tool name to the token the ledger row uses for its icon/label
// (the keys of TOOL_ICONS). Unknown tools fall through as their lowercase name.
function toolToken(name) {
  return (name || 'tool').toLowerCase();
}

// deriveOut produces the right-hand MEASURE of a ledger row: how much output
// the call produced, and nothing else. It used to return either a measure
// ("232 lines") or the raw result text, in the same slot with the same style,
// so the slot said two incompatible things and nothing told them apart — and
// an unbounded sentence in that cell is what ate the row's own tool name.
// The text half now lives in `deriveEcho`, which is a different field with a
// different rendering, so the mixing is gone where it started rather than
// being papered over in CSS.
//
// A failed call has no measure: counting the lines of a failure says nothing,
// and the slot is better spent on the reason, which the echo carries.
function deriveOut(msg) {
  if (msg.status === 'error' || msg.status === 'rejected') return '';
  if (msg.status === 'running' || msg.status === 'generating') return '';
  const result = msg.result;
  if (!result) return '';
  const lines = String(result).split('\n');
  // A single-line result is not a magnitude: "1 line" is noise next to the
  // line itself, which the echo shows.
  return lines.length > 1 ? `${lines.length} lines` : '';
}

// deriveEcho is the row's one-line ANSWER: the result of a call that produced
// a single line, or — when the call failed or was rejected — the first line of
// the failure, which is the only part of it worth reading at a glance.
//
// Errors stop being a special case here. They used to write the word `error`
// beside a mark that already said so; now they echo their result like every
// other row and the status colours it. That is the whole fix: one branch
// removed, and the space it wasted spent on why it failed.
function deriveEcho(msg) {
  if (msg.status === 'running' || msg.status === 'generating') return '';
  const result = msg.result;
  if (!result) return '';
  const text = String(result);
  const failed = msg.status === 'error' || msg.status === 'rejected';
  // A multi-line success already reports its size and opens its full body; it
  // has no single answer to quote, so quoting its first line would be a lie
  // about how much there is.
  if (!failed && text.includes('\n')) return '';
  const first = text.split('\n').find((line) => line.trim()) || '';
  // The visible width is bounded by the cell, which ellipsises; this cap only
  // keeps a runaway single-line result out of the projection.
  return first.trim().slice(0, ECHO_MAX_CHARS);
}

const ECHO_MAX_CHARS = 120;

// isUnifiedDiff decides whether a diff string is a REAL unified diff that
// belongs in a completed diff sibling — i.e. it has a `@@` hunk header or the
// `--- ` file header. The line-numbered formatDiff fallback is only shown in
// the live argument preview, never promoted to a completed sibling.
function isUnifiedDiff(text) {
  if (!text) return false;
  if (text.startsWith('--- ')) return true;
  return /(^|\n)@@/.test(text);
}

// toDiffBlock returns a full-width diff sibling for an edit that carries a real
// server unified diff, or null. It reuses toolPreview to detect a diff preview,
// but only emits a block when the text is an actual unified diff; formatDiff's
// argument-time fallback stays inline on a live row.
function toDiffBlock(msg) {
  const name = msg.tool_name || '';
  const preview = toolPreview(name, msg.args, msg.result, msg.status, msg.start_line);
  if (!preview || preview.kind !== 'diff') return null;
  const args = typeof msg.args === 'string' ? tryParse(msg.args) : (msg.args || {});
  // A book append has no server diff to wait for: the appended text IS the
  // insertion, and formatDiff's numbered rows are what toolPreview built from
  // it. isUnifiedDiff would reject them, so the exception is stated here
  // rather than by loosening what counts as a unified diff everywhere.
  const bookAppend = name.toLowerCase() === 'book' && args && args.action === 'append';
  if (!bookAppend && !isUnifiedDiff(preview.text)) return null;
  return {
    type: 'diff',
    filename: (args && args.path) || '',
    diffText: preview.text,
    startLine: msg.start_line,
  };
}

// toSessionMessageBlock returns the owner's message to one of its sessions —
// `sessions` send/new/answer — as its own block, or null for every other call.
//
// Only a DONE call: a failure has no message to show, and its ledger row
// carries the reason, which is the same rule toFileBlock follows.
//
// `new` has no session_id in its arguments — the session did not exist yet —
// so the id comes from the result line the tool writes ("Started session <id>
// in <cwd>."). Without it the block could name the child but not open it.
function toSessionMessageBlock(msg) {
  if ((msg.tool_name || '').toLowerCase() !== 'sessions' || msg.status !== 'done') return null;
  const args = typeof msg.args === 'string' ? tryParse(msg.args) : (msg.args || {});
  const action = args && args.action;
  if (action !== 'send' && action !== 'new' && action !== 'answer') return null;
  const result = String(msg.result || '');
  // One that did not answer what a delivery answers stays a row, which says so.
  const ack = ackOf('sessions', args, result);
  if (msg.outputNotLoaded || !ack.known) return null;
  const block = {
    type: 'session_message',
    action,
    sessionId: String((args && args.session_id) || '').trim(),
    text: '',
    result,
    ...(ack.rest ? { extra: ack.rest } : {}),
  };
  if (action === 'new') {
    const started = result.match(/Started session (\S+?) in /);
    if (started) block.sessionId = started[1];
    block.text = String((args && args.text) || '');
    if (args.cwd) block.cwd = String(args.cwd);
    if (args.model) block.model = String(args.model);
    if (args.thinking) block.thinking = String(args.thinking);
    if (args.title) block.title = String(args.title);
  } else if (action === 'send') {
    block.text = String((args && args.text) || '');
    // The session was working, so it reads this at its next step. The tool
    // says so in its result and the owner should not have to open it to know.
    if (/^Queued for /.test(result)) block.note = 'Queued';
    if (/^Skipped the pending question/.test(result)) block.note = 'Question skipped · Queued';
  } else {
    block.answers = Array.isArray(args && args.answers) ? args.answers.map((a) => String(a)) : [];
    block.askId = String((args && args.ask_id) || '');
  }
  // Nothing to show beats an empty card: an answer with no answers and a
  // message with no text and no target are not worth a block.
  if (!block.sessionId && !block.text && !(block.answers || []).length) return null;
  return block;
}

function tryParse(s) {
  try { return JSON.parse(s); } catch { return null; }
}

// toFileBlock returns a full-width file-card sibling for a finished send_file
// tool call whose result ends in a valid JSON file descriptor (see
// data/util/file-card.js#parseFileCardData), or null. Mirrors toDiffBlock:
// only emitted for the DONE status (errors keep their raw ledger text so the
// failure reason stays visible).
function toFileBlock(msg) {
  const name = (msg.tool_name || '').toLowerCase();
  if (name !== 'send_file' || msg.status !== 'done') return null;
  const data = parseFileCardData(msg.result);
  if (!data) return null;
  return {
    type: 'file',
    file: {
      name: data.name,
      size: data.size,
      mime: data.mime,
      url: data.url,
      // Optional visual metadata from send_file. Absent in older transcripts
      // and in clients that never sent them; the file name is the fallback.
      ...(typeof data.title === 'string' ? { title: data.title } : {}),
      ...(typeof data.description === 'string' ? { description: data.description } : {}),
    },
  };
}

// liveSubagents divides session.subagents (a map keyed by job_id, or an array)
// into the LIVE real subagents and LIVE async bash jobs (kind:'bash'). Only
// entries with status running/cancelling are kept — terminated ones already
// live in session.messages — and anything whose job_id already appeared in
// messages is dropped for robustness (dedup). Exported so the AgentTray
// derives its live chips from the SAME rule the stream uses, rather than
// duplicating "which subagents are alive" logic.
export function liveSubagents(subagents, seenJobIds) {
  const subs = [];
  const bash = [];
  if (!subagents) return { subs, bash };
  const list = Array.isArray(subagents) ? subagents : Object.values(subagents);
  for (const s of list) {
    if (!s) continue;
    if (s.status !== 'running' && s.status !== 'cancelling') continue;
    if (s.jobId && seenJobIds && seenJobIds.has(String(s.jobId))) continue;
    if (s.kind === 'bash' && !s.ownerAgentId) bash.push(s);
    else subs.push(s);
  }
  return { subs, bash };
}

// agentAction describes what a running subagent is doing right now: the last
// in-flight tool, or a generic "Working" when only text is streaming.
function agentAction(sub) {
  if (sub.providerExecution?.phase === 'provider_wait') return sub.providerExecution?.wait?.kind === 'quota_confirmed' ? (sub.providerExecution.wait.scope === 'five_hour' ? 'Waiting for 5h quota' : 'Waiting for weekly quota') : 'Waiting to retry provider';
  if (sub.providerExecution?.phase === 'awaiting_provider') return 'Waiting for provider';
  const msgs = Array.isArray(sub.messages) ? sub.messages : [];
  for (let i = msgs.length - 1; i >= 0; i--) {
    const m = msgs[i];
    if (m && m._type === 'tool_start' && (m.status === 'running' || m.status === 'generating')) {
      return m.tool_name || 'Working';
    }
  }
  return 'Working';
}

// liveAgent builds one FanoutBlock agent descriptor for a live subagent.
// Shape (see FanoutBlock.jsx): { id, name, accent, state, action?, time? }.
// Exported so the AgentTray/SubagentView derive the SAME descriptor (identity
// accent, live action) instead of reimplementing it.
export function liveAgent(sub, i) {
  const agent = {
    id: sub.jobId,
    name: subagentLabel(sub),
    accent: FANOUT_ACCENTS[i % FANOUT_ACCENTS.length],
    state: 'running',
  };
  const action = agentAction(sub);
  if (action) agent.action = action;
  const time = sub.usage && formatElapsed(sub.usage.elapsedMs);
  if (time) agent.time = time;
  return agent;
}

// ── Delegation block (SUBAGENTS-REDESIGN-SPEC §1) ──────────────────────────
// A whole wave of subagents in one assistant turn is projected as a single
// { kind:'delegation' } block: live subs mutate in place and terminated ones
// fold to a ✓/✗ row with a short result chip — instead of the old pile of raw
// subagent ledger rows + system line + toast + fanout. Only SYNC live subs are
// projected inline; async live subs (and all bash) live in the LiveBar, not
// here ("async in the dock, sync inline"). Terminated cards of BOTH kinds fold
// inline as history so nothing an agent did is ever lost.

// delegationRunningAgent builds a running agent row from a live subagent.
function delegationRunningAgent(sub, accentIdx, sent = null) {
  const agent = {
    id: sub.jobId,
    name: subagentLabel(sub),
    accent: FANOUT_ACCENTS[accentIdx % FANOUT_ACCENTS.length],
    state: 'running',
    bashJobs: [],
    // A live job is always addressable: it is the session's own entry.
    openable: true,
    // Same rule as the subagent view's canPromote: the backend only accepts a
    // promote while a sync job is exactly 'running' ('cancelling' is refused).
    promotable: sub.status === 'running' && sub.async !== true,
  };
  const action = agentAction(sub);
  if (action) agent.action = action;
  attachSent(agent, sent || toolMessage('subagent', { task: sub.task }), sub.title);
  // Prefer the backend's cumulative elapsed; fall back to wall-clock since the
  // job started (usage.elapsedMs isn't populated on live subagent entries).
  const elapsedMs = (sub.usage && sub.usage.elapsedMs) ||
    (sub.startedAtMs ? Date.now() - sub.startedAtMs : 0);
  const time = formatElapsed(elapsedMs);
  if (time) agent.time = time;
  return agent;
}

// delegationDoneAgent builds a terminated agent row from a subagent card
// (tool_name 'subagent', keyed `subagent-<jobId>` or legacy `subagent_<index>`)
// comes from session.subagents (the completed entry keeps its accentIndex).
function delegationDoneAgent(msg, accent, jobIDOverride, openable = true, entry = null, sent = null) {
  const jobId = jobIDOverride || String(msg.tool_call_id || '').replace(/^subagent[-_]/, '');
  const failed = msg.status === 'error' || msg.status === 'failed' || msg.status === 'cancelled';
  const agent = {
    id: jobId,
    // Same precedence a live row uses: the card carries the task the model
    // sent and, after a reload, the title the init outcome restored; the
    // session entry carries them while the child is still known; the job id is
    // only the last resort.
    name: subagentLabel({
      title: (entry && entry.title) || msg.subagentTitle,
      task: (msg.args && msg.args.task) || (entry && entry.task),
      model: (entry && entry.model) || (msg.args && msg.args.model),
      jobId,
    }),
    accent: accent || FANOUT_ACCENTS[0],
    state: failed ? (msg.status === 'cancelled' ? 'cancelled' : 'failed') : 'done',
    bashJobs: [],
    // Drives the Conversation affordance: a row whose id names no real child
    // must not offer to open one (see projectStream's `openable`).
    openable: !!openable,
  };
  const outcome = msg.status === 'error' || msg.status === 'failed'
    ? (msg.error || msg.result)
    : msg.result;
  const chip = outcome ? shortLabel(stripDecoration(firstLine(outcome)), 120) : '';
  if (chip) agent.chip = chip;
  if (msg.result) agent.result = String(msg.result);
  if (msg.error || ((msg.status === 'error' || msg.status === 'failed') && msg.result)) {
    agent.error = String(msg.error || msg.result);
  }
  // The original call is whole; the card's own args are cut (and know no
  // `resume`), so they are only the fallback when the call is not in the log.
  attachSent(agent, sent || toolMessage('subagent', msg.args), (entry && entry.title) || msg.subagentTitle);
  if (msg.excerpt) agent.excerpt = true;
  return agent;
}

// attachSent puts what the parent told a child on its agent row. The name only
// holds the head of it (or the title that replaced it), so the row repeats it
// as a line of its own for a resume or a titled child.
function attachSent(agent, sent, title) {
  if (!sent) return;
  agent.message = sent;
  agent.sentPreview = sent.target !== 'new subagent' || !!title;
}

// subagentCallMessages maps a job id to what its launching `subagent` call said.
// Completion cards (`subagent-<id>`) are not calls; the call's job comes from
// the live entry that names it as origin, or from the result it recorded.
function subagentCallMessages(messages, originToolCalls, session) {
  const byJob = new Map();
  for (const msg of messages) {
    if (!msg || msg._type !== 'tool_start' || msg.tool_name !== 'subagent') continue;
    const id = String(msg.tool_call_id || '');
    if (/^subagent[-_]/.test(id)) continue;
    const origin = originToolCalls.byID.get(id);
    const jobId = origin ? String(origin.jobId) : msg.subagentJobId;
    if (!jobId) continue;
    if (brokenMessages.has(msg)) continue;
    try {
      const sent = toolMessage('subagent', msg.args);
      if (sent) byJob.set(String(jobId), sent);
    } catch (error) { rememberFailure(session, msg, error); }
  }
  return byJob;
}

// delegationSummary counts states for the block header (·N done ·N failed
// ·N cancelled). A cancelled agent did not fail: the header says so in words.
function delegationSummary(agents) {
  let done = 0, failed = 0, cancelled = 0;
  for (const a of agents) {
    if (a.state === 'done') done++;
    else if (a.state === 'failed') failed++;
    else if (a.state === 'cancelled') cancelled++;
  }
  return { total: agents.length, done, failed, cancelled };
}

// finalizeDelegations walks the projected tree, attaches a summary to every
// delegation block, and settles a block (settled:true) only when no agent is
// still running — a settled block auto-collapses to its header line, a live one
// stays expanded (SUBAGENTS-REDESIGN-SPEC §1.3). Delegation blocks are nested
// inside document blocks.
function finalizeDelegations(blocks) {
  for (const b of blocks) {
    // A live turn's document has kind 'streaming' instead of 'document'; both
    // carry inner blocks, so match on the presence of a blocks array.
    if (b && Array.isArray(b.blocks)) {
      for (const inner of b.blocks) {
        if (inner && inner.type === 'delegation') finalizeDelegation(inner);
      }
    }
  }
}

function finalizeDelegation(d) {
  d.summary = delegationSummary(d.agents);
  const anyRunning = d.agents.some((a) => a.state === 'running');
  d.settled = !anyRunning;
}

// askedAs — the session's own question under an answer the user gave to its
// owner's version of it.
function askedAs(custom) {
  return Array.isArray(custom.asked_as) && custom.asked_as.length ? [`This session had asked: ${custom.asked_as.join(' · ')}`] : [];
}
