// WebSocket session-level event handling.

import { mergeReactions } from './reactions.js';
import { triggerFailed, triggerDone, addSessionToast } from '../notifications.js';
import { store, setState, updateSession, visibleSessionIds } from '../store.js';
import { resetOlderHistory } from '../history-paging.js';
import { closeHistoryWindow } from '../history-window.js';
import { normalizeHistory } from './history.js';
import { placeFreshMarker } from '../start-fresh.js';
import { placeColdMarker, setKeepToolWork } from '../cold-return.js';
import { parseCacheUsage } from '../cache-usage.js';
import { nextRunEpoch } from './init.js';
import { normalizeBackgroundCompaction } from './shared.js';
import { markUnseen, acknowledgeVisibleLiveAttention, flashSession } from './attention.js';
import { normalizeErrorDetail, sameErrorDetail } from '../provider-error.js';
import { claimProviderToast, loadProviderStatus } from '../providers.js';
import { newerProviderExecution } from '../provider-wait.js';

export function handleWsProviderExecution(id, data) {
  const sess = store.get().sessions[id];
  if (!sess) return;
  updateSession(id, { providerExecution: newerProviderExecution(sess.providerExecution, data) });
}

export function handleWsStateChange(id, data, seq = 0) {
  const state = store.get();
  const prev = state.sessions[id];
  const wasRunning = prev && (prev.state === 'running' || prev.state === 'permission');
  // A compaction settles through the state machine (the bus transitions to
  // error before publishing its terminal event), so a failure arrives here as a
  // plain error state. Read the flag BEFORE the patch clears it, so the toast
  // can name what actually failed instead of blaming "the run".
  const wasCompacting = prev?.compacting === true;
  const detail = normalizeErrorDetail(data.error_detail);
  const patch = {
    state: data.state,
    error: data.error || null,
    errorDetail: detail && sameErrorDetail(prev?.errorDetail, detail) ? prev.errorDetail : detail,
    runEpoch: nextRunEpoch(id),
  };
  // A credential failure may have changed what the badge should say.
  if (detail) loadProviderStatus();
  // Anchor the activity-indicator elapsed counter when a run begins. Only on
  // the transition into a running state, and only if not already set (a reconnect
  // snapshot may have seeded the authoritative server timestamp).
  const nowRunning = data.state === 'running' || data.state === 'permission';
  if (nowRunning && !wasRunning && !prev?.runStartedAtMs) {
    patch.runStartedAtMs = Date.now();
    // A fresh run starts: reset the live per-run token tally so it counts up
    // from zero again. Counts from the previous run persist until this point
    // (not cleared at idle), so the last run's totals stay visible in between.
    patch.runTokensUp = 0;
    patch.runTokensDown = 0;
  }
  updateSession(id, patch);
  if (data.state === 'idle' || data.state === 'error') {
    const sess = store.get().sessions[id];
    // Keep pendingSteers: a steer queued during the last turn stays genuinely
    // queued (mostrar la verdad). It's cleared only by Steered or a snapshot.
    if (sess) updateSession(id, { streamingText: null, thinkingText: null, compacting: false, runStartedAtMs: null });
    if (data.state === 'error' && seq > 0) {
      markUnseen(id, seq, true);
      acknowledgeVisibleLiveAttention(id, seq);
    }
    if (wasRunning) {
      flashSession(id, data.state === 'error' ? 'error' : 'done');
      // A successful/cancelled terminal state is followed by run_end, which
      // owns its authoritative occurrence. Only error state_change is itself
      // the terminal attention event (its run_end reuses that same ID).
      // Surface the reason for an error end so it's visible even when the tile
      // isn't focused — parity with the TUI's run-end error block. A usage/quota
      // limit reads as an actionable "resets in X" line rather than a fault.
      // One toast per failure: a session on screen gets what failed and why;
      // one away from it gets its own title and the alert of a blocking event.
      const away = !visibleSessionIds(store.get()).includes(id) && sess;
      const repeated = data.state === 'error' && !claimProviderToast(detail);
      if (data.state === 'error') {
        let kind = 'Run failed';
        if (/quota exceeded|usage limit/i.test(data.error || '')) kind = 'Usage limit reached';
        else if (wasCompacting) kind = 'Compaction failed';
        if (repeated) {
          // Already announced for this credential; the session's inline
          // action and the badge still show it.
        } else if (away) {
          triggerFailed(sess, data.error ? `${kind} — ${data.error}` : kind, store.get().soundEnabled);
        } else if (data.error) {
          addSessionToast(prev, { sessionId: id, title: kind, detail: data.error, type: 'error' });
        }
      } else if (away) {
        triggerDone(sess, store.get().soundEnabled);
      }
    }
  }
}


