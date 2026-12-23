import { expect, test } from "bun:test";

// Other suites mock hooks globally; exercise the real ones in a clean runtime.
test("a sheet opened from another keeps the focus, and gives it back to what opened the first", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/Sheet.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});
