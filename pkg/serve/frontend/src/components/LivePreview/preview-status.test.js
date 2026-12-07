import { test, expect } from "bun:test";
import { INITIAL_PROBE, MISSES_TO_DOWN, previewStatus, recordProbe, shouldPoll, STATUS_WORD } from "./preview-status.js";

const miss = { target_reachable: false };
const hit = { target_reachable: true };

test("one failed probe is still Live; two in a row is Not answering", () => {
  let probe = recordProbe(INITIAL_PROBE, miss);
  expect(previewStatus({ loading: false, probe })).toBe("live");
  probe = recordProbe(probe, miss);
  expect(probe.misses).toBe(MISSES_TO_DOWN);
  expect(previewStatus({ loading: false, probe })).toBe("down");
});

test("a single reachable answer brings it back to Live", () => {
  let probe = recordProbe(recordProbe(INITIAL_PROBE, miss), miss);
  probe = recordProbe(probe, hit);
  expect(previewStatus({ loading: false, probe })).toBe("live");
  // The streak is consecutive: a success in between restarts the count.
  probe = recordProbe(recordProbe(probe, miss), hit);
  expect(probe.misses).toBe(0);
});

test("answers without target_reachable are not evidence", () => {
  const down = { misses: 2 };
  expect(recordProbe(down, { enabled: true })).toBe(down);
  expect(recordProbe(INITIAL_PROBE, undefined)).toBe(INITIAL_PROBE);
});

test("loading is Connecting even over a stale failure streak", () => {
  expect(previewStatus({ loading: true, probe: { misses: 5 } })).toBe("connecting");
  expect(STATUS_WORD.down).toBe("Not answering");
});

test("polls only while the preview is open, loaded and the page is visible", () => {
  expect(shouldPoll({ open: true, hasApp: true, visible: true })).toBe(true);
  expect(shouldPoll({ open: false, hasApp: true, visible: true })).toBe(false);
  expect(shouldPoll({ open: true, hasApp: true, visible: false })).toBe(false);
  expect(shouldPoll({ open: true, hasApp: false, visible: true })).toBe(false);
});
