// activity.js — derives the activity-indicator label shown while the agent
// works. Three coarse phases (thinking / working / waiting) plus the special
// compacting and auto-verify states. In the "working" phase, when a tool is in
// flight, the label synthesizes a mid-level *intent* ("Running tests", "Editing
// code") from the running tool and its args — an honest, glanceable summary that
// is neither the task title nor the raw tool call (both of which the redesign
// rejects for this line). Between tools it falls back to a playful gerund that
// stays put for that episode; the live elapsed timer is what signals progress.

import { unwrapMoaMcpRow } from './mirror-mcp.js';

export const WORKING_VERBS = [
  'Pondering',
  'Cooking',
  'Noodling',
  'Conjuring',
  'Simmering',
  'Tinkering',
  'Percolating',
  'Ruminating',
  'Finessing',
  'Whirring',
  'Untangling',
  'Composing',
  'Brewing',
  'Wrangling',
  'Spelunking',
  'Musing',
  'Crunching',
  'Churning',
  'Marinating',
  'Scheming',
  'Puzzling',
  'Incubating',
  'Fermenting',
  'Distilling',
  'Whittling',
  'Plotting',
  'Chewing',
  'Juggling',
  'Orchestrating',
  'Sketching',
  'Divining',
  'Rummaging',
  'Burrowing',
  'Kneading',
  'Steeping',
  'Polishing',
  'Calibrating',
  'Weaving',
  'Hatching',
  'Mulling',
  'Deliberating',
  'Contemplating',
];

// workingVerb selects one playful label for each between-tools episode. It is
// deliberately seeded rather than clock-rotated: activityText runs on every
// render (including the elapsed timer's one-second tick), and changing copy
// without a new agent event falsely suggests progress. Tool starts already in
// the session transcript give us a durable, pure episode boundary without
// adding presentation state to the session.
export function workingVerb(session) {
  const startedAt = session?.runStartedAtMs;
  if (!startedAt) return WORKING_VERBS[0];

  const episode = countToolStarts(session?.messages);
  let previousIndex = -1;
  for (let i = 0; i <= episode; i++) {
    // Select from every verb except the preceding episode's selection. The hash
    // disperses adjacent episodes and independent runs across the list instead
    // of walking its order, while exclusion makes a repeated label impossible.
    const candidateCount = WORKING_VERBS.length - (previousIndex >= 0 ? 1 : 0);
    let index = seededIndex(`${startedAt}:${i}`, candidateCount);
    if (previousIndex >= 0 && index >= previousIndex) index++;
    previousIndex = index;
  }
  return WORKING_VERBS[previousIndex];
}

function countToolStarts(messages) {
  if (!Array.isArray(messages)) return 0;
  return messages.reduce((count, message) => count + (message?._type === 'tool_start' ? 1 : 0), 0);
}

// A small FNV-1a hash is enough here: it makes a stable state look random
// without Math.random(), whose render-to-render variability would be both
// misleading and untestable.
function seededIndex(seed, length) {
  let hash = 0x811c9dc5;
  for (let i = 0; i < seed.length; i++) {
    hash ^= seed.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193);
  }
  return (hash >>> 0) % length;
}

// TOOL_ACTIONS maps a tool name to its present-continuous intent phrase. bash is
// handled separately (its command classifies into an intent). Phrases are
// Title-case, no trailing punctuation, and short (≤ ~16 chars) so they never
// crowd the permission chip + spend on a narrow line.
const TOOL_ACTIONS = {
  read: 'Reading files',
  ls: 'Reading files',
  grep: 'Searching the code',
  find: 'Searching the code',
  write: 'Writing a file',
  edit: 'Editing code',
  multiedit: 'Editing code',
  apply_patch: 'Editing code',
  fetch_content: 'Fetching a page',
  web_search: 'Searching the web',
  send_file: 'Sending a file',
  subagent: 'Running a subagent',
  run_with_secret: 'Running a command',
  browser_fill_secret: 'Signing in',
  bash_wait: 'Waiting on a command',
  bash_status: 'Checking a command',
  subagent_status: 'Checking a subagent',
  tasks: 'Updating tasks',
  memory: 'Consulting memory',
  history: 'Searching the conversation',
  verify: 'Running checks',
  moa_docs: 'Reading the docs',
  ask_user: 'Asking you',
  bash_cancel: 'Cancelling a command',
  subagent_cancel: 'Cancelling a subagent',
};

