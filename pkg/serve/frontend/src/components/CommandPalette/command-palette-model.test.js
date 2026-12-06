import { test, expect } from "bun:test";
import {
  activePaletteSession,
  defaultModelSpec,
  extractSessionMilestones,
  filterMilestones,
  modelStepItems,
  ownerPaletteFacts,
  recentRank,
  stepBack,
} from "./command-palette-model.js";

const SPECS = [
  { id: "anthropic/opus", catalogId: "opus", codename: "Opus", name: "Claude Opus", provider: "anthropic", alias: "opus", accent: "mauve", sub: "4.8" },
  { id: "anthropic/haiku", catalogId: "haiku", codename: "Haiku", name: "Claude Haiku", provider: "anthropic", alias: "luna", accent: "overlay1", sub: "" },
  { id: "openai/sol", catalogId: "sol", codename: "Sol", name: "GPT Sol", provider: "openai", alias: "sol", accent: "yellow", sub: "" },
];

const labels = (items) => items.map((it) => (it.kind === "group" ? `# ${it.label}` : it.kind === "note" ? `! ${it.text}` : it.spec.id));

test("defaultModelSpec prefers the server default, else the first catalogued model", () => {
  expect(defaultModelSpec({ defaultModel: "openai/sol" }, SPECS)).toBe("openai/sol");
  expect(defaultModelSpec({}, SPECS)).toBe("anthropic/opus");
  expect(defaultModelSpec({}, [])).toBe("");
});

test("the model step opens on pinned models first, then one group per provider", () => {
  expect(labels(modelStepItems(SPECS, ["sol"], ""))).toEqual([
    "# Pinned",
    "openai/sol",
    "# anthropic",
    "anthropic/opus",
    "anthropic/haiku",
    "# openai",
    "openai/sol",
  ]);
});

test("with no pins the step is just the provider groups", () => {
  expect(labels(modelStepItems(SPECS, [], ""))[0]).toBe("# anthropic");
});

test("a query filters by codename, alias or provider into one flat results group", () => {
  expect(labels(modelStepItems(SPECS, [], "luna"))).toEqual(["# Results · 1", "anthropic/haiku"]);
  expect(labels(modelStepItems(SPECS, ["sol"], "openai"))).toEqual(["# Results · 1", "openai/sol"]);
  expect(labels(modelStepItems(SPECS, [], "opus"))).toEqual(["# Results · 1", "anthropic/opus"]);
});

test("no match leaves a non-selectable note, never an empty list", () => {
  const items = modelStepItems(SPECS, [], "zzz");
  expect(items).toHaveLength(1);
  expect(items[0].kind).toBe("note");
});

test("the model step always steps back into create, keeping the create it came from", () => {
  expect(stepBack("model", "search")).toBe("create");
  expect(stepBack("model", "create")).toBe("create");
});

test("create returns to search only when search is where the palette opened", () => {
  expect(stepBack("create", "search")).toBe("search");
  expect(stepBack("create", "create")).toBe("close");
});

test("back from the search step closes the palette", () => {
  expect(stepBack("search", "search")).toBe("close");
});

test("an owner's recency and closed state come from its conversation, not the roster", () => {
  const sessions = { s1: { updated: 5000, state: "idle" }, s2: { updated: 9, state: "saved" } };
  expect(ownerPaletteFacts({ session_id: "s1" }, sessions)).toMatchObject({ updated: 5000, saved: false });
  expect(ownerPaletteFacts({ session_id: "s2" }, sessions)).toMatchObject({ updated: 9, saved: true });
  // Not loaded at all: the roster's own session_state says closed.
  expect(ownerPaletteFacts({ session_id: "x", session_state: "saved" }, sessions)).toMatchObject({ updated: 0, saved: true });
});

test("recent ranks what waits for you above what runs above the rest", () => {
  expect(recentRank({ state: "permission" })).toBe(2);
  expect(recentRank({ state: "running" })).toBe(1);
  expect(recentRank({ state: "idle" })).toBe(0);
  expect(recentRank(undefined)).toBe(0);
});

test("stepBack returns from milestones and sessionModel to search", () => {
  expect(stepBack("milestones", "search")).toBe("search");
  expect(stepBack("sessionModel", "search")).toBe("search");
});

test("activePaletteSession resolves mobile activeSession and desktop focusedTile", () => {
  const s1 = { id: "s1", title: "One" };
  const s2 = { id: "s2", title: "Two" };
  const state = {
    sessions: { s1, s2 },
    activeSession: "s1",
    focusedTile: 2,
    tileTree: {
      type: "split",
      children: [
        { type: "tile", id: 1, sessionId: "s1" },
        { type: "tile", id: 2, sessionId: "s2" },
      ],
    },
  };
  expect(activePaletteSession(state, "mobile")).toBe(s1);
  expect(activePaletteSession(state, "conversation")).toBe(s2);
  expect(activePaletteSession(state, "grid", 1)).toBe(s1);
});

test("extractSessionMilestones handles tool_start (verify ok/err, bash err) without [object Object] and compaction_marker timestamps", () => {
  const ts = Math.floor(Date.UTC(2026, 11, 6, 21, 15) / 1000);
  const session = {
    id: "s-tools",
    messages: [
      { msg_id: "u1", role: "user", content: [{ type: "text", text: "Check build" }], timestamp: ts },
      {
        _type: "tool_start",
        tool_call_id: "tc-verify-ok",
        tool_name: "verify",
        args: { checks: ["test"] },
        status: "done",
        result: "all checks passed",
      },
      {
        _type: "tool_start",
        tool_call_id: "tc-bash-err",
        tool_name: "bash",
        args: { command: "go test ./pkg/serve/..." },
        status: "error",
        result: "FAIL pkg/serve",
      },
      { _type: "compaction_marker", _msg_id: "cm1", summary: "Compacted 80% to 35%", tokensBefore: 120000, timestamp: ts },
      { msg_id: "u2", role: "user", content: [{ type: "text", text: "Retry verify" }], timestamp: ts + 60 },
      {
        _type: "tool_start",
        tool_call_id: "tc-verify-err",
        tool_name: "verify",
        args: { checks: ["lint"] },
        status: "error",
        result: "lint failed",
      },
    ],
  };
  const ms = extractSessionMilestones(session);
  const verifyOk = ms.find((m) => m.kind === "verify" && m.label === "Verify");
  const bashErr = ms.find((m) => m.kind === "error" && m.label === "Error");
  const verifyErr = ms.find((m) => m.kind === "error" && m.label === "Verify");
  const compact = ms.find((m) => m.kind === "compact");

  expect(verifyOk).toBeTruthy();
  expect(verifyOk.text).not.toContain("[object Object]");
  expect(bashErr).toBeTruthy();
  expect(bashErr.text).not.toContain("[object Object]");
  expect(verifyErr).toBeTruthy();
  expect(compact).toBeTruthy();
  expect(compact.text).toContain("Compacted 80% to 35%");
  expect(compact.when).toMatch(/^\d{2}:\d{2}$/);
});
