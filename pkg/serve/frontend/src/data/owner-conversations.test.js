import { test, expect } from "bun:test";
import { projectStream } from "./stream-model.js";
import { ownerByRef, threadItems, threadRowStatus, threadStatus } from "./owner-conversations.js";

const user = (text, extra = {}) => ({ role: "user", content: [{ type: "text", text }], ...extra });
const assistant = (text) => ({ role: "assistant", content: [{ type: "text", text }] });
const tool = (id, name, args, status = "done", result = "ok") => ({ _type: "tool_start", tool_call_id: id, tool_name: name, args, status, result });

test("an owner's writes to other owners close its turn with one Wrote to event, not tool rows", () => {
  const blocks = projectStream({ messages: [
    user("ask Infra and moa"),
    tool("c1", "converse", { to: "Infra", text: "memory?" }, "done", "Sent to Infra (turn 1 of 12)."),
    tool("c2", "converse", { to: "moa", text: "context window?" }, "done", "Sent to moa (turn 1 of 12)."),
    tool("c3", "converse", { to: "infra", text: "again" }, "done", "Sent to Infra (turn 2 of 12)."),
    assistant("Asked both."),
  ] });
  const kinds = blocks.map((b) => b.kind);
  expect(kinds).toEqual(["waypoint", "document", "owner_note"]);
  // A turn that only wrote to owners leaves no empty document behind.
  const only = projectStream({ messages: [user("ask"), tool("c9", "converse", { to: "Infra", text: "x" })] });
  expect(only.map((b) => b.kind)).toEqual(["waypoint", "owner_note"]);
  const note = blocks[2];
  expect(note.direction).toBe("out");
  expect(note.owners.map((o) => o.ref)).toEqual(["Infra", "moa"]);
  expect(blocks[1].blocks.some((b) => b.type === "ledger")).toBe(false);
  expect(blocks[1].ownerWrites).toBeUndefined();
});

test("a message kept on a stopped thread is not shown as written", () => {
  const blocks = projectStream({ messages: [
    user("ask"),
    tool("c1", "converse", { to: "Infra", text: "x" }, "done", "Not delivered: the user stopped your conversation with Infra."),
  ] });
  expect(blocks.some((b) => b.kind === "owner_note")).toBe(false);
});

test("a refused write keeps its tool row so the failure shows", () => {
  const blocks = projectStream({ messages: [
    user("ask Web"),
    tool("c1", "converse", { to: "Web", text: "hi" }, "error", "You may not write to Web"),
  ] });
  expect(blocks.some((b) => b.kind === "owner_note")).toBe(false);
  expect(blocks[1].blocks[0].type).toBe("ledger");
});

test("a message from another owner is a Message from event, never the user's waypoint", () => {
  const blocks = projectStream({ messages: [
    user("The owner \"Infra\" wrote to you", { custom: { source: "event", source_name: "tasks", kind: "owner_message", owner_id: "own_infra", owner_name: "Infra", thread_id: 3 }, timestamp: 100 }),
    assistant("ok"),
  ] });
  expect(blocks[0]).toMatchObject({ kind: "owner_note", direction: "in", owners: [{ id: "own_infra", name: "Infra" }], time: 100 });
  expect(blocks.some((b) => b.kind === "waypoint" || b.kind === "event")).toBe(false);
});

test("the live bar says what is happening and offers the one action", () => {
  expect(threadStatus({ state: "open", live: true, burst: 7, limit: 12 })).toEqual({ tone: "live", text: "Talking now · turn 7 of 12", action: "stop" });
  expect(threadStatus({ state: "paused_limit", burst: 12, limit: 12 }).action).toBe("continue");
  expect(threadStatus({ state: "stopped", state_at: Date.now() }).text).toBe("Stopped by you");
  expect(threadStatus({ state: "open", live: false })).toBeNull();
  expect(threadStatus({ state: "open", live: false, held: 2 })).toMatchObject({ text: "2 messages not delivered", action: "continue" });
  expect(threadRowStatus({ state: "open", live: true, burst: 3, limit: 12 })).toEqual({ text: "Live · turn 3/12", tone: "live" });
  expect(threadRowStatus({ state: "paused_limit", limit: 12 }).text).toBe("Paused · 12/12");
});

test("turns group by speaker and a linked task shows once, after the message that names it", () => {
  const items = threadItems([
    { id: 1, from_owner_id: "a", body: "x" },
    { id: 2, from_owner_id: "a", body: "y", task_id: 9 },
    { id: 3, from_owner_id: "a", body: "z", task_id: 9 },
    { id: 4, from_owner_id: "b", body: "w" },
  ], { 9: { id: 9, title: "Raise memory", status: "done" } });
  expect(items.map((i) => (i.type === "task" ? "task" : `${i.message.id}${i.first ? "*" : ""}`))).toEqual(["1*", "2", "task", "3*", "4*"]);
});

test("a tool call names an owner by id or by name, case-insensitive", () => {
  const owners = [{ id: "own_infra", name: "Infra" }];
  expect(ownerByRef(owners, "infra")).toBe(owners[0]);
  expect(ownerByRef(owners, "own_infra")).toBe(owners[0]);
  expect(ownerByRef(owners, "web")).toBeNull();
});
