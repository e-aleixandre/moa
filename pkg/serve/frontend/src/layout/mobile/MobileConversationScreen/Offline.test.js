import { expect, test } from "bun:test";

// Other suites mock hooks globally; exercise the real ones in a clean runtime.
test("running work opens with and without a connection, and Edit moves a whole message or nothing", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/Offline.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});
