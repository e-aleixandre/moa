// check-fields — guards the two rules that produced the drift this design
// system work had to undo. Both are mechanical facts, not matters of taste:
// a reviewer cannot reliably spot either by reading a diff.
//
//   1. No editable control renders below 16px. iOS Safari zooms the page when
//      a field smaller than that takes focus, which on the PWA looks like the
//      app jumping. The primitive hard-codes --text-input for this reason;
//      this catches anyone setting a smaller size on an input by hand.
//
//   2. The raw <input>/<textarea> count does not grow. There is a Field
//      primitive now, so a new raw input is either a case Field should cover
//      (extend it) or a genuine exception (add it here, with the reason).
//      A ratchet rather than a ban: the remaining ones are listed, not
//      forbidden, and the number can only go down.
//
// Run: node scripts/check-fields.mjs [--font-size-only]

import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

const SRC = new URL("../src", import.meta.url).pathname;

// Raw inputs that are deliberately not the Field primitive. Each needs a
// reason: this list is the record of what is left, so it has to explain
// itself.
const ALLOWED_RAW = new Map([
  ["layout/Composer/Composer.jsx", "type=file (hidden picker) and the composer textarea, which grows with content"],
  ["components/CommandPalette/CommandPalette.jsx", "leading slot is sometimes an interactive breadcrumb button; Field marks that slot aria-hidden"],
  ["layout/mobile/MobileStatusLine/MobileStatusLine.jsx", "type=range slider, not a text field"],
  ["components/GlobalSettings/GlobalSettings.jsx", "type=number with its own stepper affordance (the compaction threshold), and the allowlist's type=search, both inside the moved catalogue sheet whose field chrome is its own"],
  ["components/SessionPanel/SessionPanel.jsx", "the session name, whose chrome is the catalogue field (16px, iOS floor), not the Field primitive"],
  ["components/SessionPanel/UsagePage.jsx", "type=range slider for compact-at, not a text field"],
  ["layout/Sidebar/Sidebar.jsx", "the catalogue's search well (16px, iOS floor); Field's chrome is a different surface"],
  ["components/Tasks/TaskDetail.jsx", "the task editor edits in place (title, details, subtasks, find-a-task): borderless tk-field at 16px, not Field's boxed chrome"],
  ["components/Tasks/parts.jsx", "the completion note and Move's search well (tk-field, 16px), the same in-place surface as the task editor"],
  ["components/Tasks/Thread.jsx", "the thread's comment field: the completion note's in-place tk-field surface (16px), growing with its text"],
  ["components/Tasks/Scheduled.jsx", "the scheduled task editor: the same in-place tk-field surface as TaskDetail (16px), and When's native date/time pickers (sch-pick-in, 16px)"],
  ["components/DecisionCase/CaseOptions.jsx", "a case's own-words answer and its questions: one borderless 16px field that grows with its text inside a row that is already its chrome"],
  ["primitives/Field/Field.jsx", "the primitive itself"],
]);

// Editable elements whose font-size must not go below this.
const MIN_INPUT_PX = 16;

const files = [];
(function walk(dir) {
  for (const entry of readdirSync(dir)) {
    const full = join(dir, entry);
    if (statSync(full).isDirectory()) {
      if (entry === "catalog") continue; // the design lab is not shipped
      walk(full);
    } else if (/\.(jsx?|css)$/.test(entry)) {
      files.push(full);
    }
  }
})(SRC);

const fontOnly = process.argv.includes("--font-size-only");

