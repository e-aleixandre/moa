import { expect, test } from "bun:test";

// Other suites mock hooks globally; exercise the real ones in a clean runtime.
test("a request is only completed as it is on screen, and its note is never lost without a word", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/CompletionFlow.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});
