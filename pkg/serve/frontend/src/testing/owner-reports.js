// owner-reports.js — invented report batches in the exact shape
// pkg/serve/reports.go writes them, for the tests of the owner's transcript.

export const A = 'a1b2c3d4e5f60718293a4b5c';
export const B = 'b1b2c3d4e5f60718293a4b5c';
export const FOOTER = '\nUse the sessions tool to read or answer any of them, and update the book with what this changes about the project.';
export const IDLE = 'now: idle — nothing is running; it will not continue unless someone sends it a message';

const indent = (text) => text.replace(/\n/g, '\n    ');

// entry — one session's report. `lines` are extra lines, already in order.
export function entry(id, title, { status = 'done', now = IDLE, before = [], said, after = [] } = {}) {
  return [
    `- ${id} — ${title}`,
    '  origin: owner',
    `  status: ${status}`,
    now && `  ${now}`,
    '  directory: /srv/bistro',
    '  conversation: Demo · ~48k ctx',
    ...before,
    said != null && `  said: ${indent(said)}`,
    '  canonical: main · branch: feat/mesas @ f5660ad (uncommitted changes)',
    '  book delta: missing — ask this session what its work changes in the book',
    ...after,
  ].filter(Boolean).join('\n') + '\n';
}

export function batch(...entries) {
  const head = entries.length === 1 ? 'Report from a session of your project:' : `Reports from ${entries.length} sessions of your project:`;
  return `${head}\n\n${entries.join('')}${FOOTER}`;
}

export function reportMessage(text, sessions, extra = {}) {
  return {
    role: 'user', msg_id: 'm1', timestamp: 1798444508,
    content: [{ type: 'text', text }],
    custom: { source: 'report', count: sessions.length, sessions },
    ...extra,
  };
}
