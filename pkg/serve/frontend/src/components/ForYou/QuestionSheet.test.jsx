import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

// Other suites mock hooks globally; exercise the real ones in a clean runtime.
test("a question opens over its conversation and every way out is back in it", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/QuestionSheet.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});

test("one design: only a question that blocks the conversation, or is on a call, keeps the card", () => {
  const read = (rel) => readFileSync(new URL(rel, import.meta.url), "utf8");
  for (const src of ["./ForYou.jsx", "../../layout/LiveBar/LiveBar.jsx", "../../layout/LiveBar/PinRows.jsx"]) expect(read(src)).not.toContain("AskUserPrompt");
  expect(read("../../app.jsx").match(/<QuestionSheet \/>/g)).toHaveLength(2);
});

test("on the keyboard and at rest, the sheet's foot clears both forms", () => {
  const css = readFileSync(new URL("../DecisionCase/DecisionCase.css", import.meta.url), "utf8");
  expect(css).toContain(".sheet-overlay[data-keyboard]:has(.dc-ask-sheet, .dc-sheet) { top: var(--kb-top); bottom: auto; height: var(--kb-height); }");
  expect(css).toContain(":is(.dc-surface, .sheet-overlay)[data-keyboard] .dc-foot-in { padding-bottom: 8px; }");
  expect(css).toContain(".dc.is-phone .dc-foot-in { padding-bottom: calc(12px + var(--shell-bottom)); }");
});
