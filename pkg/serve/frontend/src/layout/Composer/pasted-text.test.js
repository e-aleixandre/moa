import { expect, test } from "bun:test";
import {
  buildPastedFile, insertLiteral, isLongPaste, pastedFileName, pasteClipboardAsFile,
  renameAttachment, renamedFile,
} from "./pasted-text.js";

test("short pastes stay inline: under 2000 chars and under 30 lines", () => {
  expect(isLongPaste("hello")).toBe(false);
  expect(isLongPaste("x".repeat(1999))).toBe(false);
  expect(isLongPaste(Array(29).fill("a").join("\n"))).toBe(false);
  expect(isLongPaste("")).toBe(false);
});

test("long pastes: 2000 chars or 30 lines", () => {
  expect(isLongPaste("x".repeat(2000))).toBe(true);
  expect(isLongPaste(Array(30).fill("a").join("\n"))).toBe(true);
});

test("names: slug of the # title for Markdown, pasted.txt otherwise, no duplicates", () => {
  expect(pastedFileName("# Propuesta: Feature Ñandú!\n\nbody")).toBe("propuesta-feature-nandu.md");
  expect(pastedFileName("# " + "long title ".repeat(10) + "\n")).toMatch(/^[a-z-]{1,40}\.md$/);
  expect(pastedFileName("intro\n\n```js\nx\n```")).toBe("pasted.md");
  expect(pastedFileName("## only h2\ntext")).toBe("pasted.md");
  expect(pastedFileName("plain words")).toBe("pasted.txt");
  expect(pastedFileName("plain", ["pasted.txt"])).toBe("pasted-2.txt");
  expect(pastedFileName("plain", ["pasted.txt", "pasted-2.txt"])).toBe("pasted-3.txt");
  expect(pastedFileName("# A\n", ["a.md"])).toBe("a-2.md");
});

test("the built File carries the text and the right type", async () => {
  const md = buildPastedFile("# T\nbody");
  expect([md.name, md.type.split(";")[0], await md.text()]).toEqual(["t.md", "text/markdown", "# T\nbody"]);
  const txt = buildPastedFile("plain");
  expect([txt.name, txt.type.split(";")[0]]).toEqual(["pasted.txt", "text/plain"]);
});

test("renaming keeps the extension unless one is typed; empty is refused", () => {
  expect(renamedFile("pasted.md", "propuesta-feature")).toBe("propuesta-feature.md");
  expect(renamedFile("pasted.md", "notes.txt")).toBe("notes.txt");
  expect(renamedFile("pasted.md", "   ")).toBeNull();
  expect(renamedFile("pasted.md", "a/b")).toBe("a-b.md");
});

test("the renamed name is what the send payload carries", () => {
  const list = [{ name: "pasted.md", mime: "text/markdown", data: "eA==", size: 1, isImage: false, pastedText: "x" }];
  const next = renameAttachment(list, 0, "propuesta-feature");
  expect(next[0].name).toBe("propuesta-feature.md");
  expect(next.map((a) => ({ name: a.name, mime: a.mime, data: a.data }))).toEqual([
    { name: "propuesta-feature.md", mime: "text/markdown", data: "eA==" },
  ]);
  expect(renameAttachment(list, 0, "")).toBe(list);
  expect(renameAttachment([{ ...list[0], isImage: true }], 0, "x")[0].name).toBe("pasted.md");
});

test("Paste as text returns the original verbatim at the caret", () => {
  const text = "# T\n\n  indented\ttab\n```\n";
  expect(insertLiteral("abcdef", 2, 4, text)).toEqual({ value: "ab" + text + "ef", caret: 2 + text.length });
});

test("+ → Paste as file: attaches short text, explains an empty or blocked clipboard", async () => {
  const toasts = [];
  const attached = [];
  const run = (clipboard) => pasteClipboardAsFile({ clipboard, attach: (t) => attached.push(t), toast: (t) => toasts.push(t.title) });
  expect(await run({ readText: async () => "short" })).toBe(true);
  expect(attached).toEqual(["short"]);
  expect(await run({ readText: async () => " \n" })).toBe(false);
  expect(await run({ readText: async () => { throw new Error("NotAllowedError"); } })).toBe(false);
  expect(await run(undefined)).toBe(false);
  expect(toasts).toEqual(["Clipboard is empty", "Clipboard blocked", "Clipboard unavailable"]);
  expect(attached).toHaveLength(1);
});
