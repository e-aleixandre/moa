// converse-result.js — what a converse tool result says about where the
// message went. Kept apart from owner-conversations.js so the stream model
// reads it without the API client.

// converseResultThread — the conversation a converse call wrote in, as its
// result names it ("… in conversation #12 "Subject" …", pkg/serve
// owner_conversations.go). A result from before conversations had ids names
// none: { threadId: 0 }.
export function converseResultThread(text) {
  const m = /\bin conversation #(\d+)(?: ("(?:[^"\\]|\\.)*"))?/.exec(String(text || ''));
  if (!m) return { threadId: 0, subject: '' };
  let subject = '';
  if (m[2]) {
    try { subject = JSON.parse(m[2]); } catch { subject = m[2].slice(1, -1); }
  }
  return { threadId: Number(m[1]), subject };
}
