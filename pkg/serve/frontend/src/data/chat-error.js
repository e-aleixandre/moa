import { REQUEST_HEADERS } from './api.js';
import { currentBuildID } from './stale-build.js';

// Only the shipped app defines this. A test must explicitly exercise recovery.
export function containChatErrors() {
  return import.meta.MOA_PRODUCTION === true || globalThis.__MOA_TEST_CHAT_ERRORS__ === true;
}

// Tool names can be private. Only send known kinds.
const names = new Set(['Error', 'TypeError', 'RangeError', 'ReferenceError', 'SyntaxError', 'URIError', 'EvalError', 'AggregateError']);
const kinds = new Set([
  'permission', 'user', 'assistant', 'conversation', 'ledger', 'delegation', 'event', 'file', 'skill',
  'document', 'streaming', 'system', 'compaction', 'waypoint', 'prose', 'diff', 'fanout',
  'read', 'ls', 'grep', 'find', 'write', 'edit', 'multiedit', 'apply_patch', 'bash',
  'bash_status', 'bash_wait', 'bash_cancel', 'web_search', 'fetch_content', 'load_skill',
  'ask_user', 'send_file', 'sessions', 'tasks', 'history', 'book', 'memory', 'notify',
  'react', 'converse', 'recall', 'read_session', 'tool_search', 'request_call', 'checkpoint', 'verify', 'moa_docs', 'prune',
  'subagent', 'subagent_wait', 'subagent_steer', 'subagent_cancel', 'subagent_status',
  'antigravity', 'antigravity_approval', 'acp', 'acp_approval',
  'run_with_secret', 'browser_fill_secret', 'mcp', 'unknown',
]);
const attempted = new Set();

// V8: at fn (url:line:col) or at url:line:col. WebKit/Firefox: fn@url:line:col.
function appTrace(stack, build) {
  const trace = [];
  if (typeof stack !== 'string') return trace;
  for (const line of stack.slice(0, 8192).split(/\r?\n/)) {
    const frame = /^(?:\s*at (?:[^()]*\()?|[^@\s]*@)(?:https?:\/\/[^/?#@\s]+\/|\/)?(?:build\/([a-f0-9]{12})\/)?app\.js:([1-9]\d{0,6}):([1-9]\d{0,6})\)?$/.exec(line);
    if (!frame || (frame[1] && frame[1] !== build)) continue;
    trace.push([Number(frame[2]), Number(frame[3])]);
    if (trace.length === 5) break;
  }
  return trace;
}

export function reportChatError(error, sessionId, kind) {
  try {
    if (attempted.size >= 20 || typeof sessionId !== 'string') return;
    const build = currentBuildID();
    const parent = /^([a-f0-9]{24})(?::.+)?$/.exec(sessionId);
    if (!parent || !/^[a-f0-9]{12}$/.test(build)) return;
    const name = error?.name;
    const report = {
      build_id: build,
      name: names.has(name) ? name : 'Error',
      kind: kinds.has(kind) ? kind : typeof kind === 'string' && kind.startsWith('mcp_') ? 'mcp' : 'unknown',
      trace: appTrace(error?.stack, build),
    };
    const signature = JSON.stringify(report);
    if (attempted.has(signature)) return;
    attempted.add(signature);
    // Don't use api(): a failed diagnostic must not trigger auth or socket recovery.
    fetch('/api/chat-error', {
      method: 'POST', headers: REQUEST_HEADERS, redirect: 'error', referrerPolicy: 'no-referrer',
      body: JSON.stringify({ ...report, session_id: parent[1] }),
    }).catch(() => {});
  } catch { /* Even reading a thrown value's properties can throw. */ }
}
