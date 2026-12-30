// subagent-view-model.js — PURE projection for the SubagentView. Given the
// store's `session` object and the job_id being viewed, it derives everything
// the view needs (identity accent, sibling rail, terminal state + outcome
// banner) WITHOUT any preact/DOM. It reuses the same live-subagent rules as the
// stream projection (liveSubagents/liveAgent/FANOUT_ACCENTS) so the fork's
// accent and its siblings never diverge from the fanout block it zooms into.
//
// The heart of the "zero divergence" contract: the sub-conversation body is
// projected by the very same projectStream() the parent stream uses — so a
// subagent transcript renders with the identical ledger/diff/prose
// pipeline. This module only computes the FRAME (accent, siblings,
// task card text, terminal outcome); the body is projectStream(subSession).

import {
  FANOUT_ACCENTS,
  liveSubagents,
  liveAgent,
  seenJobIdsOf,
  projectStream,
  subagentAccentIndex,
  subagentLabel,
} from './stream-model.js';
import { containChatErrors, reportChatError } from './chat-error.js';
import { shortModel, modelCodename } from './util/format.js';
import { activityText, formatElapsed } from './util/activity.js';

const TERMINAL_STATUSES = new Set(['completed', 'failed', 'cancelled', 'error', 'done', 'interrupted']);

// countActions counts the tool rows in the child's transcript — what the
// folded work log promises ("Work log · 4 actions"). It counts what is
// actually in the record, so the number can never claim more evidence than
// the disclosure holds.
function countActions(sub) {
  const msgs = Array.isArray(sub.messages) ? sub.messages : [];
  let n = 0;
  for (const m of msgs) if (m && m._type === 'tool_start') n++;
  return n;
}

// firstLine returns the first line of a (possibly multi-line) string.
function firstLine(str) {
  if (!str) return '';
  const nl = str.indexOf('\n');
  return nl < 0 ? str : str.slice(0, nl);
}

// codenameOf derives a short, breadcrumb-friendly label. It defers to the ONE
// shared identity rule (stream-model's subagentLabel) so the breadcrumb never
// diverges from the dock chip or the delegation row; only the breadcrumb's
// tighter width is local.
function codenameOf(sub) {
  return subagentLabel(sub, 32);
}

// accentForIndex is the identity color for a fanout slot (never a state color).
function accentForIndex(i) {
  return FANOUT_ACCENTS[((i % FANOUT_ACCENTS.length) + FANOUT_ACCENTS.length) % FANOUT_ACCENTS.length];
}

// terminalOutcome maps a terminal status to the outcome-banner variant.
//   completed/done → 'completed' (green)
//   failed/error   → 'failed'    (red)
//   cancelled      → 'cancelled' (neutral / grey thread)
function terminalOutcome(status) {
  if (status === 'interrupted') return 'interrupted';
  if (status === 'failed' || status === 'error') return 'failed';
  if (status === 'cancelled') return 'cancelled';
  return 'completed';
}

// lastError extracts the real failure text for a failed subagent: the last
// tool row that errored, else the subagent's own result/streaming text. Returns
// '' when nothing usable is present (the banner then shows a generic message
// rather than "undefined").
function lastError(sub) {
  const msgs = Array.isArray(sub.messages) ? sub.messages : [];
  for (let i = msgs.length - 1; i >= 0; i--) {
    const m = msgs[i];
    if (m && m._type === 'tool_start' && m.status === 'error' && m.result) {
      return String(m.result);
    }
  }
  return String(sub.result || sub.streamingText || '');
}

// resultChip returns a short result string for a completed subagent, or ''. No
// structured result_chip exists yet (SUBAGENT-VIEW-SPEC §9.4 [BACKEND]); we use
// the first line of the free-text result as a best-effort chip.
function resultText(sub) {
	if (sub.result) return String(sub.result);
	for (let i = (sub.messages || []).length - 1; i >= 0; i--) {
		const m = sub.messages[i];
		if (m?.role !== 'assistant') continue;
		const text = Array.isArray(m.content) ? m.content.filter((b) => b?.type === 'text').map((b) => b.text || '').join('') : m.text;
		if (text) return String(text);
	}
	return '';
}