export function handleWsConfigChange(id, data) {
  const sess = store.get().sessions[id];
  const patch = {
    model: data.model || sess?.model,
    provider: data.provider || sess?.provider,
    thinking: data.thinking || sess?.thinking,
  };
  // A provider switch invalidates this session's header-derived meter; the
  // provider-qualified account snapshots remain intact.
  if (data.provider && sess?.provider && data.provider !== sess.provider) {
    patch.rlFiveHourPct = undefined;
    patch.rlSevenDayPct = undefined;
    patch.onOverage = false;
  }
  // Fast mode travels with the model: whether it is on, and whether the model
  // it is now on can serve it at all — a model switch can take the option away.
  if (data.fast !== undefined) patch.fast = data.fast;
  if (data.fast_supported !== undefined) patch.fastSupported = data.fast_supported;
  if (data.fast_note !== undefined) patch.fastNote = data.fast_note;
  if (data.daybreak !== undefined) patch.daybreak = data.daybreak;
  if (data.daybreak_supported !== undefined) patch.daybreakSupported = data.daybreak_supported;
  if (data.permission_mode) {
    patch.permissionMode = data.permission_mode;
  }
  // compact_at is sent only on a threshold change, and 0 is a real value
  // ("compact at the model window") — so presence, not truthiness, is the test.
  if (data.compact_at != null) {
    patch.compactAt = data.compact_at;
  }
  // A model switch carries the new window, since it is the denominator every
  // context reading uses. Without it the ring and the compaction limit would
  // keep measuring against the window of the model we just left.
  if (data.context_window) {
    patch.contextWindow = data.context_window;
  }
  updateSession(id, patch);
}

export function handleWsContextUpdate(id, data) {
  if (data.context_percent != null) {
    updateSession(id, { contextPercent: data.context_percent });
  }
}

// handleWsMcpChange reflects a live MCP server transition: it refreshes the
// glanceable status-line summary and bumps mcpTick, a monotonic counter an open
// MCP panel watches to re-fetch the full per-server detail (the summary alone
// can't carry per-server state/scope changes).
export function handleWsMcpChange(id, data) {
  const mcp = {
    total: data.total || 0,
    ready: data.ready || 0,
    disabled: data.disabled || 0,
    unhealthy: data.unhealthy || 0,
    pending: data.pending || 0,
    auth_required: data.auth_required || 0,
  };
  const prev = store.get().sessions[id];
  updateSession(id, { mcp, mcpTick: ((prev && prev.mcpTick) || 0) + 1 });
}

export function handleWsSessionCost(id, data) {
  if (data.cost_usd != null) {
    updateSession(id, { costUSD: data.cost_usd });
  }
}

// handleWsKeepAlive refreshes the session's keep-alive totals as pings land,
// so the Usage breakdown moves with the spend instead of with the poll.
export function handleWsKeepAlive(id, data) {
  if (!data) return;
  updateSession(id, {
    keepAlivePings: Number(data.pings) || 0,
    keepAliveCostUSD: Number(data.cost_usd) || 0,
    keepAliveSavedUSD: Number(data.saved_usd) || 0,
  });
}

// handleWsCacheUsage reflects the session's prompt-cache summary after a turn
// closes. The server computes it over the WHOLE display history, so this is a
// replacement rather than an accumulation: the client never derives the ratio
// from its own bounded transcript.
export function handleWsCacheUsage(id, data) {
  if (!data) return;
  updateSession(id, {
    cacheUsage: parseCacheUsage(data),
  });
}

// handleWsRateLimit reflects a request's live rate-limit headers. OpenAI/Codex
// has no usage endpoint, so its last observed account-wide windows are kept in
// the global snapshot. Anthropic also patches its global plan snapshot here so
// the widget does not lag the 60s poll; extra-usage spend (€) stays poller-owned.
// unixToIso converts the optional UNIX-seconds reset of a ratelimit event.
function unixToIso(sec) {
  return Number.isFinite(sec) && sec > 0 ? new Date(sec * 1000).toISOString() : '';
}

