// markdown-stream.test.js — run with `bun test`
//
// renderMarkdownWithCaret renders the streaming message incrementally: it
// reuses the HTML of blocks that can no longer change and re-renders only the
// active tail. The contract is that every frame is byte-identical to the full
// render of the text received so far. Bun has no DOM, so DOMPurify is stubbed
// to identity here and the comparison is against the unsanitized full parse;
// scripts/markdown-security.test.mjs repeats it with the real sanitizer.
import { test, expect, beforeAll, afterAll } from 'bun:test';
import DOMPurify from 'dompurify';
import {
  parseMarkdown,
  renderAssistantMarkdownWithCaret,
  renderMarkdown,
  renderMarkdownWithCaret,
  renderStreamingAssistantMarkdown,
  streamingHtml,
} from './markdown.js';
import { HARD_CASES, chunkPrefixes, generateMarkdown, rng } from './markdown-stream-corpus.js';
import { docChildren } from '../../layout/Stream/ConversationStream.jsx';

const CARET = '<span class="zl-caret"></span>';
const full = (text) => (text ? parseMarkdown(text + CARET) : CARET);

let sanitized = [];
let realSanitize;
beforeAll(() => {
  realSanitize = DOMPurify.sanitize;
  DOMPurify.sanitize = (html) => {
    sanitized.push(html);
    return html;
  };
});
afterAll(() => {
  DOMPurify.sanitize = realSanitize;
});

function firstMismatch(prefixes) {
  for (const p of prefixes) {
    const got = renderMarkdownWithCaret(p);
    const want = full(p);
    if (got !== want) return { prefix: p, got, want };
  }
  return null;
}

// The closing prose streams through renderStreamingAssistantMarkdown, whose
// frames must equal renderAssistantMarkdownWithCaret (Book delta wrapper
// included). `wrappedFrames` counts the frames that had the wrapper.
let wrappedFrames = 0;
function firstAssistantMismatch(prefixes) {
  for (const p of prefixes) {
    const got = streamingHtml(renderStreamingAssistantMarkdown(p));
    const want = renderAssistantMarkdownWithCaret(p);
    if (got !== want) return { prefix: p, got, want };
    if (want.includes('<div class="zl-book-delta">')) wrappedFrames++;
  }
  return null;
}

const everyPrefix = (text) => Array.from({ length: text.length }, (_, i) => text.slice(0, i + 1));

for (const [name, doc] of HARD_CASES) {
  test(`streaming frame equals the full render: ${name}`, () => {
    expect(firstMismatch(everyPrefix(doc))).toBeNull();
  });
  test(`streaming closing prose equals the full assistant render: ${name}`, () => {
    expect(firstAssistantMismatch(everyPrefix(doc))).toBeNull();
  });
}

// A wider local sweep: MOA_MD_STREAM_DOCS=5000 bun test markdown-stream
const GENERATED_DOCS = Number(process.env.MOA_MD_STREAM_DOCS) || 40;

test('streaming frames equal the full render on generated documents', () => {
  let docs = 0;
  let frames = 0;
  for (let seed = 1; seed <= GENERATED_DOCS; seed++) {
    const r = rng(seed);
    const prefixes = chunkPrefixes(r, generateMarkdown(r));
    const miss = firstMismatch(prefixes);
    if (miss) throw new Error(`seed ${seed}: ${JSON.stringify(miss.prefix)}\n--- got\n${miss.got}\n--- want\n${miss.want}`);
    docs++;
    frames += prefixes.length;
  }
  expect(docs).toBe(GENERATED_DOCS);
  expect(frames).toBeGreaterThan(GENERATED_DOCS * 20);
}, 60_000);

test('streaming closing prose equals the full assistant render on generated documents', () => {
  let frames = 0;
  wrappedFrames = 0;
  for (let seed = 1; seed <= GENERATED_DOCS; seed++) {
    const r = rng(seed);
    const prefixes = chunkPrefixes(r, generateMarkdown(r));
    const miss = firstAssistantMismatch(prefixes);
    if (miss) throw new Error(`seed ${seed}: ${JSON.stringify(miss.prefix)}\n--- got\n${miss.got}\n--- want\n${miss.want}`);
    frames += prefixes.length;
  }
  if (process.env.MOA_MD_STREAM_DOCS) console.log(`assistant: ${GENERATED_DOCS} docs, ${frames} frames, ${wrappedFrames} with the Book delta wrapper`);
  expect(frames).toBeGreaterThan(GENERATED_DOCS * 20);
  expect(wrappedFrames).toBeGreaterThan(GENERATED_DOCS);
}, 60_000);

test('two messages streaming at once each stay equal to their full render', () => {
  const r = rng(7);
  const a = chunkPrefixes(r, generateMarkdown(r, 20));
  const b = chunkPrefixes(r, generateMarkdown(r, 20));
  for (let i = 0; i < Math.max(a.length, b.length); i++) {
    const pa = a[Math.min(i, a.length - 1)];
    const pb = b[Math.min(i, b.length - 1)];
    expect(renderMarkdownWithCaret(pa)).toBe(full(pa));
    expect(renderMarkdownWithCaret(pb)).toBe(full(pb));
  }
}, 60_000);