// LIVE_VERBS maps a tool name to the present-continuous verb shown on the
// "running tool" row (RUNNING-TOOL-SPEC-FABLE.md §2 / TOOLCALLS-ALT-SPEC-FABLE.md
// direction B — Tail). Distinct from TOOL_ACTIONS above: that one names a mid-
// level *intent* for the coarse activity indicator ("Editing code"), this one is
// the verb paired with the tool's concrete object (toolPath) on the live row
// ("Editing pkg/serve/ws.go"). Closed table — unmapped/MCP tools fall back to
// "Calling".
const LIVE_VERBS = {
  read: 'Reading',
  ls: 'Reading',
  bash: 'Running',
  run_with_secret: 'Running',
  browser_fill_secret: 'Signing in',
  grep: 'Searching',
  find: 'Searching',
  web_search: 'Searching',
  edit: 'Editing',
  multiedit: 'Editing',
  apply_patch: 'Editing',
  write: 'Writing',
  fetch_content: 'Fetching',
  subagent: 'Delegating',
  send_file: 'Sending',
};

// liveVerb returns the present-continuous verb for a tool name, from
// LIVE_VERBS, or 'Calling' for anything not in the closed table (unknown/MCP
// tools).
export function liveVerb(name) {
  const n = (name || '').toLowerCase();
  return LIVE_VERBS[n] || 'Calling';
}

// BASH_INTENTS classifies a bash command (first line, lowercased) into an
// intent. First match wins, top to bottom, so order matters: specific verbs
// before the broad "any git" / "inspect" / catch-all buckets.
const BASH_INTENTS = [
  [/\b(go test|pytest|jest|vitest|cargo test|rspec|mocha|ctest)\b/, 'Running tests'],
  [/\b(npm|yarn|pnpm|bun)\s+(run\s+)?test\b/, 'Running tests'],
  [/\b(go build|make|cargo build|tsc|esbuild|webpack|vite build)\b/, 'Building'],
  [/\b(npm|yarn|pnpm|bun)\s+run\s+build\b/, 'Building'],
  [/\b(go vet|golangci-lint|eslint|ruff|clippy|prettier|gofmt|black|flake8)\b/, 'Linting'],
  [/\b(go mod|pip install|cargo add|brew install|apt(-get)?\s+install)\b/, 'Installing deps'],
  [/\b(npm|yarn|pnpm|bun)\s+(i|ci|add|install)\b/, 'Installing deps'],
  [/\bgit\s+commit\b/, 'Committing'],
  [/\bgit\s+push\b/, 'Pushing'],
  [/\bgit\b/, 'Running git'],
  [/\b(go run|npm start|node|python3?|deno run)\b/, 'Running the app'],
  [/\b(rg|grep|find|ls|cat|head|tail)\b/, 'Inspecting files'],
];

// tryParseArgs coerces a tool's args (which may be a JSON string or an object)
// into an object; returns null when it can't.
function tryParseArgs(args) {
  if (!args) return null;
  if (typeof args === 'object') return args;
  if (typeof args === 'string') {
    try {
      const parsed = JSON.parse(args);
      return parsed && typeof parsed === 'object' ? parsed : null;
    } catch {
      return null;
    }
  }
  return null;
}

