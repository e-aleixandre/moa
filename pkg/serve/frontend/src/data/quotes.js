// quotes.js — One object, "a quote", with two origins:
//   · a whole message of this chat (moa's final response, or one of yours);
//   · a piece of text selected inside one message.
//
// The agent receives each one as a literal tagged block in front of the
// comment. Tags rather than markdown `>`: the user's own `>` is not rendered
// (decisions/markdown-mensajes-usuario.md), and the boundaries stay
// unambiguous whatever the text contains. The transcript parses the same text
// back, like preview-reference.js and doc-notes.js, so history renders the same.

import { setState, store } from './store.js';
import { loadDraftQuotes, saveDraftQuotes } from './composer-draft.js';

export const QUOTE_TAG = 'quote';

// A whole message longer than this goes as its head plus a handle the agent
// can use to read the rest (history read id=…); a selection is what the user
// chose, so it gets more room.
export const WHOLE_MAX = 1500;
export const SELECTION_MAX = 4000;
const HEAD_KEEP = 1000;
export const MAX_QUOTES = 6;

const attr = (v) => String(v).replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/\n/g, ' ');
const unattr = (v) => v.replace(/&quot;/g, '"').replace(/&amp;/g, '&');
// A closing tag inside the text gets one more backslash after its "<"; the
// reader removes one. A literal `<\/quote>` in the text therefore survives the
// round trip too, instead of turning into a closing tag.
const escBody = (text, tag) => text.replace(new RegExp(`<(\\\\*)/${tag}>`, 'g'), `<$1\\/${tag}>`);
const unescBody = (text, tag) => text.replace(new RegExp(`<(\\\\+)/${tag}>`, 'g'), (_, b) => `<${b.slice(1)}/${tag}>`);

// A whole message keeps its head and says where the rest is. A selection is
// what the user chose, so it keeps everything up to its own cap and is cut
// there. A quote read back keeps the note it came with and is never cut again.
function clipped(text, max, msgId, already, selection) {
  if (already || text.length <= max) return { body: text, truncated: already || '' };
  const keep = selection ? SELECTION_MAX : HEAD_KEEP;
  const where = msgId ? `; ${selection ? 'whole message' : 'full text'}: history read id=${msgId}` : '';
  return { body: `${text.slice(0, keep).trimEnd()}…`, truncated: `first ${keep} of ${text.length} chars${where}` };
}

// quoteBlock — the text one quote becomes. A quote read back from an earlier
// message keeps the note it already carried.
export function quoteBlock(q) {
  const max = q.kind === 'selection' ? SELECTION_MAX : WHOLE_MAX;
  const { body, truncated } = clipped(q.text, max, q.msgId, q.truncated, q.kind === 'selection');
  const attrs = [
    `from="${attr(q.author)}"`,
    q.time ? `at="${attr(q.time)}"` : '',
    q.msgId ? `id="${attr(q.msgId)}"` : '',
    `scope="${q.kind === 'selection' ? 'selection' : 'message'}"`,
    truncated ? `truncated="${attr(truncated)}"` : '',
  ].filter(Boolean).join(' ');
  return `<${QUOTE_TAG} ${attrs}>\n${escBody(body, QUOTE_TAG)}\n</${QUOTE_TAG}>`;
}

// serializeQuotes — what the agent receives: the blocks, then the comment.
export function serializeQuotes(quotes, comment) {
  if (!quotes?.length) return comment;
  const head = quotes.map(quoteBlock).join('\n\n');
  return comment?.trim() ? `${head}\n\n${comment}` : head;
}

const BLOCK_RE = new RegExp(`^<(${QUOTE_TAG})((?:\\s+[\\w-]+="[^"]*")*)>\\n([\\s\\S]*?)\\n</\\1>(?:\\n\\n|\\s*$)`);

// parseQuotes — the transcript's reading. Only blocks at the very start count,
// so a tag typed in the middle of a message is just text. Null when none.
export function parseQuotes(text) {
  if (typeof text !== 'string' || !text.startsWith('<')) return null;
  let rest = text;
  const quotes = [];
  for (;;) {
    const m = BLOCK_RE.exec(rest);
    if (!m) break;
    const attrs = {};
    for (const a of m[2].matchAll(/([\w-]+)="([^"]*)"/g)) attrs[a[1]] = unattr(a[2]);
    const tag = m[1];
    quotes.push({
      kind: attrs.scope === 'selection' ? 'selection' : 'message',
      author: attrs.from || '',
      time: attrs.at || '',
      msgId: attrs.id || '',
      truncated: attrs.truncated || '',
      text: unescBody(m[3], tag),
    });
    rest = rest.slice(m[0].length);
  }
  if (!quotes.length) return null;
  return { quotes, comment: rest.trim() };
}

// rehydrateQuotes — a recalled or rewound message's text, back as the quotes
// that lead it and the comment after them (as rehydrateMentions does for its
// block). Pass the text with its mentions block already taken off.
export function rehydrateQuotes(text) {
  const parsed = parseQuotes(text);
  return parsed ? { comment: parsed.comment, quotes: parsed.quotes } : { comment: text, quotes: [] };
}

// waypointPreview — the line that stands for a message in the rewind picker:
// its comment, or the quote count when it is only quotes, never the raw tag.
export function waypointPreview(comment, raw) {
  return comment || quoteSummary(raw || '');
}

// quoteSummary — what a message with quotes reads as in one line (the queue
// marker): "1 quote · the comment". Text without quotes comes back unchanged.
export function quoteSummary(text) {
  const parsed = parseQuotes(text);
  if (!parsed) return text;
  const n = parsed.quotes.length;
  const head = `${n} ${n === 1 ? 'quote' : 'quotes'}`;
  return parsed.comment ? `${head} · ${parsed.comment}` : head;
}

// --- composer drafts: per session, in the store, and saved beside the text
// draft (composer-draft.js) so a reload keeps them ---

let seq = 0;
const keyed = (q) => ({ ...q, key: `q${++seq}` });

function put(sessionId, list) {
  setState((s) => ({ quoteDrafts: { ...(s.quoteDrafts || {}), [sessionId]: list } }));
  saveDraftQuotes(sessionId, list);
}

// hydrateQuotes loads the saved draft into the store when the composer mounts.
export function hydrateQuotes(sessionId) {
  if (!sessionId || store.get().quoteDrafts?.[sessionId]) return;
  const saved = loadDraftQuotes(sessionId).slice(0, MAX_QUOTES).map(keyed);
  if (saved.length) setState((s) => ({ quoteDrafts: { ...(s.quoteDrafts || {}), [sessionId]: saved } }));
}

// addQuote → false only when the draft is full. A quote already there counts as
// added.
export function addQuote(sessionId, quote) {
  if (!sessionId || !quote?.text?.trim()) return false;
  const list = store.get().quoteDrafts?.[sessionId] || [];
  if (list.some((q) => q.kind === quote.kind && q.text === quote.text && q.msgId === quote.msgId)) return true;
  if (list.length >= MAX_QUOTES) return false;
  put(sessionId, [...list, keyed(quote)]);
  return true;
}

export function removeQuote(sessionId, key) {
  put(sessionId, (store.get().quoteDrafts?.[sessionId] || []).filter((q) => q.key !== key));
}

// removeQuotes drops only the given quotes: one added while a send was in
// flight stays in the draft.
export function removeQuotes(sessionId, keys) {
  const gone = new Set(keys);
  put(sessionId, (store.get().quoteDrafts?.[sessionId] || []).filter((q) => !gone.has(q.key)));
}

export function clearQuotes(sessionId) {
  put(sessionId, []);
}