// openaiWindow builds a window from a live reading. A reset carried by the
// event wins; otherwise the previous one survives only while still in the
// future, so a passed reset never lingers as "now".
function openaiWindow(prior, utilization, resetSec) {
  const win = { ...prior, utilization };
  const fresh = unixToIso(resetSec);
  if (fresh) win.resets_at = fresh;
  else if (!(Date.parse(win.resets_at) > Date.now())) delete win.resets_at;
  return win;
}

export function handleWsRateLimit(id, data) {
  const sess = store.get().sessions[id];
  // A request's headers can arrive after the session has already switched to
  // a different provider mid-run (fix/config-while-running: model changes
  // apply at the next request boundary, not instantly). data.provider names
  // the provider that actually answered THIS request. Events without a
  // provider predate this field and are trusted as before, so older servers
  // keep working: fall back to the session's current provider.
  const eventProvider = data.provider || sess?.provider;
  // Per-session fields (this session's own meter) reflect only ITS current
  // provider: a stale header from the provider we just left must not touch
  // this session's widget, or a switch would show the wrong numbers here.
  const matchesSession = !data.provider || !sess?.provider || data.provider === sess.provider;

  if (matchesSession) {
    // Per-session utilizations: always record when the header was present
    // (pct >= 0). This is what the OpenAI widget reads (no global poller), and
    // it keeps each session's meter independent in a mixed-provider layout.
    const patch = { onOverage: !!data.on_overage };
    if (data.five_hour_pct >= 0) patch.rlFiveHourPct = data.five_hour_pct;
    if (data.seven_day_pct >= 0) patch.rlSevenDayPct = data.seven_day_pct;
    updateSession(id, patch);
  }

  // The global (account-wide) snapshot is NOT session-scoped: it reflects
  // whichever provider actually answered this request, regardless of what
  // the session is showing right now. Routing it by the session's current
  // provider would drop a legitimate delayed reading from the provider we
  // just left — the account-wide window it reports is still true. Only the
  // per-session meter above needs the match guard.
  if (eventProvider === 'openai') {
    const current = store.get().usage || { available: false, version: 2, providers: {}, provider_status: {} };
    const prior = current.providers?.openai || {};
    const openai = {
      ...prior,
      provider: 'openai',
      auth_kind: 'oauth',
      stability: 'response_headers',
    };
    if (data.five_hour_pct >= 0) openai.five_hour = openaiWindow(prior.five_hour, data.five_hour_pct, data.five_hour_reset_at);
    if (data.seven_day_pct >= 0) openai.seven_day = openaiWindow(prior.seven_day, data.seven_day_pct, data.seven_day_reset_at);
    setState({ usage: {
      ...current,
      available: true,
      providers: { ...(current.providers || {}), openai },
      provider_status: { ...(current.provider_status || {}), openai: { available: true, auth_kind: 'oauth' } },
    } });
    return;
  }
  if (eventProvider && eventProvider !== 'anthropic') return;

  const u = store.get().usage;
  if (u && u.available) {
    let changed = false;
    const usage = { ...u };
    // Only apply a window when the header was present (pct >= 0); never overwrite
    // a known value with an unknown one.
    if (u.five_hour && data.five_hour_pct >= 0) {
      usage.five_hour = { ...u.five_hour, utilization: data.five_hour_pct };
      changed = true;
    }
    if (u.seven_day && data.seven_day_pct >= 0) {
      usage.seven_day = { ...u.seven_day, utilization: data.seven_day_pct };
      changed = true;
    }
    if (changed) setState({ usage });
  }
}


export function handleWsCommandQueued(id, data) {
  const sess = store.get().sessions[id];
  if (!sess || !data || !data.id) return;
  const steers = [...(sess.pendingSteers || [])];
  if (steers.some(s => s.id === data.id)) {
    // Already present as an optimistic chip — confirm it (see mergeSteers).
    updateSession(id, {
      pendingSteers: steers.map(s => (s.id === data.id ? { ...s, confirmed: true } : s)),
    });
    return;
  }
  steers.push({ id: data.id, text: data.raw, command: true, confirmed: true });
  updateSession(id, { pendingSteers: steers });
}

