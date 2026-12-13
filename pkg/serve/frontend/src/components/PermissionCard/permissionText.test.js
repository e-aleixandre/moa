import { test, expect } from "bun:test";
import { permissionParts } from "./permissionText.js";
import { formatArgs } from "../../data/util/format.js";

function codes(text, json = false) {
  return permissionParts(text, json).filter((part) => part.code).map((part) => part.code);
}

test("all bidi controls, including embeddings, marks and isolates, become distinct tokens", () => {
  expect(codes("\u061c\u200e\u200f\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069")).toEqual([
    "U+061C", "U+200E", "U+200F", "U+202A", "U+202B", "U+202C", "U+202D", "U+202E",
    "U+2066", "U+2067", "U+2068", "U+2069",
  ]);
});

test("a real override cannot reorder the suffix or masquerade as literal U+202E", () => {
  expect(permissionParts("ls informe\u202etxt.pdf U+202E")).toEqual([
    "ls informe", { code: "U+202E", char: "\u202e" }, "txt.pdf U+202E",
  ]);
});

test("zero-width characters, soft hyphens, invisible operators, blank and tag characters", () => {
  expect(codes("\u200b\u200c\u200d\ufeff\u00ad\u034f\u180e\u2060\u2062\u2800\u{e0061}")).toEqual([
    "U+200B", "U+200C", "U+200D", "U+FEFF", "U+00AD", "U+034F", "U+180E", "U+2060",
    "U+2062", "U+2800", "U+E0061",
  ]);
});

test("C0 except TAB/LF, C1 and DEL, including NUL and terminal escapes", () => {
  for (let cp = 0; cp <= 0x9f; cp++) {
    if (cp === 9 || cp === 10 || (cp >= 0x20 && cp < 0x7f)) continue;
    const char = String.fromCodePoint(cp);
    expect(codes(`a${char}b`)).toEqual([`U+00${cp.toString(16).toUpperCase().padStart(2, "0")}`]);
  }
});

test("tabs and line breaks stay intact while carriage return is marked", () => {
  expect(permissionParts("a\tb\r\n\nc")).toEqual([
    "a\tb", { code: "U+000D", char: "\r" }, "\n\nc",
  ]);
  const formatted = formatArgs({ path: "a\tb\nc" });
  expect(permissionParts(formatted, true)).toEqual([formatted]);
  expect(codes(" \u00a0\u2009\u2028\u2029\u202f ")).toEqual(["U+00A0", "U+2009", "U+2028", "U+2029", "U+202F"]);
});

test("ordinary scripts, combining accents, ideographic variants and emoji stay in one slice", () => {
  for (const text of [
    "/home/محمد/مُستندات/التقرير.pdf", "中文　日本語 邊\u{e0100} 한글", "café cafe\u0301",
    "👨‍👩‍👧‍👦 👩🏿‍💻 🏳️‍🌈 ❤️ 1️⃣ 🇪🇸 ✈︎", "🏴\u{e0067}\u{e0062}\u{e0065}\u{e006e}\u{e0067}\u{e007f}",
    String.raw`echo U+202E \u202E \t \n`,
  ]) expect(permissionParts(text)).toEqual([text]);
  expect(permissionParts("")).toEqual([]);
});

test("stray selectors and joiners are not exempt just because an emoji is nearby", () => {
  expect(codes("x\u200d👩‍💻\u200d.txt\ufe0f\u{e0100}")).toEqual(["U+200D", "U+200D", "U+FE0F", "U+E0100"]);
  expect(codes("😀\u200d😀")).toEqual(["U+200D"]);
});

test("filenames in structured arguments distinguish escaped controls from literal backslashes", () => {
  const args = { files: [{ path: "a\tb\ufeff\u0000\u001b\n\u202e" }, { path: String.raw`\t\n\r\b\u0000` }] };
  const before = JSON.stringify(args);
  expect(codes(formatArgs(args), true)).toEqual(["U+FEFF", "U+0000", "U+001B", "U+202E"]);
  expect(JSON.stringify(args)).toBe(before);
  const normal = formatArgs({ path: "~/文書", files: ["a", "b"] });
  expect(permissionParts(normal, true)).toEqual([normal]);
});

test("CJK punctuation keeps its standardized variation selector without a badge", () => {
  const text = "文\u3001\uFE00字";
  expect(permissionParts(text)).toEqual([text]);
  expect(permissionParts(`${text}\u202e`)).toEqual([text, { code: "U+202E", char: "\u202e" }]);
});

test("the visible Arabic end-of-ayah sign stays attached to its number", () => {
  const text = "\u06DD١";
  expect(permissionParts(text)).toEqual([text]);
  const args = formatArgs({ path: `/tmp/${text}.pdf` });
  expect(permissionParts(args, true)).toEqual([args]);
});

test("blank fillers, annotation controls and repeated ideographic selectors cannot hide in a path", () => {
  expect(codes("\u3164\uffa0\ufffa\u{1d173}邊\u{e0100}\u{e0101}")).toEqual([
    "U+3164", "U+FFA0", "U+FFFA", "U+1D173", "U+E0101",
  ]);
});
