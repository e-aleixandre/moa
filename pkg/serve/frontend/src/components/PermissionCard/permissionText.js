import emojiRegex from "emoji-regex";

// Format characters can be visible (e.g. Arabic end of ayah), and variation
// selectors belong to the preceding glyph. Target only specific controls.
const controls = String.raw`\u0000-\u0008\u000B-\u001F\u007F-\u009F`;
const bidi = String.raw`\u061C\u200E\u200F\u202A-\u202E\u2066-\u2069`;
const invisible = String.raw`\u00AD\u034F\u180E\u200B-\u200D\u2060-\u2064\u206A-\u206F\uFEFF\uFFF9-\uFFFB\u{1D173}-\u{1D17A}\u{E0000}-\u{E007F}`;
const spaces = String.raw`\u00A0\u1680\u2000-\u200A\u2028\u2029\u202F\u205F\u2800\u3164\uFFA0`;
// Only flag orphaned emoji / ideographic selectors. Other selectors can
// legitimately modify punctuation, maths or letters in several scripts.
const variants = String.raw`\p{Emoji}[\uFE0E\uFE0F]|\p{Unified_Ideograph}[\u{E0100}-\u{E01EF}]`;
const selectors = String.raw`\uFE0E\uFE0F\u{E0100}-\u{E01EF}`;
const rawPattern = new RegExp(`${variants}|(?<control>[${controls}${bidi}${invisible}${spaces}${selectors}])`, "gu");

// Match JSON-escaped C0 controls too, leaving tabs, line feeds and literal
// backslashes alone. formatArgs uses the short escapes for TAB and LF.
const jsonEscape = String.raw`\\\\|(?<escape>\\(?:[bfr]|u00[01][0-9a-f]))`;
const jsonPattern = new RegExp(`${jsonEscape}|${rawPattern.source}`, rawPattern.flags);

// Only the display layer sees these parts. Keep ordinary text in contiguous
// slices so combining marks, shaping and selection work as before.
export function permissionParts(text, json = false) {
  const parts = [];
  // Walk emoji and controls in order. Use the same sequence data even on
  // WebViews without RegExp v: not every pair of pictographs can take a ZWJ.
  const emojis = text.matchAll(emojiRegex());
  let emoji = emojis.next().value;
  let start = 0;
  for (const match of text.matchAll(json ? jsonPattern : rawPattern)) {
    const { control, escape } = match.groups;
    if (!control && !escape) continue;
    while (emoji && emoji.index + emoji[0].length <= match.index) emoji = emojis.next().value;
    if (emoji && emoji.index <= match.index) continue;
    const char = control || JSON.parse(`"${escape}"`);
    if (start < match.index) parts.push(text.slice(start, match.index));
    const hex = char.codePointAt(0).toString(16).toUpperCase().padStart(4, "0");
    parts.push({ code: `U+${hex}`, char });
    start = match.index + match[0].length;
  }
  if (start < text.length) parts.push(text.slice(start));
  return parts;
}
