import { expect, test } from "bun:test";

// Composer vnode tests mock preact/hooks process-wide. Like MobileEmptyState,
// run the mounted interactions in a fresh runtime with real state and effects.
function interact(scenario) {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/RewindTimeline.mount.jsx`, scenario]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
}

test("All starts newest first, breaks ties by log order and marks only the true tip", () =>
  interact("order"));
test("accent-insensitive search combines with You and All; skills count but injected messages don't", () =>
  interact("search"));
test("Forked only shows real choices and resumes an earlier branch inclusively at its tip", () =>
  interact("fork"));
test("a raw count without edges never produces fictional continuations", () => interact("legacy"));
test("clicking my message edits; an assistant reply or owner message jumps inclusively", () =>
  interact("jump"));
test("editing a mid-turn message requires explicit confirmation, even at the tip", () => interact("steer"));
test("a long history stays paged, but the first message is immediately searchable", () => interact("long"));
test("All and Forked resume an unanswered original root without editing", () => interact("roots"));
test("Remote MCP is not attributed to the owner or offered for editing", () => interact("remote"));
