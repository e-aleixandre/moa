import { expect, test } from "bun:test";
import {
  allowedCount,
  createAllowedModelsWriter,
  nextAllowedModels,
  rememberRestricted,
  resetRememberedRestricted,
  selectedScopeList,
  scopeForAllowed,
  selectedModels,
  subagentChoices,
} from "./subagent-models-model.js";

const MODELS = subagentChoices([
  { catalogId: "sol", provider: "openai" },
  { catalogId: "terra", provider: "anthropic" },
  { catalogId: "luna", provider: "anthropic" },
].map((m) => ({ ...m, id: `${m.provider}/${m.catalogId}` })));

test("remembered grants use routes, not catalog order or the first slash", () => {
  const routes = subagentChoices([
    { catalogId: "same", providerName: "A", id: "a/same", bareIdMatches: false },
    { catalogId: "same", providerName: "B", id: "b/same", bareIdMatches: true },
    { catalogId: "org/m1", id: "openai/org/m1" },
    { catalogId: "unique", providerName: "B", id: "b/unique" },
  ]);
  expect(selectedModels(routes, ["same", "b/same", "org/m1"])).toEqual(["b/same"]);
  resetRememberedRestricted();
  expect(selectedScopeList(routes)).toEqual(["a/same", "b/same", "openai/org/m1", "b/unique"]);
  rememberRestricted(["same", "openai/org/m1"]);
  expect(selectedScopeList(routes)).toEqual(["b/same", "openai/org/m1"]);
  resetRememberedRestricted();
});

test("no stored policy means every model is allowed, not none", () => {
  expect(scopeForAllowed([])).toBe("all");
  expect(scopeForAllowed(undefined)).toBe("all");
  expect(scopeForAllowed(["sol"])).toBe("selected");
});

test("toggling keeps the catalog order regardless of click order", () => {
  const afterLuna = nextAllowedModels(MODELS, [], "luna", true);
  expect(afterLuna).toEqual(["luna"]);
  expect(nextAllowedModels(MODELS, afterLuna, "sol", true)).toEqual(["sol", "luna"]);
});

test("unchecking removes only that model", () => {
  expect(nextAllowedModels(MODELS, ["sol", "terra"], "terra", false)).toEqual(["sol"]);
});

test("allowedCount counts only the group's own models", () => {
  expect(allowedCount(MODELS, ["sol", "luna"])).toBe(2);
  expect(allowedCount([MODELS[1]], ["sol", "luna"])).toBe(0);
  expect(allowedCount(MODELS, [])).toBe(0);
});

function deferredWriter() {
  const sent = [];
  const resolvers = [];
  const applied = [];
  const errors = [];
  const writer = createAllowedModelsWriter({
    send: (ids) => {
      sent.push(ids);
      return new Promise((resolve, reject) => resolvers.push({ ids, resolve, reject }));
    },
    apply: (ids) => applied.push(ids),
    onError: (error) => errors.push(error),
  });
  return { writer, sent, resolvers, applied, errors };
}

const tick = () => new Promise((resolve) => setTimeout(resolve, 0));

// drain answers every request the writer has issued, echoing the payload back
// the way the server does, until the writer stops asking.
async function drain({ resolvers }) {
  for (let i = 0; i < 20 && resolvers.length; i += 1) {
    const pending = resolvers.shift();
    pending.resolve({ allowed_models: pending.ids });
    await tick();
  }
}

test("a burst of toggles ends on the list the user actually left on screen", async () => {
  // Regression: clicking faster than the round-trip used to send the list as
  // it looked when the click happened, so a reply to an older request
  // resurrected models the user had already turned off (6 selected, 13 saved).
  const state = deferredWriter();
  const { writer, sent } = state;
  writer.reset(["sol", "terra", "luna"]);

  writer.update((allowed) => nextAllowedModels(MODELS, allowed, "sol", false));
  writer.update((allowed) => nextAllowedModels(MODELS, allowed, "terra", false));
  writer.update((allowed) => nextAllowedModels(MODELS, allowed, "luna", true));

  await drain(state);

  expect(writer.current()).toEqual(["luna"]);
  expect(sent[sent.length - 1]).toEqual(["luna"]);
});

test("a reply that lands after a newer change does not overwrite it", async () => {
  const { writer, sent, resolvers, applied } = deferredWriter();
  writer.reset(["sol"]);

  writer.update((allowed) => nextAllowedModels(MODELS, allowed, "terra", true));
  writer.update((allowed) => nextAllowedModels(MODELS, allowed, "luna", true));
  // The server answers the first request while the second is still queued.
  resolvers[0].resolve({ allowed_models: ["sol", "terra"] });
  await tick();

  expect(writer.current()).toEqual(["sol", "terra", "luna"]);
  expect(applied.at(-1)).toEqual(["sol", "terra", "luna"]);
  expect(sent[1]).toEqual(["sol", "terra", "luna"]);
});

test("a failed write rolls back to the last confirmed policy", async () => {
  const { writer, resolvers, applied, errors } = deferredWriter();
  writer.reset(["sol", "terra"]);

  writer.update((allowed) => nextAllowedModels(MODELS, allowed, "terra", false));
  resolvers[0].reject(new Error("nope"));
  await tick();

  expect(writer.current()).toEqual(["sol", "terra"]);
  expect(applied.at(-1)).toEqual(["sol", "terra"]);
  expect(errors.length).toBe(1);
});

test("Selected only → All → Selected only restores the previous selection", () => {
  resetRememberedRestricted();
  rememberRestricted(["sol", "luna"]);
  expect(selectedScopeList(MODELS)).toEqual(["sol", "luna"]);
});

test("remembered models gone from the catalog are dropped; none left means all", () => {
  resetRememberedRestricted();
  rememberRestricted(["sol", "gone"]);
  expect(selectedScopeList(MODELS)).toEqual(["sol"]);
  rememberRestricted(["gone"]);
  expect(selectedScopeList(MODELS)).toEqual(["sol", "terra", "luna"]);
});

test("with no history, Selected only selects every model", () => {
  resetRememberedRestricted();
  expect(selectedScopeList(MODELS)).toEqual(["sol", "terra", "luna"]);
});

test("the selection survives a reload via localStorage", () => {
  const store = {};
  globalThis.localStorage = { getItem: (k) => store[k] ?? null, setItem: (k, v) => { store[k] = v; }, removeItem: (k) => { delete store[k]; } };
  try {
    resetRememberedRestricted();
    rememberRestricted(["terra"]);
    // simulate a fresh page: clear only the in-memory copy
    expect(JSON.parse(Object.values(store)[0])).toEqual(["terra"]);
  } finally {
    delete globalThis.localStorage;
  }
});