function resultChip(sub) {
	const line = firstLine(resultText(sub)).trim();
  if (!line) return '';
  return line.length > 60 ? line.slice(0, 59) + '…' : line;
}

// lastProgress describes how far a CANCELLED child actually got, using only
// what the record holds: the tools it ran, newest last. It returns '' when the
// transcript shows nothing — an honest blank, never a claim like "nothing was
// written", which the system cannot prove.
function lastProgress(sub) {
  const msgs = Array.isArray(sub.messages) ? sub.messages : [];
  const seen = [];
  for (const m of msgs) {
    if (!m || m._type !== 'tool_start') continue;
    const name = m.tool_name || 'tool';
    if (seen[seen.length - 1] !== name) seen.push(name);
  }
  if (seen.length === 0) return '';
  const tail = seen.slice(-4);
  return tail.join(' → ');
}

// subagentView is the single entry point. Returns null when the viewed job_id
// no longer exists in the session (the "rebound": the caller clears
// viewingSubagent and falls back to the parent). Otherwise a plain descriptor:
//
//   {
//     jobId, name, errand, accent, model, task, async,
//     status, terminal:boolean, outcome:'completed'|'failed'|'cancelled'|null,
//     resultChip, error, usage, actionCount?, lastProgress?,
//     siblings:[{ id, name, accent, action?, time?, active }],  // [] when alone
//     blocks:[...],           // projectStream() of the sub-conversation
//     action?, elapsed?,      // live now-line segments (omitted when absent)
//   }
export function subagentView(session, jobId) {
  try { return projectSubagent(session, jobId); }
  catch (error) {
    if (!containChatErrors()) throw error;
    reportChatError(error, session?.id, 'subagent');
    return null;
  }
}

