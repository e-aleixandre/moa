import { expect, test } from "bun:test";
import { thinkingPositionFor } from "../../data/selectors.js";
import { thinkingButtonsFor } from "./ModelSelector.jsx";

const ASTRA = {
  id: "openai/gpt-6-astra",
  catalogId: "gpt-6-astra",
  name: "GPT-6 Astra",
  provider: "openai",
  reasoningEfforts: ["low", "medium", "high", "xhigh", "max"],
};

const TERRA = {
  id: "openai/gpt-5.6-terra",
  catalogId: "gpt-5.6-terra",
  name: "GPT-5.6 Terra",
  provider: "openai",
};

function selectedOption(thinking, spec, provider) {
  const value = thinkingPositionFor(thinking, spec, provider);
  return thinkingButtonsFor(spec, provider).find((option) => option.value === value);
}

test("Astra low is the zero thinking position in the picker", () => {
  // The bug this replaces: painting the effort word "low" as one filled bar,
  // which is Terra's picture and Astra's zero. The picker must select the
  // first position (bars === 0) whose label is the backend's "low".
  const option = selectedOption("low", ASTRA, "openai");
  expect(option).toMatchObject({ value: "off", label: "Low", bars: 0 });
});

test("an ordinary model keeps its own level in the picker", () => {
  const option = selectedOption("medium", TERRA, "openai");
  expect(option).toMatchObject({ value: "medium", label: "Medium", bars: 2 });
});

import { deriveModelSpecs, matchSelectedModel } from "../../data/selectors.js";
import { families, matchesSearch, preferred, remember, route, version } from "./families.js";

const neon = deriveModelSpecs([
  { id: "agy.gemini-4-neon", name: "Gemini 4 Neon (Antigravity)", provider: "antigravity", max_input: 1000000 },
  { id: "oc.google.gemini-4-neon", name: "Google AI Ultra plan · Gemini 4 Neon (OpenCode)", provider: "opencode" },
  { id: "agy.orch", name: "Orchestrator (Neon) (Antigravity)", provider: "antigravity" },
]);

test("Neon has two routes for one release; its orchestrator stays separate", () => {
  const groups = families(neon);
  expect(groups.map((g) => g.name)).toEqual(["Neon", "Neon · Orch"]);
  expect(groups[0].releases).toHaveLength(1);
  expect(groups[0].releases[0].map(route)).toEqual(["Antigravity", "AI Ultra"]);
});

test("matching the session respects provider and exact ID even with identical display names", () => {
  const specs = deriveModelSpecs([
    { id: "claude-opus-5", name: "Claude Opus 5", provider: "anthropic" },
    { id: "agy.claude-opus-5", name: "Claude Opus 5", provider: "antigravity" },
  ]);
  expect(matchSelectedModel(specs, "Claude Opus 5", "antigravity")).toBe(specs[1].id);
  expect(matchSelectedModel(specs, "agy.claude-opus-5")).toBe(specs[1].id);
  expect(matchSelectedModel(specs, "Claude Opus 5", "missing")).toBeUndefined();
});

test("search combines alias, route, provider, technical ID and version irrespective of punctuation", () => {
  expect(neon.filter((m) => matchesSearch(m, "NEON ai ultra"))).toEqual([neon[1]]);
  expect(neon.filter((m) => matchesSearch(m, "agy-gemini4"))).toEqual([neon[0]]);
  expect(matchesSearch({ ...ASTRA, alias: "star" }, "star openai 6")).toBe(true);
  expect(matchesSearch(ASTRA, "star openai 6")).toBe(false);
});

test("release sort is numeric; the last exact route is remembered per family, never overriding current or blocked", () => {
  const sol = deriveModelSpecs(
    ["6.9", "6.10", "6.3"].map((v) => ({ id: `gpt-${v}-sol`, name: `GPT-${v} Sol`, provider: "openai" })),
  );
  const [family, twins] = families([...sol, ...neon]);
  expect(family.releases.map(([m]) => version(m))).toEqual(["GPT-6.10", "GPT-6.9", "GPT-6.3"]);
  const prev = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  const memory = new Map();
  Object.defineProperty(globalThis, "localStorage", {
    configurable: true,
    value: { setItem: (k, v) => memory.set(k, v), getItem: (k) => memory.get(k) },
  });
  try {
    remember(neon[1]);
    remember(sol[2]);
    expect(preferred(family, null, () => false)).toBe(sol[2]);
    expect(preferred(twins, null, () => false)).toBe(neon[1]);
    expect(preferred(twins, neon[0].id, () => false)).toBe(neon[0]);
    expect(preferred(family, null, (m) => m === sol[2])).toBe(sol[1]);
    expect(preferred(families([sol[0]])[0], null, () => false)).toBe(sol[0]);
  } finally {
    if (prev) Object.defineProperty(globalThis, "localStorage", prev);
    else delete globalThis.localStorage;
  }
});

const custom = deriveModelSpecs([
  { id: "deepseek-v4", name: "DeepSeek V4", provider: "deepseek", provider_name: "DeepSeek", thinking: ["off", "high", "bogus"] },
  { id: "claude-opus-5", name: "Claude Opus 5", provider: "anthropic" },
]);

test("a custom provider shows its display name and stays selectable beside known families", () => {
  const [ds, opus] = custom;
  expect(route(ds)).toBe("DeepSeek");
  expect(route(opus)).toBe("Anthropic");
  expect(matchesSearch(ds, "deepseek")).toBe(true);
  expect(families(custom).map((g) => g.name)).toEqual(["DeepSeek V4", "Opus"]);
});

test("a custom provider without provider_name falls back to its id", () => {
  const [spec] = deriveModelSpecs([{ id: "m", name: "M", provider: "acme" }]);
  expect(route(spec)).toBe("acme");
});

test("a custom model's thinking list is respected, off included, unknown words dropped", () => {
  const [ds] = custom;
  expect(thinkingButtonsFor(ds, "deepseek").map((o) => o.value)).toEqual(["off", "high"]);
  expect(thinkingPositionFor("medium", ds, "deepseek")).toBe("high");
  const [plain] = deriveModelSpecs([{ id: "m", name: "M", provider: "acme" }]);
  expect(thinkingButtonsFor(plain, "acme")).toHaveLength(5);
});

test("no_thinking (or an empty thinking list) offers no thinking levels", () => {
  const [a, b] = deriveModelSpecs([
    { id: "a", name: "A", provider: "acme", no_thinking: true, reasoning_efforts: [] },
    { id: "b", name: "B", provider: "acme", thinking: [] },
  ]);
  expect(thinkingButtonsFor(a, "acme")).toEqual([]);
  expect(thinkingButtonsFor(b, "acme")).toEqual([]);
});
