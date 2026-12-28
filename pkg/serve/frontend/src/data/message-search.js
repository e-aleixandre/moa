// message-search.js — finding a message, and taking the reader to it.
//
// Two searches share this module: the one inside the open conversation
// (GET /api/sessions/{id}/search, pkg/history over the whole transcript) and
// the MESSAGES section of ⌘K (GET /api/search/messages, the pkg/recall index of
// every project). Both end the same way: a message id the reader wants to see.
// requestMessageJump hands that id to the conversation stream that owns it
// (useMessageJump in stream-message-jump.js), which scrolls to it if it is
// rendered and otherwise loads the transcript around it into the stream
// (history-window.js) — a result is never a dead click.

import { api } from './api.js';
import { store, setState } from './store.js';
import { hasOpenLayer } from './overlay-layers.js';
import { clockHHMM, clockMs } from './util/clock.js';

export const MIN_QUERY_CHARS = 2;
export const SEARCH_DEBOUNCE_MS = 180;

// ── Folding and highlighting ───────────────────────────────────────────────
// The server matches case- and accent-insensitively (pkg/history fold), so the
// client has to find the same words in the snippet it gets back: "cafe" must
// light up "Café". Each character folds on its own, which keeps a map from the
// folded text back to the original.

function foldChar(ch) {
  return ch.normalize('NFD').replace(/\p{Mn}/gu, '').toLowerCase();
}

export function foldWithMap(text) {
  let folded = '';
  const map = [];
  const s = String(text || '');
  for (let i = 0; i < s.length;) {
    const cp = s.codePointAt(i);
    const ch = String.fromCodePoint(cp);
    const f = foldChar(ch);
    for (let k = 0; k < f.length; k++) map.push(i);
    folded += f;
    i += ch.length;
  }
  map.push(s.length);
  return { folded, map };
}

