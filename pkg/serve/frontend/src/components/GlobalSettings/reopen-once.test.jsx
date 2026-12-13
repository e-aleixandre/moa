import { test, expect, mock, afterEach } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";

// Real render with real preact/hooks (reloaded from the package file so an
// earlier test's mock.module('preact/hooks') cannot stub out useEffect).
const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const { store, setState } = await import("../../data/store.js");
const { MODEL_CATALOG_IDLE } = await import("../../data/model-catalog.js");
const { GlobalSettings } = await import("./GlobalSettings.jsx?real-hooks");

const origFetch = globalThis.fetch;

afterEach(() => {
  globalThis.fetch = origFetch;
});

test("reopening GlobalSettings does not re-fetch one-shot settings or drop a queued subagent toggle", async () => {
  const uninstall = installMiniDom();
  const savedCatalog = store.get().modelCatalog;
  setState({ modelCatalog: MODEL_CATALOG_IDLE });
  const raf = globalThis.requestAnimationFrame;
  const caf = globalThis.cancelAnimationFrame;
  globalThis.requestAnimationFrame ??= (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame ??= (id) => clearTimeout(id);

  const gets = [];
  const patches = [];
  const patchResolvers = [];
  const subagentGetResolvers = [];

  globalThis.fetch = (url, init = {}) => {
    const method = (init.method || "GET").toUpperCase();
    const path = String(url);
    if (method === "GET") {
      gets.push(path);
      if (path === "/api/models") {
        return Promise.resolve(new Response(JSON.stringify([
          { id: "a", name: "Alpha", provider: "openai" },
          { id: "b", name: "Beta", provider: "openai" },
          { id: "c", name: "Gamma", provider: "openai" },
        ]), { status: 200 }));
      }
      if (path === "/api/subagent-models") {
        if (gets.filter((u) => u === "/api/subagent-models").length === 1) {
          return Promise.resolve(new Response(JSON.stringify({ allowed_models: ["a"] }), { status: 200 }));
        }
        // Any second GET stays in flight so we can race two toggles against it.
        return new Promise((resolve) => {
          subagentGetResolvers.push(() =>
            resolve(new Response(JSON.stringify({ allowed_models: ["a"] }), { status: 200 })),
          );
        });
      }
      if (path === "/api/dreaming-models") {
        return Promise.resolve(new Response(JSON.stringify({ reader: "", organizer: "", defaults: {}, reader_choices: [], organizer_choices: [] }), { status: 200 }));
      }
      return Promise.resolve(new Response("{}", { status: 200 }));
    }
    if (method === "PATCH" && path === "/api/subagent-models") {
      const body = JSON.parse(init.body);
      patches.push(body.allowed_models);
      return new Promise((resolve) => {
        patchResolvers.push(() => resolve(new Response(JSON.stringify({ allowed_models: body.allowed_models }), { status: 200 })));
      });
    }
    return Promise.resolve(new Response("{}", { status: 200 }));
  };

  try {
    const root = globalThis.document.createElement("div");
    globalThis.document.body.appendChild(root);

    // 1. Mounted closed: 0 fetches.
    render(h(GlobalSettings, { open: false, inline: true, initialPage: "subagent-models", onClose: () => {} }), root);
    await new Promise((r) => setTimeout(r, 20));
    expect(gets).toEqual([]);

    // 2. First open: fetches each one-shot setting once.
    render(h(GlobalSettings, { open: true, inline: true, initialPage: "subagent-models", onClose: () => {} }), root);
    await new Promise((r) => setTimeout(r, 30));
    const count = (p) => gets.filter((u) => u === p).length;
    expect(count("/api/compact-at")).toBe(1);
    expect(count("/api/compact-strategy")).toBe(1);
    expect(count("/api/compact-model")).toBe(1);
    expect(count("/api/subagent-models")).toBe(1);
    expect(count("/api/dreaming-models")).toBe(1);

    // 3. Close (flush effects) and reopen on subagent-models.
    render(h(GlobalSettings, { open: false, inline: true, initialPage: "subagent-models", onClose: () => {} }), root);
    await new Promise((r) => setTimeout(r, 20));
    render(h(GlobalSettings, { open: true, inline: true, initialPage: "subagent-models", onClose: () => {} }), root);
    await new Promise((r) => setTimeout(r, 20));

    // Expand the OpenAI provider group while any stray GET is still in flight.
    const provBtn = root.all((n) => n.localName === "button" && n.getAttribute("aria-expanded") === "false")[0];
    expect(provBtn).toBeTruthy();
    provBtn.dispatch("click");
    await new Promise((r) => setTimeout(r, 20));

    // Toggle Beta and Gamma in quick succession while any stray GET would be in flight.
    const switches = root.all((n) => n.localName === "button" && n.getAttribute("role") === "switch");
    const beta = switches.find((b) => (b.getAttribute("aria-label") || "").includes("Beta"));
    const gamma = switches.find((b) => (b.getAttribute("aria-label") || "").includes("Gamma"));
    expect(beta).toBeTruthy();
    expect(gamma).toBeTruthy();

    beta.dispatch("click");
    gamma.dispatch("click");

    // If a stray GET was fired on reopen, resolve it before the first PATCH settles.
    while (subagentGetResolvers.length) subagentGetResolvers.shift()();
    await new Promise((r) => setTimeout(r, 20));
    while (patchResolvers.length) {
      patchResolvers.shift()();
      await new Promise((r) => setTimeout(r, 20));
    }

    // Both toggles must reach the server and no one-shot setting may be refetched on reopen.
    expect(patches).toEqual([["a", "b"], ["a", "b", "c"]]);
    expect(count("/api/subagent-models")).toBe(1);
    expect(count("/api/compact-at")).toBe(1);
    expect(count("/api/compact-strategy")).toBe(1);
    expect(count("/api/compact-model")).toBe(1);
    expect(count("/api/dreaming-models")).toBe(1);
    render(null, root);
  } finally {
    setState({ modelCatalog: savedCatalog });
    globalThis.requestAnimationFrame = raf;
    globalThis.cancelAnimationFrame = caf;
    uninstall();
  }
});

test("subagent switches keep bare Sol on OpenAI and PATCH independent OpenRouter routes", async () => {
  const uninstall = installMiniDom();
  const savedCatalog = store.get().modelCatalog;
  setState({ modelCatalog: MODEL_CATALOG_IDLE });
  const root = document.createElement("div");
  const patches = [];
  const sol = "gpt-6.2-sol";
  const mirror = `openrouter/${sol}`;
  const native = `openai/${sol}`;
  const nested = "openrouter/org/m1";
  const models = [
    { id: sol, provider: "openrouter", provider_name: "OpenRouter", name: "Mirror", bare_id_matches: false },
    { id: "org/m1", provider: "openrouter", provider_name: "OpenRouter", name: "Nested", bare_id_matches: false },
    { id: sol, provider: "openai", name: "Sol", bare_id_matches: true },
  ];
  globalThis.fetch = async (url, init = {}) => {
    if (url === "/api/models") return Response.json(models);
    if (url !== "/api/subagent-models") return Response.json({});
    if (init.method === "PATCH") {
      const body = JSON.parse(init.body);
      patches.push(body.allowed_models);
      return Response.json(body);
    }
    return Response.json({ allowed_models: [sol] });
  };
  const tick = () => new Promise((resolve) => setTimeout(resolve, 0));
  const switches = () => root.all((n) => n.getAttribute("role") === "switch");
  try {
    render(h(GlobalSettings, { open: true, inline: true, initialPage: "subagent-models", onClose: () => {} }), root);
    for (let i = 0; i < 100 && !root.byClass("zl-set-prov-row").length; i++) {
      await new Promise((resolve) => setTimeout(resolve, 5));
    }
    const [router, openai] = root.byClass("zl-set-prov-row");
    expect(router.textContent).toContain("0/2");
    expect(openai.textContent).toContain("1/1");
    router.dispatch("click");
    await tick();
    expect(switches()[0].getAttribute("aria-checked")).toBe("false");
    switches()[1].dispatch("click");
    await tick();
    expect(patches.at(-1)).toEqual([nested, native]);
    const filter = root.all((n) => n.getAttribute("type") === "search")[0];
    filter.value = "openrouter";
    filter.dispatch("input");
    await tick();
    expect(switches().map((n) => n.getAttribute("aria-checked"))).toEqual(["false", "true"]);
    switches()[0].dispatch("click");
    await tick();
    expect(patches.at(-1)).toEqual([mirror, nested, native]);
    switches()[0].dispatch("click");
    await tick();
    expect(patches.at(-1)).toEqual([nested, native]);
  } finally {
    render(null, root);
    setState({ modelCatalog: savedCatalog });
    uninstall();
  }
});
