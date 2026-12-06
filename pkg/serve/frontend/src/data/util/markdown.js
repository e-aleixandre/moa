import { Marked } from 'marked';
import DOMPurify from 'dompurify';
import { copyToClipboard } from './format.js';
// Divergence from the ported engine: import highlight.js core +
// a selective language subset instead of the full package. The full import
// pulls ~984KB of languages into the bundle; core + this subset covers the
// languages moa's assistant emits most. This is a DELIBERATE subset (not the
// exact CodeBlock list — CodeBlock also registers html/rust/yaml/sql/diff/
// dockerfile); unregistered fences fall back to escaped plain text below, so
// they lose highlighting but never break or inject. Register once at module
// load. (Documented divergence: a highlight-related bugfix in the old SPA's
// markdown.js does NOT replicate mechanically here — the import differs.)
import hljs from 'highlight.js/lib/core';
import javascript from 'highlight.js/lib/languages/javascript';
import typescript from 'highlight.js/lib/languages/typescript';
import python from 'highlight.js/lib/languages/python';
import go from 'highlight.js/lib/languages/go';
import bash from 'highlight.js/lib/languages/bash';
import json from 'highlight.js/lib/languages/json';
import xml from 'highlight.js/lib/languages/xml';
import css from 'highlight.js/lib/languages/css';
import markdownLang from 'highlight.js/lib/languages/markdown';

hljs.registerLanguage('javascript', javascript);
hljs.registerLanguage('typescript', typescript);
hljs.registerLanguage('python', python);
hljs.registerLanguage('go', go);
hljs.registerLanguage('bash', bash);
hljs.registerLanguage('json', json);
hljs.registerLanguage('xml', xml);
hljs.registerLanguage('css', css);
hljs.registerLanguage('markdown', markdownLang);

const marked = new Marked({
  breaks: true,
  gfm: true,
});

// Highlighting is synchronous and can monopolize a mobile browser on a large
// tool result. Plain escaped code remains safe and readable without it.
const HIGHLIGHT_MAX_BYTES = 64 * 1024;

// The cache must hold EVERY prose block currently mounted, not a recent
// window: each streaming frame re-renders the whole transcript, so a cache
// smaller than the mounted block count degrades to a 0% hit rate and evicts
// itself once per frame. Measured on a 500-turn session paged back to 440
// blocks: a 300-entry cache produced 505 misses per streaming delta and
// ~1200ms/frame on 4x-throttled mobile; sized above the block count the same
// frame costs ~200ms with a 100% hit rate. Those 624 blocks hold 1.7MB of
// cached HTML, so the byte ceiling — not the entry count — is what actually
// bounds memory here.
const MARKDOWN_CACHE_MAX_ENTRIES = 2000;
const MARKDOWN_CACHE_MAX_SOURCE_BYTES = 16 * 1024;
const MARKDOWN_CACHE_MAX_BYTES = 8 * 1024 * 1024;
const markdownCache = new Map();
let markdownCacheBytes = 0;

