// markdown-stream-corpus.js — test-only: synthetic assistant markdown for the
// streaming-render equivalence checks (markdown-stream.test.js in bun, and
// scripts/markdown-security.test.mjs with the real DOMPurify in Chromium).
// Nothing in the app imports it.
//
// The generator leans on the constructs whose render depends on what comes
// after them, so a split that is only right "most of the time" shows up.

export const SESSION_ID = '5d18914e4e62ac2206e1d77f';

// Small documents where later text changes how earlier text renders, plus
// the ones that look splittable but are not.
export const HARD_CASES = [
  ['reference definition after its use', 'See [the docs][d] and [d].\n\nMore prose here.\n\n[d]: https://example.com/docs "Docs"\n\nTail.'],
  ['reference definition before its use', '[d]: https://example.com/docs\n\nIntro.\n\nSee [the docs][d].\n'],
  ['tight list turns loose', '- one\n- two\n\n- three\n\nafter\n'],
  ['list item continues after a blank line', '- one\n\n  continued paragraph\n- two\n\nafter\n'],
  ['ordered list continues after a blank line', '1. first\n\n2. second\n\n3) other list\n\nend'],
  ['nested list across a blank line', '- a\n  - b\n\n  - c\n\n- d\n'],
  ['indented code across a blank line', 'Intro.\n\n    line one\n\n    line two\n\nafter'],
  ['setext headings', 'Title\n===\n\nSub\n---\n\npara\n'],
  ['tilde fence with blank lines', 'Intro\n\n~~~go\nfunc a() {}\n\nfunc b() {}\n~~~\n\nafter'],
  ['longer fence holds a shorter one', 'x\n\n````md\n```js\n\nconst a = 1;\n\n```\n````\n\nafter'],
  ['fence inside a list item', '- item\n\n  ```js\n  const a = 1;\n\n  const b = 2;\n  ```\n\nafter'],
  ['unclosed fence at the end', 'Intro\n\n```python\ndef f():\n\n    return 1\n'],
  ['html block spanning blank lines', 'Intro\n\n<pre>\na\n\nb\n</pre>\n\nafter'],
  ['html comment spanning blank lines', 'Intro\n\n<!--\nhidden\n\nstill hidden\n-->\n\nafter'],
  ['details block', 'Intro\n\n<details>\n<summary>More</summary>\n\nBody **text**.\n\n</details>\n\nafter'],
  ['unclosed inline html', 'Some <b>bold\n\nnext paragraph\n\nlast'],
  ['table followed by a lazy row', '| a | b |\n|---|---|\n| 1 | 2 |\nlazy row\n\nafter'],
  ['blockquote continues lazily and across >', '> quoted\nlazy\n>\n> more\n\n> second\n\nafter'],
  ['emphasis does not cross a blank line', '*open\n\nclose*\n\n**x**'],
  ['session id and caret', `Session \`${SESSION_ID}\` done.\n\nNext \`${SESSION_ID}\``],
  ['trailing blank lines and spaces', 'para\n\n\n   \n\nnext  \nline\n\n'],
  ['carriage returns', 'one\r\n\r\n- a\r\n- b\r\n\r\nthree\r\n'],
  ['hr and list markers', 'a\n\n* * *\n\n- b\n\n---\n\n+ c\n\n___\n'],
  // The closing prose wraps a final `## Book delta` section, which depends on
  // the rest of the document (renderAssistantMarkdown).
  ['book delta at the end', 'Done in `main`.\n\n## Book delta\n- `work/a.md`: updated.\n- `decisions/x.md`: new.\n'],
  ['book delta with paragraphs, a table and code', 'Done.\n\n### Book delta\n\nFirst note.\n\n| file | change |\n|---|---|\n| a.md | new |\n\n```go\nx := 1\n```\n\nLast note.\n'],
  ['book delta cancelled by a later heading', 'Intro.\n\n## Book delta\n\n- a\n\nPara.\n\n## Next\n\nMore text.\n\n### Then\n'],
  ['book delta followed by a level 4 heading', 'Intro.\n\n## Book delta\n\nPara.\n\n#### Detail\n\nMore.\n\n# Title\n'],
  ['book delta several times', '## Book delta\n\n- first\n\n# Title\n\nBody.\n\n### BOOK DELTA\n\nSecond.\n\n## Book delta ##\n\n- third\n\nEnd.'],
  ['book delta inside a list, a quote and a fence', '- item\n\n  ## Book delta\n  - x\n\n> ## Book delta\n> - y\n\n```md\n## Book delta\n- z\n```\n\nend\n'],
  ['book delta setext and near misses', 'Book delta\n---\n\nnote\n\n## Book deltas\n\n## Book delta\nnext para\n\nBook delta\n===\n\ntext'],
  ['book delta right under a paragraph', 'Para line\n## Book delta\n- a\n\nb\n'],
  ['book delta after details in code', 'Use `<details>` here.\n\n## Book delta\n\n- x\n\ny\n'],
  ['book delta inside raw details', '<details>\n<summary>More</summary>\n\n## Book delta\n- inner\n</details>\n\n## Book delta\n\n- outer\n'],
  ['book delta with a session id', `Done.\n\n## Book delta\n\n- \`${SESSION_ID}\` reviewed.\n\nNext \`${SESSION_ID}\`.\n`],
];