// inFlightTool returns the tool message currently running in a session (the last
// 'tool_start' with status 'running'), or null. This is what activityAction
// synthesizes from — no new state, just what the store already holds.
export function inFlightTool(session) {
  const messages = session && session.messages;
  if (!Array.isArray(messages)) return null;
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i];
    if (m && m._type === 'tool_start' && m.status === 'running') return m;
  }
  return null;
}

// activityAction synthesizes the mid-level intent phrase for the tool a session
// is currently running, or null when nothing is in flight. Zero LLM calls: it
// reads the running tool name + args and maps them through TOOL_ACTIONS /
// BASH_INTENTS. Honest by construction — it names the *category* of work, never
// the raw command.
export function activityAction(session) {
  const found = inFlightTool(session);
  if (!found) return null;
  const tool = unwrapMoaMcpRow(found);
  const name = (tool.tool_name || '').toLowerCase();
  if (!name) return null;
  if (name === 'bash') {
    const args = tryParseArgs(tool.args);
    const command = args && typeof args.command === 'string' ? args.command : '';
    const firstLine = command.split('\n', 1)[0].toLowerCase();
    for (const [re, phrase] of BASH_INTENTS) {
      if (re.test(firstLine)) return phrase;
    }
    return 'Running a command';
  }
  if (name === 'subagent_wait') {
    const waiting = countRunningTools(session.messages, 'subagent_wait');
    return waiting > 1 ? `Waiting on ${waiting} subagents` : 'Waiting on a subagent';
  }
  if (name.startsWith('mcp__')) {
    const [, server] = name.split('__');
    if (server) return `Using ${server}`;
  }
  return TOOL_ACTIONS[name] || 'Working';
}

// Parallel tool calls remain separately represented in the transcript with a
// running status. Counting those is more accurate than counting live jobs:
// this text describes waits currently blocking the parent agent, not every
// background subagent it happened to launch.
function countRunningTools(messages, toolName) {
  if (!Array.isArray(messages)) return 0;
  return messages.reduce((count, message) => count + (
    message?._type === 'tool_start' && message.status === 'running' && message.tool_name === toolName ? 1 : 0
  ), 0);
}

// formatElapsed renders a compact mm:ss-ish counter: "8s", "1m03s", "12m".
export function formatElapsed(elapsedMs) {
  if (!Number.isFinite(elapsedMs) || elapsedMs < 0) return '';
  const total = Math.floor(elapsedMs / 1000);
  if (total < 60) return `${total}s`;
  const m = Math.floor(total / 60);
  const s = total % 60;
  if (m < 60) return s === 0 ? `${m}m` : `${m}m${String(s).padStart(2, '0')}s`;
  const h = Math.floor(m / 60);
  const mm = m % 60;
  return mm === 0 ? `${h}h` : `${h}h${String(mm).padStart(2, '0')}m`;
}

// activityPhase classifies what the agent is doing into a coarse phase used by
// the indicator. Returns one of: 'compacting', 'verifying', 'waiting',
// 'thinking', 'working', or null when there is no activity to show.
export function activityPhase(session) {
  if (!session) return null;
  if (session.compacting) return 'compacting';
  // The agent is parked on a background summary it cannot continue without. A
  // summary the agent is working beside is NOT this phase: it is only the
  // secondary line (see backgroundSummarizing).
  if (session.backgroundCompaction?.active && session.backgroundCompaction?.waiting) return 'context_wait';
  if (session.autoVerifying) return 'verifying';
  // Blocked on the user — reclaims attention. A permission prompt flips the
  // session state to 'permission'; ask_user keeps the run 'running' but sets
  // pendingAsk. Either way the agent is waiting on a human, so both map to the
  // same phase for parity with the TUI's "Waiting for you".
  // An async question does not park the run: it keeps working (and can be
  // stopped) while the question stays open, so it is not this phase.
  if (session.state === 'permission' || (session.pendingAsk && !session.pendingAsk.async) || session.pendingSecrets?.length) return 'waiting';
  if (session.state !== 'running') return null;
  if (session.providerExecution?.phase === 'provider_wait') return 'provider_wait';
  if (session.providerExecution?.phase === 'awaiting_provider') return 'awaiting_provider';
  if (session.thinkingText) return 'thinking';
  return 'working';
}