// Escape untrusted text before interpolating it into HTML attributes/markup.
// The code fence info-string (lang) is attacker-controllable when the assistant
// quotes file/web content, so it must never break out of the attribute.
function escapeHtml(s) {
  return s.replace(/[&<>"']/g, (c) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[c]));
}

// A session id is 24 lowercase hex chars (pkg/session newID). Inline code that
// is exactly one is tagged here so a transcript can turn it into a door to the
// session. The tag depends only on the text, never on which sessions exist, so
// the cached HTML stays valid when the session list changes; whether the tag
// becomes a chip is decided at mount time (SessionMention).
export const SESSION_ID_RE = /^[0-9a-f]{24}$/;
export const SESSION_REF_CLASS = 'session-ref';

// Customize renderer: wrap code blocks for CodeBlock component, and wrap GFM
// tables in a horizontal-scroll container.
const renderer = {
  code({ text, lang }) {
    let highlighted;
    if (text.length <= HIGHLIGHT_MAX_BYTES && lang && hljs.getLanguage(lang)) {
      highlighted = hljs.highlight(text, { language: lang }).value;
    } else {
      // core build: no highlightAuto (it needs every language registered).
      // Fall back to escaped plain text for unknown/absent languages.
      highlighted = escapeHtml(text);
    }
    const langLabel = escapeHtml(lang || '');
    const langClass = langLabel ? ` lang-${langLabel}` : '';
    return `<div class="code-block${langClass}" data-lang="${langLabel}">
      <div class="code-block-header">
        <span class="code-block-lang">${langLabel}</span>
        <button class="code-block-copy" type="button">Copy</button>
      </div>
      <pre><code class="hljs">${highlighted}</code></pre>
    </div>`;
  },
  codespan({ text }) {
    if (!SESSION_ID_RE.test(text)) return false;
    return `<code class="${SESSION_REF_CLASS}">${text}</code>`;
  },
  // Wrap the default table rendering in a scrollable container so wide tables
  // scroll horizontally on narrow screens (mobile) instead of squashing their
  // columns into tall, unreadable wrapped cells. Rendering through marked's own
  // table token (rather than post-processing the HTML string) keeps cell
  // content correctly escaped and can't mismatch on raw-HTML tables.
  table(token) {
    let header = '';
    let cell = '';
    for (let j = 0; j < token.header.length; j++) {
      cell += this.tablecell(token.header[j]);
    }
    header += this.tablerow({ text: cell });
    let body = '';
    for (let j = 0; j < token.rows.length; j++) {
      const row = token.rows[j];
      cell = '';
      for (let k = 0; k < row.length; k++) {
        cell += this.tablecell(row[k]);
      }
      body += this.tablerow({ text: cell });
    }
    if (body) body = `<tbody>${body}</tbody>`;
    return '<div class="md-table-wrap"><table>\n<thead>\n' + header + '</thead>\n' + body + '</table></div>\n';
  },
};

marked.use({ renderer });

// User messages are free text the owner typed or pasted (logs, globs, JSON,
// stack traces), not authored markdown, so only a small safe subset renders:
// fenced code, `inline code`, **bold** and links. Everything else stays
// literal, and spacing outside code blocks is kept as typed (the body is
// pre-wrap). Same engine, renderers and sanitizer as assistant prose; the
// rest is switched off with tokenizers that return nothing (marked falls back
// to its default only on `false`).
const off = () => undefined;
function createUserMarked() {
const m = new Marked({ gfm: true });
m.use({
  renderer,
  tokenizer: {
    // block: keep fences, paragraphs and blank lines
    code: off, heading: off, hr: off, blockquote: off, list: off, html: off,
    def: off, table: off, lheading: off,
    // inline: keep codespan, strong, link, autolink and bare URLs
    escape: off, tag: off, reflink: off, del: off, br: off,
  },
});
m.use({
  renderer: {
    // Whitespace is the user's: blank lines and trailing newlines come back
    // verbatim, and text is escaped in full (marked would keep `&amp;`).
    space: (token) => escapeHtml(token.raw),
    paragraph(token) {
      return this.parser.parseInline(token.tokens) + escapeHtml(token.raw.match(/\n*$/)[0]);
    },
    text(token) {
      return token.tokens ? this.parser.parseInline(token.tokens) : escapeHtml(token.text);
    },
    image: (token) => escapeHtml(token.raw),
  },
  // emStrong yields <em> for a lone * or _ (globs, snake_case, JSON keys) and
  // <strong> for ** and __. Only ** survives: __init__ / __main__ / __dict__
  // are everyday code, so anything else goes back to its source text.
  walkTokens(token) {
    const literal = token.type === 'em' || (token.type === 'strong' && !token.raw.startsWith('**'));
    if (!literal) return;
    token.type = 'text';
    token.text = token.raw;
    delete token.tokens;
  },
});
return m;
}
const userMarked = createUserMarked();


// @owner / @session mentions in a user message. Which labels are mentions is
// the message's own (the block it carries, util/mentions.js), so they reach the
// tokenizer through `mentionLabels` for the one synchronous parse. Being an
// INLINE extension it never fires inside code spans or fences. The span's class
// carries the mention's index; the waypoint paints the pill into it
// (components/UserWaypoint/MentionedText.jsx).
let mentionLabels = null;
const MENTION_WORD = /[\p{L}\p{N}_]/u;
const userMentionMarked = createUserMarked();
userMentionMarked.use({
  extensions: [{
    name: 'mention',
    level: 'inline',
    start: (src) => src.indexOf('@'),
    tokenizer(src) {
      if (!mentionLabels || src[0] !== '@') return undefined;
      for (const { label, index } of mentionLabels) {
        const raw = `@${label}`;
        if (!src.startsWith(raw)) continue;
        if (src.length > raw.length && MENTION_WORD.test(src[raw.length])) continue;
        return { type: 'mention', raw, index };
      }
      return undefined;
    },
    renderer: (token) => `<span class="md-mention md-mention-${token.index}">${escapeHtml(token.raw)}</span>`,
  }],
});

// Copy handler via event delegation, so code blocks carry no inline onclick —
// that let DOMPurify's ADD_ATTR whitelist onclick on *any* element, turning
// quoted assistant HTML into an XSS sink.
function copyCode(btn) {
  const pre = btn.closest('.code-block')?.querySelector('pre code');
  if (!pre) return;
  copyToClipboard(pre.textContent).then((copied) => {
    if (!copied) return;
    btn.textContent = 'Copied!';
    btn.classList.add('copied');
    setTimeout(() => {
      btn.textContent = 'Copy';
      btn.classList.remove('copied');
    }, 2000);
  });
}

if (typeof document !== 'undefined') {
  document.addEventListener('click', (e) => {
    const btn = e.target.closest?.('.code-block-copy');
    if (btn) copyCode(btn);
  });
}

// parseMarkdown runs the configured marked pipeline (with our custom code/table
// renderers) WITHOUT sanitization. Exposed so tests can exercise the real
// renderer; production always goes through renderMarkdown, which sanitizes.
export function parseMarkdown(text) {
  return marked.parse(text);
}

// Lexes assistant markdown and detects a trailing top-level `## Book delta`
// (or `### Book delta`) heading. Using marked's lexer avoids false positives
// inside fenced/indented code blocks, list items, and HTML blocks (<details>).
function splitBookDeltaFromTokens(tokens) {
  let matchIndex = -1;
  const scan = { detailsDepth: 0 };
  for (let i = 0; i < tokens.length; i++) {
    const step = bookDeltaStep(scan, tokens[i]);
    if (step === BOOK_DELTA_MATCH) {
      matchIndex = i;
    } else if (step === BOOK_DELTA_CANCEL) {
      matchIndex = -1;
    }
  }
  if (matchIndex === -1) return null;
  const deltaTokens = tokens.slice(matchIndex + 1);
  if (!deltaTokens.some((t) => t.type !== 'space')) return null;
  const bodyTokens = tokens.slice(0, matchIndex);
  bodyTokens.links = tokens.links;
  deltaTokens.links = tokens.links;
  return { bodyTokens, deltaTokens };
}

export function splitBookDeltaTokens(text) {
  if (typeof text !== 'string' || !text) return null;
  return splitBookDeltaFromTokens(marked.lexer(text));
}

const BOOK_DELTA_MATCH = 1;
const BOOK_DELTA_CANCEL = 2;

// One top-level token of the Book delta scan. The streaming render runs the
// same steps over its committed and active tokens, so both detect exactly the
// same section: a level 2-3 "Book delta" heading outside <details>, which a
// later heading of level 3 or less cancels.
function bookDeltaStep(scan, tok) {
  if (tok.type === 'html' || typeof tok.raw === 'string') {
    const opens = (tok.raw.match(/<details\b[^>]*>/gi) || []).length;
    const closes = (tok.raw.match(/<\/details>/gi) || []).length;
    if (opens || closes) {
      scan.detailsDepth = Math.max(0, scan.detailsDepth + opens - closes);
    }
  }
  if (scan.detailsDepth > 0 || tok.type !== 'heading') return 0;
  if ((tok.depth === 2 || tok.depth === 3) && tok.text.trim().toLowerCase() === 'book delta') return BOOK_DELTA_MATCH;
  return tok.depth <= 3 ? BOOK_DELTA_CANCEL : 0;
}

const BOOK_DELTA_OPEN = '<div class="zl-book-delta">';
const BOOK_DELTA_LABEL = '<h2 class="zl-book-delta-label">Book delta</h2>';
const BOOK_DELTA_CLOSE = '</div>';

// parseAssistantMarkdown is ONLY for the closing prose block of an assistant
// turn in the conversation transcript; generic markdown viewers (FileViewer,
// Artifacts, LivePreview, ToolMessage) keep parseMarkdown/renderMarkdown untouched.
export function parseAssistantMarkdown(text) {
  if (typeof text !== 'string' || !text) return '';
  const tokens = marked.lexer(text);
  const split = splitBookDeltaFromTokens(tokens);
  if (!split) return marked.parser(tokens);
  const bodyHtml = split.bodyTokens.length ? marked.parser(split.bodyTokens) : '';
  const deltaHtml = marked.parser(split.deltaTokens);
  return `${bodyHtml}${BOOK_DELTA_OPEN}${BOOK_DELTA_LABEL}${deltaHtml}${BOOK_DELTA_CLOSE}`;
}

export function parseUserMarkdown(text) {
  return userMarked.parse(text);
}

// Markdown output is inserted into the main document, so it gets an explicit
// allowlist (not DOMPurify's defaults): no <style>/style= (CSS injection and
// UI overlays) and no srcset. Only the tags and attributes our own renderers
// and GFM emit are listed.
const SANITIZE_CONFIG = {
  ALLOWED_TAGS: [
    'p', 'br', 'hr', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'blockquote', 'pre',
    'code', 'em', 'strong', 'b', 'i', 'del', 's', 'ul', 'ol', 'li', 'a',
    'table', 'thead', 'tbody', 'tfoot', 'tr', 'th', 'td', 'div', 'span',
    'button', 'input', 'details', 'summary', 'img',
  ],
  ALLOWED_ATTR: [
    'class', 'data-lang', 'href', 'title', 'target', 'rel', 'align', 'type',
    'disabled', 'checked', 'start', 'open', 'colspan', 'rowspan', 'src', 'alt',
    'width', 'height',
  ],
  ALLOW_DATA_ATTR: false,
  FORBID_TAGS: ['style'],
  FORBID_ATTR: ['style', 'srcset'],
};

// DOMPurify's ALLOWED_ATTR is global; these narrow it per element so, e.g.,
// `src` is only honoured on <img> (an image-type input with a src would otherwise
// fetch from any origin).
const ATTRS_BY_TAG = {
  A: ['href', 'title', 'target', 'rel'],
  IMG: ['src', 'alt', 'title', 'width', 'height'],
  INPUT: ['type', 'checked', 'disabled'],
  OL: ['start'],
  TH: ['align', 'colspan', 'rowspan'],
  TD: ['align', 'colspan', 'rowspan'],
  DETAILS: ['open'],
  DIV: ['data-lang'],
  BUTTON: ['type'],
};

// Images may be SVG too: as an <img> it runs no script and loads nothing.
const IMAGE_DATA_URL_RE = /^data:image\/(png|jpeg|gif|webp|svg\+xml)[;,]/i;

// Only moa's own images (same origin: attachments, relative URLs) and inline
// image data may load. A remote <img> would fire a request the moment the
// HTML is inserted, leaking the reader's IP and acting as a tracking pixel.
function isLoadableImageSrc(src) {
  if (IMAGE_DATA_URL_RE.test(src)) return true;
  try {
    const url = new URL(src, location.href);
    return (url.protocol === 'http:' || url.protocol === 'https:')
      && url.origin === location.origin;
  } catch {
    return false;
  }
}

// The hooks live on the shared DOMPurify instance (util/sanitize.js uses it
// too), so they only act while Markdown is being sanitized. No DOM (bun
// tests) means DOMPurify is a stub without addHook.
let sanitizingMarkdown = false;
if (typeof DOMPurify.addHook === 'function') {
  DOMPurify.addHook('uponSanitizeAttribute', (node, data) => {
    if (!sanitizingMarkdown || data.attrName === 'class') return;
    if (!ATTRS_BY_TAG[node.nodeName]?.includes(data.attrName)) data.keepAttr = false;
  });
  DOMPurify.addHook('afterSanitizeAttributes', (node) => {
    if (!sanitizingMarkdown) return;
    if (node.nodeName === 'INPUT') {
      // Only GFM task-list checkboxes, which are read-only.
      if ((node.getAttribute('type') || '').toLowerCase() !== 'checkbox') {
        node.remove();
        return;
      }
      node.setAttribute('disabled', '');
    }
    if (node.nodeName === 'IMG' && !isLoadableImageSrc(node.getAttribute('src') || '')) {
      // Remote images degrade to their alt text.
      node.replaceWith(node.ownerDocument.createTextNode(node.getAttribute('alt') || ''));
    }
  });
}

function sanitizeRendered(raw) {
  sanitizingMarkdown = true;
  try {
    return DOMPurify.sanitize(raw, SANITIZE_CONFIG);
  } finally {
    sanitizingMarkdown = false;
  }
}

function renderAndSanitizeMarkdown(text) {
  return sanitizeRendered(parseMarkdown(text));
}

function renderAndSanitizeAssistantMarkdown(text) {
  return sanitizeRendered(parseAssistantMarkdown(text));
}

export function renderMarkdown(text) {
  return renderCached(text, text, renderAndSanitizeMarkdown);
}

export function renderAssistantMarkdown(text) {
  return renderCached(`\u0000assistant:${text}`, text, renderAndSanitizeAssistantMarkdown);
}

// Same sanitizer and the same bounded cache as assistant prose; the key is
// namespaced because identical text renders differently in user mode.
// `mentions` ([{ label }]) are the message's @owner/@session mentions, painted
// as `.md-mention` spans; without them the render is exactly the plain one.
export function renderUserMarkdown(text, mentions) {
  if (mentions?.length) {
    const labels = mentions
      .map(({ label }, index) => ({ label, index }))
      .sort((a, b) => b.label.length - a.label.length);
    return renderCached(`\u0000usermention:${JSON.stringify(labels)}:${text}`, text, (t) => {
      mentionLabels = labels;
      try {
        return sanitizeRendered(userMentionMarked.parse(t));
      } finally {
        mentionLabels = null;
      }
    }, true);
  }
  // A user message is stable, so unlike tool output it is cached whatever its
  // size (the byte ceiling still bounds memory).
  return renderCached(`\u0000user:${text}`, text, (t) => sanitizeRendered(userMarked.parse(t)), true);
}

function renderCached(key, text, render, cacheLarge = false) {
  // Long tool results are unlikely to be revisited and would otherwise let
  // cached source plus HTML consume disproportionate memory.
  if (!cacheLarge && text.length > MARKDOWN_CACHE_MAX_SOURCE_BYTES) return render(text);

  const cached = markdownCache.get(key);
  if (cached) {
    markdownCache.delete(key);
    markdownCache.set(key, cached);
    return cached.html;
  }

  const html = render(text);
  const bytes = 2 * (key.length + html.length);
  if (bytes > MARKDOWN_CACHE_MAX_BYTES) return html;

  while (markdownCache.size >= MARKDOWN_CACHE_MAX_ENTRIES
    || markdownCacheBytes + bytes > MARKDOWN_CACHE_MAX_BYTES) {
    const oldest = markdownCache.entries().next().value;
    if (!oldest) break;
    markdownCache.delete(oldest[0]);
    markdownCacheBytes -= oldest[1].bytes;
  }
  markdownCache.set(key, { html, bytes });
  markdownCacheBytes += bytes;
  return html;
}

const CARET = '<span class="zl-caret"></span>';

// The streaming message grows by a few characters per frame, and rendering
// the whole of it every frame cost 27ms per frame at 10 KB and 52ms at 20 KB
// on 4x-throttled mobile. So each stream keeps the HTML of the blocks that can
// no longer change and re-renders only the active tail. Every frame must stay
// byte-identical to the full render of the text so far, so a block is final
// only when what follows cannot reach back into it:
// - it is closed by a blank line, and the line after it is complete, starts at
//   column 0 and is not a list marker (a list or an indented code block
//   continues across a blank line, and a new list item turns a tight list
//   loose);
// - it holds no raw HTML: an HTML block can span blank lines, and an unclosed
//   tag would change how the sanitizer nests whatever follows;
// - the message has no link reference definitions, which resolve links
//   anywhere in the document, before or after them.
// Anything else falls back to the full render for that frame. These states
// live apart from markdownCache on purpose: a cache entry per streamed prefix
// would evict the mounted transcript (see MARKDOWN_CACHE_MAX_ENTRIES).
const STREAM_STATES_MAX = 4;
const streamStates = [];
const LIST_MARKER_RE = /^(?:[-*+]|\d{1,9}[.)])(?:[ \t]|$)/;
const CARET_HTML = new Set([CARET, '<span class="zl-caret">', '</span>']);

// A committed prefix may be resumed only where the text after it opens a new
// block that cannot continue the previous one.
function startsNewBlock(text, at) {
  const end = text.indexOf('\n', at);
  if (end < 0) return false;
  const first = text.slice(at, end);
  return /^[^\s<]/.test(first) && !LIST_MARKER_RE.test(first);
}

function hasRawHtml(tokens) {
  for (const t of tokens) {
    if (t.type === 'html' && !CARET_HTML.has(t.raw)) return true;
    if (t.tokens && hasRawHtml(t.tokens)) return true;
    if (t.items && hasRawHtml(t.items)) return true;
    if (t.type === 'table' && [t.header, ...t.rows].some(hasRawHtml)) return true;
  }
  return false;
}

function streamStateFor(text, assistant) {
  let best = -1;
  for (let i = 0; i < streamStates.length; i++) {
    const { source } = streamStates[i];
    if (streamStates[i].assistant === assistant
      && (best < 0 || source.length > streamStates[best].source.length)
      && text.startsWith(source)
      && (!source || startsNewBlock(text, source.length))) best = i;
  }
  const state = best < 0 ? newStreamState(assistant) : streamStates.splice(best, 1)[0];
  streamStates.unshift(state);
  streamStates.length = Math.min(streamStates.length, STREAM_STATES_MAX);
  return state;
}

function newStreamState(assistant) {
  if (!assistant) return { assistant, source: '', html: '' };
  // `heading` is the plain HTML of the last committed Book delta heading still
  // in force, and `delta` the committed HTML after it: both stay apart from
  // `html` until the document ends or a later heading cancels the section.
  return { assistant, source: '', html: '', scan: { detailsDepth: 0 }, heading: null, delta: '', deltaFilled: false };
}

// Append the caret to the markdown source so marked keeps it in the final
// inline context instead of placing it after the prose block.
export function renderMarkdownWithCaret(text) {
  const { stable, tail } = renderStreamingMarkdown(text);
  return stable + tail;
}

// The same render split in two: `stable` is the HTML of the blocks that are
// final, which only ever grows by appending, and `tail` the rest, so the
// streaming prose can keep the DOM of the first and replace only the second.
export function renderStreamingMarkdown(text) {
  return renderStream(text, false);
}

// renderAssistantMarkdownWithCaret, incrementally: streamingHtml() of the
// result is byte-identical to it. While a committed Book delta section is in
// force the result also carries `book`, the { stable, tail } of the wrapper's
// content, so the active block streams inside the wrapper.
export function renderStreamingAssistantMarkdown(text) {
  return renderStream(text, true);
}

export function streamingHtml({ stable, tail, book }) {
  return book ? `${stable}${tail}${BOOK_DELTA_OPEN}${book.stable}${book.tail}${BOOK_DELTA_CLOSE}` : stable + tail;
}

function renderStream(text, assistant) {
  if (!text) return { stable: '', tail: CARET };
  // Normalize CRLF/CR once so marked's line-ending normalization does not make
  // token raw lengths diverge from tail.length and disable incremental parsing.
  if (text.includes('\r')) text = text.replace(/\r\n?/g, '\n');
  const state = streamStateFor(text, assistant);
  const tail = `${text.slice(state.source.length)}${CARET}`;
  const tokens = marked.lexer(tail);
  let length = 0;
  for (const t of tokens) length += t.raw.length;
  // marked normalizes line endings, so offsets would no longer map to text.
  if (length !== tail.length || Object.keys(tokens.links).length || hasRawHtml(tokens)) {
    const render = assistant ? renderAndSanitizeAssistantMarkdown : renderAndSanitizeMarkdown;
    return { stable: '', tail: render(text + CARET) };
  }
  let split = 0;
  let splitAt = 0;
  for (let i = 0, at = 0; i < tokens.length - 1; i++) {
    at += tokens[i].raw.length;
    if (tokens[i].type === 'space' && /\n[^\n]*\n/.test(tokens[i].raw) && startsNewBlock(tail, at)) {
      split = i + 1;
      splitAt = at;
    }
  }
  if (split) {
    if (assistant) commitAssistant(state, tokens.slice(0, split));
    else state.html += renderTokens(tokens.slice(0, split));
    state.source += tail.slice(0, splitAt);
  }
  const active = tokens.slice(split);
  return assistant ? assistantFrame(state, active) : { stable: state.html, tail: renderTokens(active) };
}

function renderTokens(tokens) {
  return sanitizeRendered(marked.parser(tokens));
}

// Commits finished blocks of the closing prose. A Book delta heading and what
// follows it are kept apart from the body: whether they are wrapped depends on
// the rest of the document.
function commitAssistant(state, tokens) {
  let from = 0;
  const flush = (to) => {
    if (to <= from) return;
    const segment = tokens.slice(from, to);
    const html = renderTokens(segment);
    if (state.heading == null) {
      state.html += html;
      return;
    }
    state.delta += html;
    if (segment.some((t) => t.type !== 'space')) state.deltaFilled = true;
  };
  for (let i = 0; i < tokens.length; i++) {
    const step = bookDeltaStep(state.scan, tokens[i]);
    if (!step || (step === BOOK_DELTA_CANCEL && state.heading == null)) continue;
    flush(i);
    if (state.heading != null) {
      state.html += state.heading + state.delta;
      state.heading = null;
      state.delta = '';
      state.deltaFilled = false;
    }
    if (step === BOOK_DELTA_MATCH) {
      state.heading = renderTokens([tokens[i]]);
      from = i + 1;
    } else {
      from = i;
    }
  }
  flush(tokens.length);
}

// Finishes the Book delta scan over the active tokens, as splitBookDeltaTokens
// does over the whole document. Only the transitions (a heading in the active
// tail opens or cancels the section) render anything committed differently.
function assistantFrame(state, tokens) {
  const scan = { ...state.scan };
  let match = state.heading == null ? null : -1;
  let filled = state.deltaFilled;
  for (let i = 0; i < tokens.length; i++) {
    const step = bookDeltaStep(scan, tokens[i]);
    if (step === BOOK_DELTA_MATCH) {
      match = i;
      filled = false;
    } else if (step === BOOK_DELTA_CANCEL) {
      match = null;
    } else if (match !== null && tokens[i].type !== 'space') {
      filled = true;
    }
  }
  if (match === -1 && filled) {
    return { stable: state.html, tail: '', book: { stable: BOOK_DELTA_LABEL + state.delta, tail: renderTokens(tokens) } };
  }
  const stable = state.heading == null ? state.html : state.html + state.heading + state.delta;
  if (match === null || match === -1 || !filled) return { stable, tail: renderTokens(tokens) };
  const body = marked.parser(tokens.slice(0, match));
  const delta = marked.parser(tokens.slice(match + 1));
  return { stable, tail: sanitizeRendered(`${body}${BOOK_DELTA_OPEN}${BOOK_DELTA_LABEL}${delta}${BOOK_DELTA_CLOSE}`) };
}

export function renderAssistantMarkdownWithCaret(text) {
  if (!text) return '<span class="zl-caret"></span>';
  return renderAndSanitizeAssistantMarkdown(`${text}<span class="zl-caret"></span>`);
}