// handleWsCommandDequeued removes a queued command barrier when it leaves the
// queue — either executed at idle (executed=true) or dropped because it failed
// permanently (executed=false, err set). The command chip disappears; a failure
// surfaces as a toast so a queued command that never ran isn't lost silently.
export function handleWsCommandDequeued(id, data) {
  const sess = store.get().sessions[id];
  if (!sess || !data || !data.id) return;
  const steers = (sess.pendingSteers || []).filter(s => s.id !== data.id);
  updateSession(id, { pendingSteers: steers.length > 0 ? steers : null });
  if (!data.executed && data.err) {
    addSessionToast(sess, { sessionId: id, title: 'Queued command failed', detail: `${data.raw}: ${data.err}`, type: 'error' });
  }
}

export function handleWsCommand(id, data) {
  if (data.command === 'clear') {
    // A window into the old transcript would keep showing what was cleared.
    closeHistoryWindow(id);
    resetOlderHistory(id);
    updateSession(id, { messages: [], streamingText: null, thinkingText: null });
  } else if (data.command === 'compact') {
    // Don't replace the transcript with the compacted LLM context. When the
    // command event includes the durable tree marker, append that exact row;
    // otherwise wait for init/history hydration rather than fabricating a
    // second, non-durable representation.
    const sess = store.get().sessions[id];
    const markers = normalizeHistory(data.messages || []).filter(row => row._type === 'compaction_marker');
    if (sess && markers.length > 0) {
      const known = new Set(sess.messages.map(message => message?._msg_id).filter(Boolean));
      const fresh = markers.filter(marker => marker._msg_id && !known.has(marker._msg_id));
      if (fresh.length > 0) updateSession(id, { messages: [...sess.messages, ...fresh] });
    }
  } else if (data.command === 'cold-return') {
    const sess = store.get().sessions[id];
    const [marker] = normalizeHistory(data.messages || []);
    if (sess && marker) {
      const next = placeColdMarker(sess.messages, marker);
      if (next !== sess.messages) updateSession(id, { messages: next });
    }
  } else if (data.command === 'cold-return-keep' || data.command === 'cold-return-undo') {
    setKeepToolWork(id, data.command === 'cold-return-keep');
  } else if (data.command === 'start-fresh') {
    // The transcript is untouched; only the marker is new, and it belongs at
    // the cut rather than at the end.
    const sess = store.get().sessions[id];
    const [marker] = normalizeHistory(data.messages || []).filter(row => row.systemType === 'fresh_marker');
    if (sess && marker) {
      const next = placeFreshMarker(sess.messages, marker);
      if (next !== sess.messages) updateSession(id, { messages: next });
    }
  } else if (data.command === 'skill') {
    // A skill loaded by the user is an ordinary message appended to the
    // conversation. Without this the row only shows up on the next reload, so
    // invoking a skill looks like nothing happened.
    const sess = store.get().sessions[id];
    if (sess && data.messages) {
      const known = new Set(sess.messages.map(message => message?._msg_id).filter(Boolean));
      const fresh = normalizeHistory(data.messages).filter(row => row._msg_id && !known.has(row._msg_id));
      if (fresh.length > 0) updateSession(id, { messages: [...sess.messages, ...fresh] });
    }
  } else if (data.command === 'event') {
    // Task notices carry just their appended row; older event producers carry
    // the context. Only take the last row, never unloaded older history.
    const sess = store.get().sessions[id];
    if (sess && data.messages?.length) {
      const known = new Set(sess.messages.map(message => message?._msg_id).filter(Boolean));
      const fresh = normalizeHistory(data.messages.slice(-1)).filter(row => row._msg_id && !known.has(row._msg_id));
      if (fresh.length > 0) updateSession(id, { messages: [...sess.messages, ...fresh] });
    }
  } else if (data.command === 'branch') {
    // Branch switched — reload messages from new branch path. The server omits
    // `messages` when the branch is empty (rewinding the first message), so
    // absent means empty, never "unchanged". A window into the past belongs
    // to the abandoned branch.
    closeHistoryWindow(id);
    resetOlderHistory(id);
    const reactions = (data.messages || []).filter(m => !m.is_error && m.custom?.source === 'reaction').map(m => m.custom);
    updateSession(id, { messages: normalizeHistory(data.messages || []), reactions: mergeReactions([], reactions), historyTruncated: !!data.history_truncated });
  }
}