// backgroundSummarizing is true while a background summary runs and the agent
// is NOT blocked on it. It is deliberately independent of the run state: the
// summary outlives a run, and an idle session still shows it.
export function backgroundSummarizing(session) {
  const bg = session?.backgroundCompaction;
  return !!bg?.active && !bg.waiting;
}

// activityLabel builds the human text for the indicator given a coarse phase. In
// the working phase it returns a steady "Working"; callers that have the session
// (MobileComposer, StatusStrip) prefer activityAction(session) to name the tool
// in flight and fall back to a seeded, steady verb only between tools.
//
// session is optional and only refines the verifying phase, which can be either
// an automatic post-edit run or a manual /verify aimed at another repository.
export function activityLabel(phase, session = null) {
  switch (phase) {
    case 'provider_wait':
      return session?.providerExecution?.wait?.kind === 'quota_confirmed' ? (session.providerExecution.wait.scope === 'five_hour' ? 'Waiting for 5h quota' : 'Waiting for weekly quota') : 'Waiting to retry provider';
    case 'awaiting_provider':
      return 'Waiting for provider';
    case 'compacting':
      return 'Compacting context';
    case 'context_wait':
      return 'Waiting for context';
    case 'verifying':
      return verifyLabel(session);
    case 'waiting':
      return 'Waiting for you';
    case 'thinking':
      return 'Thinking';
    case 'working':
      return 'Working';
    default:
      return null;
  }
}

// IN_PROGRESS_PHASES are the phases where something is actually happening right
// now, and therefore the only ones that earn a trailing ellipsis (see
// withEllipsis). 'waiting' is deliberately absent: the run is parked on a human,
// so "Waiting for you…" would claim a progress that does not exist — the same
// reason the now-line drops the shimmer and the elapsed timer while waiting.
const IN_PROGRESS_PHASES = new Set(['working', 'thinking', 'compacting', 'context_wait', 'verifying']);

// withEllipsis is the PRESENTATION step that turns a bare phrase into the
// in-progress reading the product wants ("Untangling…", "Searching the code…").
// It lives here, at the resolver, so the data tables (WORKING_VERBS,
// TOOL_ACTIONS, BASH_INTENTS) stay punctuation-free and reusable elsewhere.
// Always the single U+2026 character, never three periods.
function withEllipsis(text, phase) {
  if (!text || !IN_PROGRESS_PHASES.has(phase)) return text;
  return text.endsWith('…') ? text : `${text}…`;
}

// activityText resolves the full activity phrase for a session, following the
// SPEC order: special phases keep their fixed copy; the working phase names the
// in-flight tool via activityAction and falls back to a verb that holds for the
// episode between tools;
// idle (null phase) returns null so the segment hides. Phrases for phases where
// work is actually happening get a trailing ellipsis (withEllipsis). This is the
// single source both the mobile status line and the desktop now-line consume, so
// they never diverge. It never returns the task title or a raw tool call.
export function activityText(session) {
  const phase = activityPhase(session);
  if (phase === null) return null;
  const text = phase === 'working'
    ? activityAction(session) || workingVerb(session)
    : activityLabel(phase, session);
  return withEllipsis(text, phase);
}

// A verify aimed at another checkout says which one: during multi-repo work the
// interesting part is which repository is being checked, and "auto-verify" would
// be a lie for a run the user started.
function verifyLabel(session) {
  const dir = session?.verifyDir;
  if (dir) {
    const name = String(dir).replace(/\/+$/, '').split('/').pop();
    return name ? `Verifying ${name}` : 'Verifying';
  }
  return session?.verifyManual ? 'Verifying' : 'Running auto-verify';
}