test('a message that shares a stable prefix with an earlier one but continues differently', () => {
  // The first stream commits "- a" as a finished list; the second continues
  // the same list, which changes it. Reusing the first stream's work as is
  // would be wrong for the second.
  for (const p of everyPrefix('- a\n\nnext paragraph\n')) renderMarkdownWithCaret(p);
  expect(firstMismatch(everyPrefix('- a\n\n- b\n\nnext\n'))).toBeNull();
  for (const p of everyPrefix('    code\n\nparagraph\n')) renderMarkdownWithCaret(p);
  expect(firstMismatch(everyPrefix('    code\n\n    more code\n\nparagraph\n'))).toBeNull();
});

// A ~20 KB answer of ordinary paragraphs, lists and code, streamed in small
// deltas: each frame must only pay for the block being written, not for the
// whole message so far. The full re-render this replaces sanitized the entire
// prefix on every frame (~20 KB per frame at the end).
test('a frame late in a long answer re-renders only the active block', () => {
  const r = rng(99);
  let doc = '';
  while (doc.length < 20 * 1024) {
    doc += `## Step ${doc.length}\n\n${'The stream keeps a stable prefix while the tail grows. '.repeat(4)}\n\n`;
    doc += '- first point with `code`\n- second point with **bold**\n\n';
    doc += '```go\nfunc main() {\n\tfmt.Println("hi")\n}\n```\n\n';
  }
  const prefixes = chunkPrefixes(r, doc);
  let worst = 0;
  for (const p of prefixes) {
    sanitized = [];
    renderMarkdownWithCaret(p);
    const bytes = sanitized.reduce((n, s) => n + s.length, 0);
    if (p.length > 4 * 1024) worst = Math.max(worst, bytes);
  }
  expect(doc.length).toBeGreaterThan(20 * 1024);
  // The largest block (heading + paragraph + list + fence) renders to ~1.2 KB;
  // twice that leaves room for a frame that commits one block and renders the
  // next.
  expect(worst).toBeLessThan(3 * 1024);
});

// The streaming message is usually the turn's closing prose, which wraps a
// final Book delta section. The wrapper must be there while it streams, not
// appear at the end.
const proseFrame = (text) => {
  const blocks = [{ type: 'prose', id: 'p1', text: 'Earlier prose.' }, { type: 'ledger', id: 'l1', rows: [] }, { type: 'prose', id: 'p2', text, caret: true }];
  const props = docChildren(blocks, () => {}, true, 's1', () => {}).at(-1).props;
  return props.stream ? streamingHtml(props.stream) : props.html;
};

test('the closing prose keeps its Book delta style while it streams', () => {
  const doc = 'Merged in `main`.\n\n## Book delta\n\n- `work/a.md`: updated.\n\nOne more note.\n\n- `decisions/x.md`: new.\n';
  const from = doc.indexOf('- `work');
  for (let i = from + 1; i <= doc.length; i++) {
    const html = proseFrame(doc.slice(0, i));
    expect(html).toContain('<div class="zl-book-delta"><h2 class="zl-book-delta-label">Book delta</h2>');
    expect(html).toBe(renderAssistantMarkdownWithCaret(doc.slice(0, i)));
  }
});

// The same ~20 KB answer ending in a Book delta section that grows to ~3 KB:
// frames with the wrapper open must cost like the others, only the block
// being written (the wrapper's tail), not the section or the whole message.
test('frames with the Book delta wrapper open re-render only the active block', () => {
  const r = rng(98);
  let doc = '';
  while (doc.length < 20 * 1024) {
    doc += `## Step ${doc.length}\n\n${'The stream keeps a stable prefix while the tail grows. '.repeat(4)}\n\n`;
    doc += '- first point with `code`\n- second point with **bold**\n\n';
  }
  doc += '## Book delta\n\n';
  for (let i = 0; i < 12; i++) doc += `- \`work/note-${i}.md\`: what changed and why, in one line.\n\nA paragraph on note ${i} that the next session needs to know.\n\n`;
  const prefixes = chunkPrefixes(r, doc);
  let wrapped = 0;
  let worst = 0;
  for (const p of prefixes) {
    sanitized = [];
    const html = proseFrame(p);
    const bytes = sanitized.reduce((n, s) => n + s.length, 0);
    if (!html.includes('zl-book-delta')) continue;
    wrapped++;
    worst = Math.max(worst, bytes);
  }
  expect(wrapped).toBeGreaterThan(30);
  expect(worst).toBeLessThan(3 * 1024);
});

test('streaming adds nothing to the transcript cache', () => {
  // Every streaming frame also re-renders the whole mounted transcript from
  // the markdown cache (see markdown.test.js). Streamed prefixes must not take
  // cache slots, or a long stream would evict the transcript and make every
  // later frame re-render it.
  const blocks = Array.from({ length: 1990 }, (_, i) => `Turn ${i} ${crypto.randomUUID()}\n\n- stable block`);
  for (const b of blocks) renderMarkdown(b);
  const r = rng(3);
  for (const p of chunkPrefixes(r, generateMarkdown(r, 40))) renderMarkdownWithCaret(p);
  sanitized = [];
  for (const b of blocks) renderMarkdown(b);
  expect(sanitized).toHaveLength(0);
});
