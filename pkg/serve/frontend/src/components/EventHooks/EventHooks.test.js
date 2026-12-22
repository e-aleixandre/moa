import { expect, test } from "bun:test";

// Other suites mock hooks globally; exercise the real ones in a clean runtime.
test("add, copy, edit, fix, renew and delete a hook", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/EventHooks.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
}, 20000);
