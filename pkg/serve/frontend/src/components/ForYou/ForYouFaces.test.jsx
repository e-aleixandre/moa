import { expect, test } from "bun:test";
import { ownerRows, ownerState } from "../../data/owners-model.js";
import { joinItems } from "./ForYou.jsx";

const owner = (extra) => ({ id: "o", session_id: "own", name: "Norte", codebase_key: "norte", ...extra });
const own = { kind: "question", id: "q", session_id: "own", async: true };
const child = { ...own, session_id: "c" };
const sessions = { c: { id: "c", state: "idle", ownerId: "o", title: "Flota" } };
const face = (item, o) => ownerState(joinItems([item], sessions, [o])[0].owner);

test("an owner whose own conversation waits asks, even after a failed turn or before its list says so", () => {
  for (const state of ["idle", "error", "saved", "running"]) expect(face(own, owner({ session_state: state }))).toBe("asks");
});

test("a question of one of its sessions leaves the owner the face it has in the sidebar", () => {
  for (const o of [owner({ session_state: "idle" }), owner({ session_state: "saved" }), owner({ session_state: "running" }), owner({ session_state: "error", open_question_ids: ["x"] })]) {
    expect(face(child, o)).toBe(ownerState(ownerRows([o], sessions)[0]));
  }
});