// Rule 1 reads CSS as rules, not lines: a selector list, @media nesting and
// var() tokens are all resolved, and anything it cannot size for certain
// (calc, em, %, a token defined twice) is left alone rather than guessed.
const stripComments = (t) => t.replace(/\/\*[\s\S]*?\*\//g, (m) => m.replace(/[^\n]/g, " "));

const tokens = new Map();
for (const file of files) {
  if (!file.endsWith(".css")) continue;
  for (const m of stripComments(readFileSync(file, "utf8")).matchAll(/(--[\w-]+)\s*:\s*([^;{}]+)/g)) {
    const v = m[2].trim();
    if (!tokens.has(m[1])) tokens.set(m[1], v);
    else if (tokens.get(m[1]) !== v) tokens.set(m[1], null); // ambiguous
  }
}

function toPx(value, depth = 0) {
  const v = value.trim().replace(/\s*!important$/, "");
  if (depth > 8) return null;
  let m = v.match(/^(\d+(?:\.\d+)?)px$/);
  if (m) return parseFloat(m[1]);
  m = v.match(/^(\d+(?:\.\d+)?)rem$/);
  if (m) return parseFloat(m[1]) * 16;
  m = v.match(/^var\(\s*(--[\w-]+)\s*(?:,\s*(.+))?\)$/);
  if (m) {
    const t = tokens.get(m[1]);
    if (t) return toPx(t, depth + 1);
    if (t === undefined && m[2]) return toPx(m[2], depth + 1);
  }
  return null;
}

// Types iOS never zooms into: they take no typed text.
const NON_TEXT = /\[type=["']?(checkbox|radio|range|color|file|submit|button|reset|image|hidden)["']?\]/;

// Whether any selector in the list styles an editable control itself (its
// subject, the last compound), not a label beside it or its placeholder.
function targetsEditable(selectorList) {
  return selectorList.split(",").some((sel) => {
    const parts = sel.trim().split(/\s*[>+~]\s*|\s+/);
    const subject = parts[parts.length - 1];
    if (subject.includes("::") || NON_TEXT.test(subject)) return false;
    if (/(^|[^\w-])(input|textarea|select)(?![\w-])|field-input/.test(subject)) return true;
    // Classes named for their field (.zl-input, .pal-input), unless marked
    // as the read-only rendering of one.
    return /\w-(input|textarea)(?![\w-])/.test(subject) && !subject.includes(".is-static");
  });
}

function smallEditableFonts(source) {
  const text = stripComments(source);
  const found = [];
  const stack = [];
  let start = 0;
  for (let p = 0; p < text.length; p++) {
    const c = text[p];
    if (c === "{") {
      stack.push({ selector: text.slice(start, p).trim(), from: p + 1, nested: [] });
      start = p + 1;
    } else if (c === "}") {
      const rule = stack.pop();
      start = p + 1;
      if (!rule) continue;
      if (stack.length) stack[stack.length - 1].nested.push([rule.from - 1, p + 1]);
      if (rule.selector.startsWith("@") || !targetsEditable(rule.selector)) continue;
      // The rule's own declarations: its body without nested rules.
      let body = "";
      let at = rule.from;
      for (const [a, b] of rule.nested) {
        body += text.slice(at, a) + " ".repeat(b - a);
        at = b;
      }
      body += text.slice(at, p);
      for (const m of body.matchAll(/(?:^|[;\s])font-size\s*:\s*([^;}]+)/g)) {
        const px = toPx(m[1]);
        if (px !== null && px < MIN_INPUT_PX) {
          found.push({
            line: text.slice(0, rule.from + m.index).split("\n").length + (m[0].match(/^\s*\n/) ? 1 : 0),
            px,
            value: m[1].trim(),
            selector: rule.selector.replace(/\s+/g, " "),
          });
        }
      }
    } else if (c === ";") {
      start = p + 1;
    }
  }
  return found;
}

const problems = [];

for (const file of files) {
  const rel = relative(SRC, file);
  const text = readFileSync(file, "utf8");
  const lines = text.split("\n");

  if (file.endsWith(".css")) {
    for (const p of smallEditableFonts(text)) {
      problems.push(
        `${rel}:${p.line}  editable control at ${p.px}px (min ${MIN_INPUT_PX}px — iOS zooms below this)\n` +
        `    ${p.selector} { font-size: ${p.value} }`,
      );
    }
    continue;
  }
  if (fontOnly) continue;

  const raw = lines.reduce((n, line) => n + (/<(input|textarea)[\s>]/.test(line) ? 1 : 0), 0);
  if (raw > 0 && !ALLOWED_RAW.has(rel)) {
    problems.push(
      `${rel}  ${raw} raw <input>/<textarea>. Use the Field primitive, or add this file to\n` +
      `    ALLOWED_RAW in scripts/check-fields.mjs with the reason it cannot.`,
    );
  }
}

if (problems.length) {
  console.error("check-fields: " + problems.length + " problem(s)\n");
  for (const p of problems) console.error("  " + p + "\n");
  process.exit(1);
}

console.log(fontOnly
  ? `check-fields: ok (no editable control below ${MIN_INPUT_PX}px)`
  : `check-fields: ok (${files.length} files, ${ALLOWED_RAW.size} documented exceptions)`);
