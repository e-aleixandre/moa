import { expect, test } from "bun:test";

test("each permission is its own card, and one answer is one permission", () => {
  // Preact's private hook state must not share a process with CommandPalette's
  // mock-runtime tests.
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/PermissionPrompt.mount.jsx`]);
  expect(new TextDecoder().decode(result.stderr)).toBe("");
  expect(result.exitCode).toBe(0);
});