function projectSubagent(session, jobId) {
  if (!session || !jobId) return null;
  const subs = normalizeSubagents(session.subagents);
  const sub = subs[jobId];
  if (!sub) return null; // rebound — the subagent was pruned

  const seen = seenJobIdsOf(session.messages);
  const { subs: live } = liveSubagents(subs, seen);
  const liveIdx = live.findIndex((s) => String(s.jobId) === String(jobId));

  // Identity accent: STABLE for the subagent's whole life, derived from its
  // position in session.subagents' insertion order — never from the live
  // index. The live index shifts whenever a sibling finishes (it drops out of
  // the live set), which would otherwise repaint every remaining sibling's
  // color; a fanout/tray/view must all agree on one color per subagent for as
  // long as it exists.
  const stableIdx = subagentAccentIndex(subs, jobId);
  const accent = accentForIndex(stableIdx);

  // Sibling rail: the OTHER live subagents of the same fanout. Only a real
  // fanout (2+ live) shows a rail; a lone subagent shows none.
  let siblings = [];
  if (live.length >= 2) {
    siblings = live.map((s) => {
      const a = liveAgent(s, subagentAccentIndex(subs, s.jobId));
      const chip = {
        id: a.id,
        name: a.name,
        accent: a.accent,
        active: String(s.jobId) === String(jobId),
      };
      if (a.action) chip.action = a.action;
      if (a.time) chip.time = a.time;
      return chip;
    });
  }

  const status = sub.status || 'running';
  const terminal = TERMINAL_STATUSES.has(status);
  const outcome = terminal ? terminalOutcome(status) : null;

  let blocks;
  const view = {
    jobId,
    name: codenameOf(sub),
    // The errand VERBATIM: what the parent actually asked for. The name above
    // is its label (a generated title, or its first line); this is the whole
    // instruction, which the record shows as the child's first message.
    errand: sub.task || '',
    accent,
    // The model label is the SHORT ALIAS ("Terra"), same as the parent header's
    // ModelPill (modelCodename), never the raw id ("gpt-5.6-terra"). Falls back
    // to the provider-stripped id when the model carries no known codename.
    model: modelCodename(sub.model) || shortModel(sub.model) || sub.model || '',
    // The RAW model the child was spawned with, kept alongside the codename:
    // the model catalog is keyed by identity ("gpt-6-astra"), and a codename
    // ("Astra") matches no catalog entry, so the thinking meter needs this.
    modelSpec: sub.model || '',
    thinking: sub.thinking || 'off',
    daybreak: !!sub.daybreak,
    providerExecution: sub.providerExecution || null,
    lifecycleUnverified: !!sub.lifecycleUnverified,
    task: sub.task || '',
    async: !!sub.async,
    status,
    terminal,
    outcome,
    siblings,
    // Read only inside the transcript boundary, not while building the header.
    get blocks() {
      return blocks ??= projectStream({
        id: session.id,
        messages: sub.messages,
        streamingText: sub.streamingText,
        thinkingText: sub.thinkingText,
        // The parent holds every pending request, its subagents' included.
        pendingSecrets: session.pendingSecrets,
        secretRequester: `subagent · ${jobId}`,
      });
    },
    usage: sub.usage || null,
    // How full the CHILD's own window is (0-100), or -1 when its model has no
    // known window. The parent's reading is never substituted: a status line
    // inside the fork describes the fork.
    contextPercent: Number.isInteger(sub.contextPercent) ? sub.contextPercent : -1,
  };

  if (terminal) {
    view.actionCount = countActions(sub);
    // Duration of a FINISHED run, only when both anchors are known. Omitted
    // rather than guessed: "Completed" alone is true, "Completed in 0s" is not.
    if (sub.startedAtMs && sub.finishedAtMs && sub.finishedAtMs >= sub.startedAtMs) {
      const done = formatElapsed(sub.finishedAtMs - sub.startedAtMs);
      if (done) view.elapsed = done;
    }
    if (outcome === 'failed') view.error = lastError(sub);
    if (outcome === 'interrupted') view.error = 'Continue explicitly with this saved child transcript to resume.';
    if (outcome === 'completed') {
      view.result = resultText(sub);
      view.resultChip = resultChip(sub);
    }
    if (outcome === 'cancelled') {
      // What it had actually done, and nothing more. The system cannot prove
      // that nothing was written, so the screen does not say so.
      view.lastProgress = lastProgress(sub);
    }
  } else {
    // Live now-line segments. The action (last in-flight tool / "Working")
    // comes from liveAgent when this subagent is in the live set; elapsed is
    // derived
    // from the backend-anchored startedAtMs (started_at_ms) when present, so
    // it keeps counting across a reconnect instead of resetting. Omitted
    // (never "undefined"/"NaN") when the anchor isn't known.
    if (liveIdx >= 0 && !sub.lifecycleUnverified) {
      const a = liveAgent(live[liveIdx], stableIdx);
      if (a.action) view.action = a.action;
      // Reuse the shared activity mapping so this reads like the main agent,
      // rather than exposing a raw tool token.
      const label = activityText({
        messages: sub.messages,
        streamingText: sub.streamingText,
        thinkingText: sub.thinkingText,
        state: 'running',
        providerExecution: sub.providerExecution,
        runStartedAtMs: sub.startedAtMs,
      });
      if (label) view.action = label;
    }
    if (!sub.lifecycleUnverified && sub.startedAtMs && sub.providerExecution?.phase !== 'provider_wait' && sub.providerExecution?.phase !== 'awaiting_provider') {
      const elapsed = formatElapsed(Date.now() - sub.startedAtMs);
      if (elapsed) view.elapsed = elapsed;
    }
  }

  return view;
}

// normalizeSubagents accepts session.subagents as either a map keyed by
// job_id (the common shape) or an array of subagent records, returning a
// map keyed by jobId either way. Mirrors stream-model's liveSubagents, which
// already tolerates both shapes.
function normalizeSubagents(subagents) {
  if (!subagents) return {};
  if (!Array.isArray(subagents)) return subagents;
  const out = {};
  for (const s of subagents) {
    if (s && s.jobId) out[s.jobId] = s;
  }
  return out;
}

// canPromote decides whether the promote action is offered: only a
// synchronous (blocking) subagent that is CURRENTLY running can be promoted —
// the backend only accepts the promote call while status is exactly
// 'running' (a 'cancelling' subagent, though not terminal, can no longer be
// promoted).
export function canPromote(view) {
  return !!view && view.status === 'running' && !view.async;
}
