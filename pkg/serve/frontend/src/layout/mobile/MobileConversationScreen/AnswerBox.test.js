import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

// Other suites mock hooks globally; exercise the real ones in a clean runtime.
test("while a blocking question is answered in words the conversation stands on the keyboard, and only then", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/AnswerBox.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});

test("the composer is pushed under the keyboard, never hidden: it keeps its size, its draft and its place", () => {
  const css = readFileSync(new URL("./MobileConversationScreen.css", import.meta.url), "utf8");
  expect(css).toContain(".mconv[data-answering] { top: var(--kb-top); height: var(--kb-height); overflow: visible; }");
  expect(css).toContain(".mconv[data-answering] .zl-transcript-frame { height: 100%; }");
  expect(css).toMatch(/\.mconv\[data-answering\] \.zl-transcript-frame,\s*\.mconv\[data-answering\] \.mconv-blocking \{ flex: none; \}/);
  expect(css).not.toMatch(/\[data-answering\][^{]*(composer|blocking)[^{]*\{[^}]*(display|visibility)/);
});