// Deterministic PRNG (mulberry32), so a failing seed can be replayed.
export function rng(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const WORDS = ['the', 'session', 'stream', 'render', 'cache', 'frame', 'block', 'token', 'list', 'quote', 'code', 'mobile', 'delta', 'owner', 'moa', 'é', 'año', '<', '&', '>', 'a_b', '2*3', '#tag'];
const INLINE = [
  (r) => `**${word(r)} ${word(r)}**`,
  (r) => `*${word(r)}*`,
  (r) => `_${word(r)}_`,
  (r) => `\`${word(r)} ${word(r)}\``,
  () => `\`${SESSION_ID}\``,
  (r) => `[${word(r)}](https://example.com/${word(r)})`,
  (r) => `[${word(r)}][r${Math.floor(r() * 3)}]`,
  (r) => `[r${Math.floor(r() * 3)}]`,
  () => '<https://auto.example/x>',
  () => 'https://bare.example/path?q=1',
  () => '~~gone~~',
  () => 'a < b && c > d',
  () => '&copy; &amp;',
  () => '![img](https://img.example/p.png)',
  () => '\\*escaped\\*',
  () => '[^1]',
  () => '<b>raw</b>',
  () => '<i>open',
];

function pick(r, list) {
  return list[Math.floor(r() * list.length)];
}

function word(r) {
  return pick(r, WORDS);
}

// Most assistant prose carries no raw HTML, which is what takes the
// incremental path; `rawHtml` documents exercise the fallback.
let rawHtml = false;

function line(r) {
  const n = 2 + Math.floor(r() * 10);
  const out = [];
  const inline = rawHtml ? INLINE : INLINE.slice(0, -2);
  for (let i = 0; i < n; i++) out.push(r() < 0.2 ? pick(r, inline)(r) : word(r));
  return out.join(' ') + (r() < 0.1 ? '  ' : '');
}

function lines(r, max) {
  return Array.from({ length: 1 + Math.floor(r() * max) }, () => line(r)).join('\n');
}

const FENCE_LANGS = ['go', 'js', 'python', 'json', 'bash', 'xyz', ''];

function code(r) {
  return Array.from({ length: 1 + Math.floor(r() * 6) }, () => (r() < 0.2 ? '' : `  ${word(r)} := ${word(r)}(${word(r)}) // ${word(r)}`)).join('\n');
}

const BLOCKS = [
  (r) => lines(r, 3),
  (r) => lines(r, 3),
  (r) => `${'#'.repeat(1 + Math.floor(r() * 4))} ${line(r)}`,
  (r) => `${line(r)}\n${r() < 0.5 ? '===' : '---'}`,
  (r) => {
    const ordered = r() < 0.4;
    const marker = ordered ? pick(r, ['1.', '2.', '1)']) : pick(r, ['-', '*', '+']);
    const loose = r() < 0.3;
    const items = Array.from({ length: 1 + Math.floor(r() * 4) }, () => {
      let item = `${marker} ${r() < 0.15 ? pick(r, ['[ ] ', '[x] ']) : ''}${line(r)}`;
      if (r() < 0.2) item += `\n  ${pick(r, ['-', '1.'])} ${line(r)}`;
      if (r() < 0.15) item += `\n\n  ${line(r)}`;
      if (r() < 0.1) item += `\n\n  \`\`\`go\n${code(r).replace(/^/gm, '  ')}\n  \`\`\``;
      return item;
    });
    return items.join(loose ? '\n\n' : '\n');
  },
  (r) => {
    const fence = pick(r, ['```', '```', '~~~', '````']);
    const inner = fence === '````' && r() < 0.5 ? `\n\`\`\`\n${code(r)}\n\`\`\`` : '';
    return `${fence}${pick(r, FENCE_LANGS)}\n${code(r)}${inner}\n${fence}`;
  },
  (r) => code(r).split('\n').map((l) => (l ? `    ${l}` : '')).join('\n'),
  (r) => {
    const cols = 1 + Math.floor(r() * 3);
    const row = () => `| ${Array.from({ length: cols }, () => word(r)).join(' | ')} |`;
    const rows = Array.from({ length: 1 + Math.floor(r() * 3) }, row);
    return [row(), `|${' --- |'.repeat(cols)}`, ...rows].join('\n') + (r() < 0.2 ? `\n${word(r)} lazy` : '');
  },
  (r) => {
    const body = Array.from({ length: 1 + Math.floor(r() * 3) }, () => (r() < 0.2 ? '>' : `> ${line(r)}`));
    if (r() < 0.2) body.push(line(r));
    if (r() < 0.15) body.push('> - quoted item');
    return body.join('\n');
  },
  (r) => pick(r, ['---', '***', '___', '* * *']),
  (r) => `${pick(r, ['##', '###', '####', '#', '##'])} ${pick(r, ['Book delta', 'book DELTA', 'Book delta ##', 'Book deltas', 'Book  delta'])}`,
  (r) => pick(r, [
    '<details>\n<summary>More</summary>\n\nhidden **body**\n\n</details>',
    '<!--\nnote\n\nstill note\n-->',
    '<pre>\nraw\n\nraw again\n</pre>',
    '<div>\nblock\n</div>',
    `<span>${line(r)}</span>`,
  ]),
  (r) => `[r${Math.floor(r() * 3)}]: https://ref.example/${word(r)}${r() < 0.5 ? ' "T"' : ''}`,
];

const [LIST_BLOCK, FENCE_BLOCK, , TABLE_BLOCK] = BLOCKS.slice(4);

const SEPARATORS = ['\n\n', '\n\n', '\n\n', '\n', '\n\n\n', '\n  \n'];

// One synthetic assistant message. Raw HTML and reference definitions only
// appear in a quarter of the documents (and CRLF in a few), so most of them
// exercise the incremental path rather than its full-render fallback.
export function generateMarkdown(r, blocks = 4 + Math.floor(r() * 14)) {
  rawHtml = r() < 0.25;
  let out = '';
  for (let i = 0; i < blocks; i++) {
    let gen = pick(r, BLOCKS);
    if ((gen === BLOCKS[BLOCKS.length - 1] || gen === BLOCKS[BLOCKS.length - 2]) && (!rawHtml || r() < 0.5)) gen = BLOCKS[0];
    out += (i ? pick(r, SEPARATORS) : '') + gen(r);
  }
  if (r() < 0.4) out += bookDeltaSection(r);
  if (r() < 0.1) out += `\n\n\`\`\`${pick(r, FENCE_LANGS)}\n${code(r)}`; // unclosed
  if (r() < 0.03) out = out.replace(/\n/g, '\r\n');
  return out;
}

// The closing section an assistant turn usually ends with, sometimes followed
// by more text that keeps it from being the last section.
function bookDeltaSection(r) {
  let out = `\n\n${pick(r, ['## Book delta', '### Book delta', '## book delta', '## Book delta'])}${pick(r, ['\n', '\n\n'])}`;
  const blocks = 1 + Math.floor(r() * 4);
  for (let i = 0; i < blocks; i++) {
    out += (i ? pick(r, SEPARATORS) : '') + pick(r, [BLOCKS[0], LIST_BLOCK, LIST_BLOCK, FENCE_BLOCK, TABLE_BLOCK])(r);
  }
  if (r() < 0.25) out += `\n\n${pick(r, ['## Next', '### Next', '#### Detail', '# Title'])}\n\n${lines(r, 2)}`;
  return out;
}

// Deltas of random length, as the provider streams them.
export function chunkPrefixes(r, text) {
  const out = [];
  const small = r() < 0.15;
  for (let i = 0; i < text.length;) {
    i = Math.min(text.length, i + 1 + Math.floor(r() * (small ? 4 : 48)));
    out.push(text.slice(0, i));
  }
  return out;
}
