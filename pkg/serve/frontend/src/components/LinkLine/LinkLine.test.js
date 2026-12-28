import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

test("the connection takes the bar's sentence, counters stand still, and an unsent message says what to do", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/LinkLine.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});

test("everything that moves to say a tool runs stands still without a connection", () => {
  const still = readFileSync(`${import.meta.dir}/LinkLine.css`, "utf8");
  for (const mark of [".zl-lg-mark.is-live::before", ".zl-lg-mark.is-live::after", ".zl-lg-row.is-live::after", ".zl-lg-cursor::after", ".dlg-ibar i", ".state-dot.running", ".wk-dot.is-running"]) {
    expect(still).toContain(`:root[data-link-gone] ${mark}`);
  }
});
