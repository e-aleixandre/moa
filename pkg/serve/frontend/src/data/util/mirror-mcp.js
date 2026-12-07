// mirror-mcp.js — Antigravity runs moa's own tools through the `moa` MCP
// server, so the history records them as generic `antigravity` mirror calls
// titled "Run mcp_moa_<tool>" (the Go history keeps them that way on purpose:
// withoutForeignMirrorTools relies on it). The UI projection unwraps them to
// the native tool name and arguments so they render like any moa tool, in
// live streams and in transcripts saved before this existed.

// The tools the `moa` MCP server exposes (pkg/serve/antigravity_mcp.go).
export const MOA_MCP_TOOLS = new Set([
  'book', 'dreaming_undo', 'history', 'load_skill', 'memory', 'moa_docs', 'notify',
  'read_session', 'recall', 'run_with_secret', 'send_file', 'sessions', 'tasks',
  'verify', 'ask_user', 'request_call',
]);

const TITLE_RE = /^(?:Run\s+)?mcp_moa_([a-z_]+)$/;

function parseArgs(args) {
  if (typeof args !== 'string') return args;
  try { return JSON.parse(args); } catch { return null; }
}

// moaMcpCall returns { tool, args } when `row` is an Antigravity mirror call to
// one of moa's MCP tools, else null.
export function moaMcpCall(row) {
  if (!row || row._type !== 'tool_start' || row.tool_name !== 'antigravity') return null;
  const args = parseArgs(row.args);
  const m = TITLE_RE.exec(String(args?.title || '').trim());
  if (!m || !MOA_MCP_TOOLS.has(m[1])) return null;
  const raw = parseArgs(args.input);
  const input = raw && typeof raw === 'object' && !Array.isArray(raw) ? { ...raw } : {};
  // agy adds a one-line summary of its own to every call; it is not an argument.
  delete input.toolSummary;
  return { tool: m[1], args: input };
}

// unwrapMoaMcpRow returns the row under the native tool's name and arguments
// (the same object when it is not such a call).
export function unwrapMoaMcpRow(row) {
  const call = moaMcpCall(row);
  return call ? { ...row, tool_name: call.tool, args: call.args } : row;
}
