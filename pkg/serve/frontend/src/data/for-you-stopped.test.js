import { expect, test } from "bun:test";
import { isStopped, isWorking } from "./for-you.js";

const q = { kind: "question", id: "q", session_id: "s", async: true };

test("an open question stops a session only when nobody is working on it", () => {
  expect(isStopped({ ...q, async: false, blocking: true }, {})).toBe(true);
  expect(isStopped(q, { s: { id: "s", state: "idle" } })).toBe(true);
  expect(isStopped(q, { s: { id: "s", state: "saved" } })).toBe(true);
  expect(isStopped(q, { s: { id: "s", state: "running" } })).toBe(false);
  expect(isStopped(q, { s: { id: "s", state: "idle", subagentCount: 1 } })).toBe(false);
  expect(isStopped(q, {})).toBe(false);
});

test("an owner whose sessions work is not stopped by its own question", () => {
  const owner = { id: "o", session_id: "s" };
  const sessions = { s: { id: "s", state: "idle" }, c: { id: "c", state: "running", ownerId: "o" } };
  expect(isStopped(q, sessions, owner)).toBe(false);
  expect(isStopped(q, { ...sessions, c: { ...sessions.c, state: "idle" } }, owner)).toBe(true);
  // A child's own question is about the child.
  expect(isStopped({ ...q, session_id: "k" }, { ...sessions, k: { id: "k", state: "idle", ownerId: "o" } }, owner)).toBe(true);
});

test("still working is said only of a session known to carry on", () => {
  expect(isWorking(q, { s: { id: "s", state: "running" } })).toBe(true);
  expect(isWorking(q, { s: { id: "s", state: "idle" } })).toBe(false);
  expect(isWorking(q, {})).toBe(false);
  expect(isWorking({ ...q, async: false, blocking: true }, { s: { id: "s", state: "running" } })).toBe(false);
});
