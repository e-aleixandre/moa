import { expect, test } from "bun:test";
import { EDITABLE, isTypingTarget, nextCursor } from "./triage.js";

test("j and k walk the rows and stop at the ends", () => {
  expect(nextCursor("j", -1, 3)).toBe(0);
  expect(nextCursor("j", 0, 3)).toBe(1);
  expect(nextCursor("j", 2, 3)).toBe(2);
  expect(nextCursor("k", -1, 3)).toBe(0);
  expect(nextCursor("k", 2, 3)).toBe(1);
  expect(nextCursor("k", 0, 3)).toBe(0);
  expect(nextCursor("j", -1, 0)).toBe(-1);
});

test("a field that has the focus keeps its keys", () => {
  const field = { closest: (sel) => (sel === EDITABLE ? field : null) };
  const plain = { closest: () => null };
  expect(isTypingTarget(field)).toBe(true);
  expect(isTypingTarget(plain)).toBe(false);
  expect(isTypingTarget(null)).toBe(false);
  for (const tag of ["input", "textarea", "select", "[contenteditable='true']", "[role='textbox']"]) expect(EDITABLE).toContain(tag);
});
