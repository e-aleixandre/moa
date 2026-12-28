import { expect, test } from "bun:test";

test("a box over the keyboard has its size by the time it is marked, so it moves instead of jumping", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/useKeyboardBox.mount.js`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});