// queryTerms mirrors pkg/history's matcher: "quoted phrases" stay whole, the
// rest splits on whitespace; FTS operators the recall query allows (word*,
// -word) are reduced to the word that can appear in the text.
export function queryTerms(query) {
  let q = foldWithMap(query).folded;
  const terms = [];
  for (;;) {
    const start = q.indexOf('"');
    if (start < 0) break;
    const end = q.indexOf('"', start + 1);
    if (end < 0) break;
    const phrase = q.slice(start + 1, end).split(/\s+/).filter(Boolean).join(' ');
    if (phrase) terms.push(phrase);
    q = `${q.slice(0, start)} ${q.slice(end + 1)}`;
  }
  for (const word of q.replace(/"/g, ' ').split(/\s+/)) {
    const clean = word.replace(/^-+/, '').replace(/\*+$/, '');
    if (clean && !word.startsWith('-')) terms.push(clean);
  }
  return [...new Set(terms)];
}

// highlightRanges returns the [start, end) spans of text (original indices)
// where any term occurs, merged and in order.
export function highlightRanges(text, terms) {
  if (!text || !terms?.length) return [];
  const { folded, map } = foldWithMap(text);
  const spans = [];
  for (const term of terms) {
    if (!term) continue;
    for (let at = folded.indexOf(term); at >= 0; at = folded.indexOf(term, at + term.length)) {
      spans.push([map[at], map[at + term.length]]);
    }
  }
  spans.sort((a, b) => a[0] - b[0]);
  const merged = [];
  for (const span of spans) {
    const last = merged[merged.length - 1];
    if (last && span[0] <= last[1]) last[1] = Math.max(last[1], span[1]);
    else merged.push([...span]);
  }
  return merged;
}

// cleanSnippet is an excerpt as a reader scans it: one line of words, without
// the escaped breaks a tool's JSON leaves behind or the markdown marks that
// only mean something rendered.
export function cleanSnippet(text) {
  return String(text || '')
    .replace(/\\[nrt]/g, ' ')
    .replace(/\\"/g, '"')
    .replace(/\*\*|`+/g, '')
    .replace(/(^|\s)#{1,6}\s+/g, '$1')
    .replace(/\s+/g, ' ')
    .trim();
}

// highlightParts splits text into plain and marked parts for rendering.
export function highlightParts(text, terms) {
  const s = String(text || '');
  const out = [];
  let at = 0;
  for (const [start, end] of highlightRanges(s, terms)) {
    if (start > at) out.push({ text: s.slice(at, start), hit: false });
    out.push({ text: s.slice(start, end), hit: true });
    at = end;
  }
  if (at < s.length) out.push({ text: s.slice(at), hit: false });
  return out;
}

// ── When ───────────────────────────────────────────────────────────────────

const DAY_MS = 86400000;
function startOfDay(ms) {
  const d = new Date(ms);
  d.setHours(0, 0, 0, 0);
  return d.getTime();
}

// searchWhen dates a result the way a reader scans a list of them: the hour
// for today and yesterday, the distance for the last week, the day after that.
export function searchWhen(value, now = Date.now()) {
  const ms = clockMs(value);
  if (ms === null) return '';
  const days = Math.round((startOfDay(now) - startOfDay(ms)) / DAY_MS);
  if (days <= 0) return `Today · ${clockHHMM(ms)}`;
  if (days === 1) return `Yesterday · ${clockHHMM(ms)}`;
  if (days < 7) return `${days} days ago`;
  const date = new Date(ms);
  const sameYear = date.getFullYear() === new Date(now).getFullYear();
  return date.toLocaleDateString([], sameYear ? { day: 'numeric', month: 'short' } : { day: 'numeric', month: 'short', year: 'numeric' });
}

// ── Requests ───────────────────────────────────────────────────────────────

export function searchSessionMessages(sessionId, query, { limit = 50 } = {}) {
  const q = encodeURIComponent(query.trim());
  return api('GET', `/api/sessions/${encodeURIComponent(sessionId)}/search?q=${q}&limit=${limit}`);
}

export function searchAllMessages(query, { limit = 20, cwd = '' } = {}) {
  let path = `/api/search/messages?q=${encodeURIComponent(query.trim())}&limit=${limit}&readable=1`;
  if (cwd) path += `&cwd=${encodeURIComponent(cwd)}`;
  return api('GET', path);
}

// ── The in-conversation search bar (open/closed per session) ───────────────

export function openMessageSearch(sessionId) {
  if (!sessionId) return;
  const current = store.get().messageSearch;
  setState({ messageSearch: { sessionId, seq: (current?.seq || 0) + 1 } });
}

export function closeMessageSearch() {
  if (!store.get().messageSearch) return;
  setState({ messageSearch: null });
  clearSearchHit();
}

export const messageSearchFor = (s) => s.messageSearch?.sessionId || null;

// isMessageSearchShortcut — ⌘F / Ctrl+F on the desktop conversation, with
// nothing layered over it. Elsewhere the browser keeps its own find.
export function isMessageSearchShortcut(event, state, blockingOverlay) {
  return !state.isMobile
    && !state.view
    && !state.paletteOpen
    && !blockingOverlay
    && !hasOpenLayer()
    && (event.metaKey || event.ctrlKey)
    && !event.shiftKey
    && !event.altKey
    && String(event.key).toLowerCase() === 'f';
}

// ── Jumps ──────────────────────────────────────────────────────────────────

let jumpSeq = 0;

// requestMessageJump asks the stream of sessionId to bring msgId into view.
// terms light the words that matched inside it.
export function requestMessageJump(sessionId, msgId, { terms = [] } = {}) {
  if (!sessionId || !msgId) return;
  jumpSeq += 1;
  setState({ messageJump: { sessionId, msgId, terms, seq: jumpSeq, at: Date.now() } });
}

// ── The hit on screen ──────────────────────────────────────────────────────
// The message the search landed on keeps a quiet mark while the search is
// open, and its matching words are painted with the CSS Custom Highlight API,
// which marks text ranges without touching the DOM the renderer owns. Where
// the API is missing the mark alone still says which message it is.

const HIGHLIGHT = 'moa-search';
let hitNode = null;

function termRanges(node, terms) {
  if (!terms?.length || typeof document === 'undefined' || !document.createTreeWalker) return [];
  const ranges = [];
  const walker = document.createTreeWalker(node, 4 /* NodeFilter.SHOW_TEXT */);
  for (let text = walker.nextNode(); text; text = walker.nextNode()) {
    for (const [start, end] of highlightRanges(text.data, terms)) {
      const range = document.createRange();
      range.setStart(text, start);
      range.setEnd(text, end);
      ranges.push(range);
    }
  }
  return ranges;
}

// transient marks fade on their own: a jump from ⌘K has no search bar whose
// closing would clear them.
export const TRANSIENT_HIT_MS = 4000;

export function markSearchHit(node, terms = [], { transient = false } = {}) {
  clearSearchHit();
  if (!node) return;
  hitNode = node;
  if (transient) setTimeout(() => { if (hitNode === node) clearSearchHit(); }, TRANSIENT_HIT_MS);
  void node.offsetWidth;
  node.classList.add('zl-search-hit');
  const registry = globalThis.CSS?.highlights;
  const Highlight = globalThis.Highlight;
  if (registry && typeof Highlight === 'function') {
    const ranges = termRanges(node, terms);
    if (ranges.length) registry.set(HIGHLIGHT, new Highlight(...ranges));
  }
}

export function clearSearchHit() {
  hitNode?.classList.remove('zl-search-hit');
  hitNode = null;
  globalThis.CSS?.highlights?.delete?.(HIGHLIGHT);
}

export function __resetMessageSearchForTests() {
  hitNode = null;
  jumpSeq = 0;
}
