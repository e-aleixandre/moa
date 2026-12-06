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

test("extractSessionMilestones extracts waypoints, compactions, and errors with stream anchor ids", () => {
  const session = {
    id: "s-ms",
    messages: [
      { msg_id: "u1", role: "user", content: [{ type: "text", text: "Implement the owner sheet redesign" }], timestamp: Math.floor(Date.UTC(2026, 11, 6, 21, 10) / 1000) },
      { msg_id: "a1", role: "assistant", content: [{ type: "text", text: "Done implementing." }] },
      { _type: "compaction", text: "Compacted 80% to 35%" },
      { msg_id: "u2", role: "user", content: [{ type: "text", text: "Run verification checks" }], timestamp: Math.floor(Date.UTC(2026, 11, 6, 21, 20) / 1000) },
    ],
  };
  const ms = extractSessionMilestones(session);
  expect(ms.length).toBeGreaterThanOrEqual(2);
  expect(ms.some((m) => m.kind === "user" && m.text.includes("owner sheet redesign"))).toBe(true);
  expect(ms.some((m) => m.kind === "user" && m.text.includes("verification checks"))).toBe(true);
  for (const m of ms) expect(typeof m.id).toBe("string");

  expect(filterMilestones(ms, "verification")).toHaveLength(1);
  expect(filterMilestones(ms, "nope")).toHaveLength(0);
});