function appendCompactionMarker(id, rawMarker) {
  const sess = store.get().sessions[id];
  if (!sess || !rawMarker) return;
  const [marker] = normalizeHistory([rawMarker]);
  if (!marker?._msg_id || sess.messages.some(message => message?._msg_id === marker._msg_id)) return;
  updateSession(id, { messages: [...sess.messages, marker] });
}

// A trim produces the same kind of durable marker as a compaction, so it takes
// the same path: normalized once, deduped by the MsgID a reload finds again.
export function handleWsContextTrim(id, data) {
  appendCompactionMarker(id, data?.marker);
}


export function handleWsGoalChange(id, data) {
  const sess = store.get().sessions[id];
  const patch = {
    goalActive: !!data.active,
    goalObjective: data.active ? (data.objective || '') : null,
    goalWorkDir: data.active ? (data.work_dir || '') : null,
    goalIteration: data.iteration || 0,
    goalStalled: data.stalled || 0,
  };
  if (!data.active) patch.goalVerifying = false;
  // Live start line, matching the persisted "start" marker shown on reopen.
  // Only on a fresh activation (iteration 0) so a reconnect's goal_change echo
  // doesn't re-announce an already-running goal.
  if (sess && data.active && !sess.goalActive && (data.iteration || 0) === 0) {
    patch.messages = [...sess.messages, { _type: 'system', text: `🎯 Goal started: ${data.objective || ''}` }];
  }
  updateSession(id, patch);
}

export function handleWsGoalIteration(id, data) {
  const sess = store.get().sessions[id];
  if (!sess) return;
  const verdict = data.satisfied ? 'satisfied' : 'not done yet';
  let text = `🎯 Goal iteration ${data.iteration} — ${verdict}`;
  if (data.feedback && data.feedback.trim()) text += `\n${data.feedback}`;
  updateSession(id, {
    messages: [...sess.messages, { _type: 'system', text }],
    goalIteration: data.iteration || sess.goalIteration || 0,
  });
}

export function handleWsGoalVerify(id, data) {
  const sess = store.get().sessions[id];
  if (!sess) return;
  updateSession(id, { goalVerifying: !!data.active });
}

export function handleWsGoalEnd(id, data) {
  const sess = store.get().sessions[id];
  if (!sess) return;
  updateSession(id, {
    goalActive: false,
    goalObjective: null,
    goalWorkDir: null,
    goalVerifying: false,
    messages: [...sess.messages, { _type: 'system', text: `🎯 Goal ended: ${data.reason || ''}` }],
  });
  markUnseen(id);
}

export function handleWsAutoVerifyStart(id, data) {
  // The directory only travels with a manual /verify aimed at another
  // repository; auto-verify always runs in the session's own.
  updateSession(id, {
    autoVerifying: true,
    verifyDir: data?.dir || null,
    verifyManual: Boolean(data?.manual),
  });
}

export function handleWsAutoVerifyEnd(id, data) {
  updateSession(id, { autoVerifying: false, verifyDir: null, verifyManual: false });
}

export function handleWsCompactionStart(id) {
  updateSession(id, { compacting: true });
}

export function handleWsCompactionEnd(id, data) {
  // A background completion says nothing about the foreground flag: a manual
  // compaction or a newer job may be running now. Its own state event ends the
  // background indicator.
  if (data?.background !== true) updateSession(id, { compacting: false });
  // A failed background job has no other event: the generic error path would
  // also clear the foreground flags, so it only surfaces the failure.
  if (data?.background === true && data.error) {
    addSessionToast(store.get().sessions[id], { sessionId: id, title: 'Compaction failed', detail: data.error, type: 'error' });
  }
  appendCompactionMarker(id, data?.marker);
}

// Revisions grow monotonically within a runtime, so an event that is not newer
// than what is held is a late or duplicate one. A snapshot resets this
// wholesale (init.js), which is what covers a server restart.
export function handleWsBackgroundCompactionState(id, data) {
  const next = normalizeBackgroundCompaction(data);
  if (!next) return;
  const current = store.get().sessions[id]?.backgroundCompaction;
  if (current && next.revision <= current.revision) return;
  updateSession(id, { backgroundCompaction: next });
}
