import { expect, test } from "bun:test";

test("an offer ends without its bar, and the focus is never left nowhere", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/NextQuestion.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});
