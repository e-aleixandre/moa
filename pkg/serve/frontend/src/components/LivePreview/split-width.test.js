import { expect, test } from "bun:test";
import { canSplit, clampSplit, defaultSplit, loadSplit, saveSplit, SPLIT_MIN } from "./split-width.js";

test("the panel never gets narrower than its minimum, nor squeezes the chat out", () => {
  expect(clampSplit(100, 1400)).toBe(SPLIT_MIN);
  expect(clampSplit(5000, 1400)).toBe(1400 - 320);
  expect(clampSplit(600, 1400)).toBe(600);
  expect(clampSplit(NaN, 1400)).toBe(SPLIT_MIN);
});

test("a tiny room still yields a usable panel", () => {
  expect(clampSplit(500, 500)).toBe(SPLIT_MIN);
});

test("the default is half the room within a comfortable range", () => {
  expect(defaultSplit(1000)).toBe(500);
  expect(defaultSplit(2400)).toBe(760);
  expect(defaultSplit(700)).toBe(380);
});

test("the width is remembered per device and a bad value is ignored", () => {
  const data = {};
  const storage = { getItem: (k) => data[k] ?? null, setItem: (k, v) => { data[k] = v; } };
  expect(loadSplit(storage)).toBeNull();
  saveSplit(612.4, storage);
  expect(loadSplit(storage)).toBe(612);
  data["moa-preview-split"] = "abc";
  expect(loadSplit(storage)).toBeNull();
});

test("a narrow pane (a grid tile) never gets the split", () => {
  expect(canSplit(504)).toBe(false);
  expect(canSplit(679)).toBe(false);
  expect(canSplit(680)).toBe(true);
});
