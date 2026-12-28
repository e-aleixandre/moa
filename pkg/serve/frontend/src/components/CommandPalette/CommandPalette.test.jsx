import { test, expect, mock } from "bun:test";
import { readFileSync } from "node:fs";

// The palette is exercised as a function component over a minimal hook
// runtime: real useState/useEffect/useMemo semantics (so a keystroke really
// re-renders and effects really run), no DOM. That is enough to assert the
// create → model → create flow, which is about steps and state, not pixels.
let hooks = [];
let cursor = 0;
let effects = [];
let dirty = false;

function areEqual(a, b) {
  return Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((v, i) => Object.is(v, b[i]));
}

function queueEffect(fn, deps) {
  const cell = hooks[cursor] || (hooks[cursor] = {});
  cursor++;
  if (deps && areEqual(cell.deps, deps)) return;
  cell.deps = deps;
  effects.push(() => {
    cell.cleanup?.();
    cell.cleanup = fn();
  });
}

// Spread the real hooks first. bun's mock.module replaces the module for the
// whole process and never restores it, so a factory listing only some hooks
// deletes the rest for every file loaded afterwards -- the
// "Export named 'useMemo' not found" that only appears when these files run
// together.
const realHooks = await import("preact/hooks");
mock.module("preact/hooks", () => ({
  ...realHooks,
  useState(initial) {
    const cell = hooks[cursor] || (hooks[cursor] = { value: typeof initial === "function" ? initial() : initial });
    const at = cursor++;
    return [cell.value, (next) => {
      const value = typeof next === "function" ? next(hooks[at].value) : next;
      if (Object.is(value, hooks[at].value)) return;
      hooks[at].value = value;
      dirty = true;
    }];
  },
  useEffect: queueEffect,
  useLayoutEffect: queueEffect,
  useRef(initial) {
    const cell = hooks[cursor] || (hooks[cursor] = { value: { current: initial } });
    cursor++;
    return cell.value;
  },
  useMemo(factory, deps) {
    const cell = hooks[cursor] || (hooks[cursor] = {});
    cursor++;
    if (!deps || !areEqual(cell.deps, deps)) {
      cell.deps = deps;
      cell.value = factory();
    }
    return cell.value;
  },
  useCallback(callback, deps) {
    const cell = hooks[cursor] || (hooks[cursor] = {});
    cursor++;
    if (!deps || !areEqual(cell.deps, deps)) {
      cell.deps = deps;
      cell.value = callback;
    }
    return cell.value;
  },
}));

// The server default is deliberately NOT the first catalogued model: the row
// must show what a create would really use, not whatever happens to head the
// catalogue.
const MODELS = [
  { id: "claude-haiku-4-5", name: "Claude Haiku 4.5", provider: "anthropic", alias: "luna" },
  { id: "claude-opus-4-8", name: "Claude Opus 4.8", provider: "anthropic", alias: "opus", max_input: 1000000 },
  { id: "gpt-5-sol", name: "GPT Sol", provider: "openai", alias: "sol" },
];

// This stub is global and permanent, so it has to survive every other module
// the run imports -- not just this file's needs. markdown.js registers a click
// listener at import time behind a `typeof document !== 'undefined'` guard,
// which a document without addEventListener passes and then crashes.
globalThis.document = { activeElement: null, addEventListener() {}, removeEventListener() {} };
globalThis.requestAnimationFrame = (fn) => { fn(); return 0; };
globalThis.fetch = (url) => {
  const body = url.startsWith("/api/capabilities")
    ? { homeDir: "/home/u", workspaceRoot: "/home/u/dev/moa", defaultModel: "anthropic/claude-opus-4-8" }
    : url.startsWith("/api/models") ? MODELS
      : url.startsWith("/api/model-preferences") ? { pinned_models: ["gpt-5-sol"] }
        : { entries: [], isDir: true };
  return Promise.resolve({ ok: true, status: 200, text: () => Promise.resolve(JSON.stringify(body)), json: () => Promise.resolve(body) });
};

const created = [];
const resumedIds = [];
let createError = null;
// Spread the real module first: mock.module replaces it process-wide and is
// never restored, so listing only two exports deletes the other thirty for
// every file that loads afterwards.
const realSessionActions = await import("../../data/session-actions.js");
mock.module("../../data/session-actions.js", () => ({
  ...realSessionActions,
  createSession: async (opts) => { if (createError) throw createError; created.push(opts); return Promise.resolve("s1"); },
  resumeSession: async (id) => { resumedIds.push(id); },
}));

const { CommandPalette } = await import("./CommandPalette.jsx");
const { OwnerAvatarFor } = await import("../Owners/OwnerAvatar.jsx");

// ── tiny renderer ──────────────────────────────────────────────────────────
let tree = null;
let props = null;

function renderOnce() {
  cursor = 0;
  tree = CommandPalette(props);
  const queued = effects;
  effects = [];
  for (const fn of queued) fn();
}

async function flush(times = 8) {
  for (let i = 0; i < times; i++) {
    dirty = false;
    renderOnce();
    for (let t = 0; t < 8; t++) await Promise.resolve();
    if (!dirty && !effects.length) break;
  }
}

async function mount(overrides = {}) {
  for (const cell of hooks) cell?.cleanup?.();
  hooks = [];
  effects = [];
  created.length = 0;
  props = { open: true, onClose: () => {}, context: "conversation", initialStep: "create", ...overrides };
  await flush();
}

function walk(node, out = []) {
  if (node == null || typeof node !== "object") return out;
  if (Array.isArray(node)) { for (const child of node) walk(child, out); return out; }
  out.push(node);
  walk(node.props?.children, out);
  return out;
}

function text(node) {
  if (node == null || typeof node === "boolean") return "";
  if (typeof node !== "object") return String(node);
  if (Array.isArray(node)) return node.map(text).join("");
  // Faces have no text and require a mounted DOM for their layout effects.
  if (node.type === OwnerAvatarFor) return "";
  // Rows render leaf components (Highlight) — invoke them to reach their copy.
  if (typeof node.type === "function") return text(node.type(node.props));
  return text(node.props?.children);
}

const nodes = () => walk(tree);
const byClass = (cls) => nodes().filter((n) => typeof n.props?.class === "string" && n.props.class.split(" ").includes(cls));
const rowTexts = () => byClass("row").concat(byClass("sel")).filter((n, i, a) => a.indexOf(n) === i).map(text);
const groups = () => byClass("pal-group").map(text);

// on() reads an event handler off a vnode whatever case it is in. preact/compat
// installs an options.vnode hook that LOWERCASES DOM event props -- `onInput`
// becomes `oninput` -- for every vnode created after it loads, process-wide. So
// these lookups passed or failed depending on whether another file in the same
// `bun test` run had pulled compat in (any module that reaches a Sheet does),
// which is a property of the file list rather than of the palette. Reading both
// spellings makes the assertion about the component again.
const on = (node, name) => node?.props?.[name] || node?.props?.[name.toLowerCase()];

async function press(key, init = {}) {
  const handler = on(nodes().find((n) => on(n, "onKeyDown")), "onKeyDown");
  handler({ key, preventDefault() {}, ...init });
  await flush();
}

async function type(value) {
  on(nodes().find((n) => n.props?.class === "pal-input"), "onInput")({ target: { value } });
  await flush();
}

async function click(node) {
  on(node, "onClick")({});
  await flush();
}

// First mount matters: capabilities are cached across palette openings.
test("cold Browse waits for home instead of ever requesting the filesystem root", async () => {
  const realFetch = globalThis.fetch;
  const paths = [];
  let release;
  const delayed = new Promise((resolve) => { release = resolve; });
  globalThis.fetch = async (url, opts) => {
    if (url === "/api/capabilities") await delayed;
    if (url.startsWith("/api/fs/complete?")) paths.push(new URL(url, "http://localhost").searchParams.get("path"));
    return realFetch(url, opts);
  };
  try {
    await mount({ context: "mobile" });
    await Bun.sleep(180);
    expect(paths).toEqual([]);
    release();
    await Bun.sleep(0);
    await flush();
    await Bun.sleep(180);
    await flush();
    expect(paths).toEqual(["/home/u/"]);
    expect(groups()).toContain("Browse · Home");
  } finally {
    release();
    globalThis.fetch = realFetch;
  }
});

test("create opens on the default model and creates with it in one keystroke", async () => {
  await mount();

  const row = byClass("model-row")[0];
  expect(text(row)).toContain("Opus");
  expect(text(row)).toContain("Change");

  await click(byClass("btn-create")[0]);
  expect(created).toEqual([{ cwd: "/home/u/dev/moa", model: "anthropic/claude-opus-4-8" }]);
});

test("Change opens the model step inside the palette — pinned first, then providers", async () => {
  await mount();
  await click(byClass("model-change")[0]);

  expect(groups()).toEqual(["Pinned", "anthropic", "openai"]);
  expect(nodes().find((n) => n.props?.class === "pal-input").props.placeholder).toBe("Search models…");
  // No second selector chrome: the step is the palette's own list.
  expect(byClass("model-selector")).toHaveLength(0);
  // The cursor lands on the model already in use, so ⏎ changes nothing.
  expect(text(byClass("row").find((n) => n.props.class.includes("sel")))).toContain("Opus");
});

test("⌘M reaches the same step and typing filters it with the model matcher", async () => {
  await mount();
  await press("m", { metaKey: true });
  await type("luna");

  expect(groups()).toEqual(["Results · 1"]);
  expect(rowTexts().join(" ")).toContain("Haiku");
});

test("choosing a model returns to create, shows it, and creates with it", async () => {
  await mount();
  await press("m", { metaKey: true });
  await type("sol");
  await press("Enter");

  expect(text(byClass("model-row")[0])).toContain("Sol");
  expect(text(byClass("crumb-chip")[0])).toContain("New session");

  await click(byClass("btn-create")[0]);
  expect(created).toEqual([{ cwd: "/home/u/dev/moa", model: "openai/gpt-5-sol" }]);
});

test("Escape and Backspace back out of the model step without losing the create", async () => {
  await mount();
  await press("m", { metaKey: true });
  await press("Escape");
  expect(byClass("model-row")).toHaveLength(1);

  await press("m", { metaKey: true });
  await press("Backspace");
  expect(byClass("model-row")).toHaveLength(1);
  // The create is intact: it still creates on the server cwd with the default.
  await click(byClass("btn-create")[0]);
  expect(created).toEqual([{ cwd: "/home/u/dev/moa", model: "anthropic/claude-opus-4-8" }]);
});

test("the directory the create step was left on survives a trip to the model step", async () => {
  await mount();
  await type("/home/u/dev/other/");
  await Bun.sleep(180);
  await flush();
  expect(text(byClass("btn-create")[0])).toContain("other");

  await press("m", { metaKey: true });
  await press("Enter");
  expect(byClass("btn-create")[0].props.disabled).toBe(true);
  await Bun.sleep(180);
  await flush();
  expect(text(byClass("btn-create")[0])).toContain("other");
  await click(byClass("btn-create")[0]);
  expect(created[0].cwd).toBe("/home/u/dev/other");
});

test("a phone creates sessions here, without handing over to the drawer", async () => {
  // The inversion of an older rule: the phone used to bounce this to a second
  // create screen inside the SessionDrawer. One flow now, and on a phone the
  // palette is already a bottom sheet, so nothing is lost by keeping it.
  const opened = [];
  mock.module("../../data/drawer.js", () => ({ openDrawer: (screen) => opened.push(screen) }));
  await mount({ context: "mobile", initialStep: "create" });

  // The point is the absence of the handover: the create step stays here.
  expect(opened).toEqual([]);
  expect(byClass("create-bar").length).toBeGreaterThan(0);
});

// This guard used to be tested on the phone's own create screen, which no
// longer exists: creating a session is the palette's job on every width now.
// The bug it protects against is real and was once fixed here and NOT there,
// which is the sort of thing a second copy of a screen buys you.
test("the double-activation guard is synchronous, not reactive state", () => {
  const source = readFileSync(
    new URL("./CommandPalette.jsx", import.meta.url),
    "utf8",
  );
  // A ref, checked and set before any await: two Enters in one cycle both see
  // `creating === false`, so reactive state cannot stop the second one.
  expect(source).toMatch(/inFlightRef = useRef\(false\)/);
  expect(source).toMatch(/if \(inFlightRef\.current\) return/);
});

// Resolve requests by hand, including after cancellation: the browser may
// already have received the body when the user types the next character.
async function withRequests(endpoint, run) {
  const realFetch = globalThis.fetch;
  const requests = [];
  globalThis.fetch = (url, opts) => {
    if (!url.startsWith(endpoint)) return realFetch(url, opts);
    return new Promise((resolve) => requests.push({
      params: new URL(url, "http://localhost").searchParams,
      async reply(body, status = 200) {
        resolve(new Response(JSON.stringify(body), { status }));
        await Bun.sleep(0);
        await flush();
      },
    }));
  };
  try {
    await run(async (query) => {
      await type(query);
      await Bun.sleep(220);
      await flush();
      const req = requests.shift();
      expect(req).toBeDefined();
      return req;
    });
  } finally {
    globalThis.fetch = realFetch;
  }
}

const result = (snippet) => ({ matches: [{ session_id: "m", message_id: "7", session_title: "Notes", snippet }] });
const selected = () => nodes().find((n) => n.props?.role === "option" && n.props["aria-selected"]);
const createButton = () => byClass("btn-create")[0];

test("late message response cannot replace newer hits", async () => {
  await mount({ initialStep: "search" });
  await withRequests("/api/search/messages", async (request) => {
    const old = await request("older");
    const current = await request("newer");
    await current.reply(result("newer entry"));
    expect(byClass("pal-msg").map(text).join()).toContain("newer entry");
    await old.reply(result("older entry"));
    expect(byClass("pal-msg").map(text).join()).toContain("newer entry");
  });
});

test("late folder response cannot replace a different directory", async () => {
  await mount();
  await withRequests("/api/fs/complete", async (request) => {
    const old = await request("~/old/");
    const current = await request("~/current/");
    await current.reply({ isDir: true, entries: ["reports"] });
    await old.reply({ isDir: true, entries: ["private"] });
    expect(rowTexts()).toEqual(["reports"]);
    expect(text(createButton())).toContain("current");
  });
});

test("Create stays blocked while a folder loads and after a read failure", async () => {
  await mount();
  await withRequests("/api/fs/complete", async (request) => {
    const ready = await request("~/ready/");
    await ready.reply({ isDir: true, entries: ["previous"] });
    expect(createButton().props.disabled).toBe(false);
    const pending = await request("~/restricted/");
    expect(rowTexts()).toEqual([]);
    expect(createButton().props.disabled).toBe(true);
    await press("Enter");
    await pending.reply({ error: "denied" }, 403);
    expect(createButton().props.disabled).toBe(true);
    await press("Enter", { metaKey: true });
    expect(created).toEqual([]);
  });
});

test("typed path checks the exact folder and never creates in its parent", async () => {
  await mount();
  await withRequests("/api/fs/complete", async (request) => {
    const missing = await request("~/dev/noexiste");
    await missing.reply({ exists: false, isDir: false, entries: [] });
    await press("Enter");
    await press("Enter", { metaKey: true });
    expect(created).toEqual([]);
    expect(createButton().props.disabled).toBe(true);
    expect(byClass("pal-note").map(text).join()).toContain("Folder not found");
    expect(missing.params.get("path")).toBe("/home/u/dev/noexiste");
    const exact = await request("~/.config");
    await exact.reply({ exists: true, isDir: true, entries: [] });
    await press("Enter");
    expect(created.map((c) => c.cwd)).toEqual(["/home/u/.config"]);
  });
});

test("create errors distinguish the model, folder and connection", async () => {
  const { getToasts, removeToast } = await import("../../data/notifications.js");
  await mount();
  try {
    for (const [cause, expected] of [
      ["400: invalid model: unknown", /model/i], ["400: invalid working directory: /old", /folder/i],
      ["Failed to fetch", /connection/i], ["500: no space left on device", /space/i],
    ]) {
      createError = new Error(cause);
      await click(createButton());
      const toast = getToasts().at(-1);
      expect(toast.detail).toMatch(expected);
      expect(toast.detail).not.toMatch(/400:|500:/);
      removeToast(toast.id);
    }
  } finally { createError = null; }
});

test("folder request guard hides the previous directory on the very first render", async () => {
  await mount();
  await withRequests("/api/fs/complete", async (request) => {
    const ready = await request("~/old/");
    await ready.reply({ isDir: true, entries: ["previous"] });
    expect(rowTexts()).toEqual(["previous"]);
    // Inspect the render committed BEFORE the fetch effect clears stale data.
    on(byClass("pal-input")[0], "onInput")({ target: { value: "~/new/" } });
    renderOnce();
    expect(rowTexts()).toEqual([]);
    expect(createButton().props.disabled).toBe(true);
  });
});

for (const context of ["conversation", "mobile"]) {
  test(`${context}: unchosen first result follows incoming messages without scrolling`, async () => {
    const { setState } = await import("../../data/store.js");
    setState({ sessions: { other: { id: "other", title: "Other", cwd: "/dev/reservas" } } });
    try {
      await mount({ initialStep: "search", context });
      const scrolls = [];
      nodes().find((n) => n.props?.role === "listbox").ref.current = {
        style: { setProperty() {} },
        querySelector: (selector) => ({ scrollIntoView: () => scrolls.push(selector) }),
      };
      await withRequests("/api/search/messages", async (request) => {
        await type("r");
        await press("ArrowDown");
        scrolls.length = 0;
        const pending = await request("reservas");
        expect(text(selected())).toContain("Other");
        on(selected(), "onMouseMove")?.({ movementX: 0, movementY: 0 });
        await flush();
        await pending.reply({ matches: Array.from({ length: 10 }, (_, i) => ({
          session_id: "m", message_id: String(i), session_title: `Message ${i}`, snippet: "reservas",
        })) });
        expect(text(selected())).toContain("Message 0");
        expect(scrolls).toEqual([]);
      });
    } finally { setState({ sessions: {} }); }
  });
}

test("Show more selects the first new session on both full and final pages", async () => {
  const { setState } = await import("../../data/store.js");
  const sessions = {};
  for (let i = 1; i <= 20; i++) sessions[i] = { id: String(i), title: `Plan ${i}`, updated: 21 - i };
  setState({ sessions });
  try {
    await mount({ initialStep: "search" });
    await type("plan");
    for (const firstNew of [9, 17]) {
      for (let i = 0; i < 8; i++) await press("ArrowDown");
      expect(text(selected())).toBe("Show more");
      await press("Enter");
      expect(selected().key).toBe(String(firstNew));
    }
    expect(byClass("pal-more")).toHaveLength(0);
  } finally { setState({ sessions: {} }); }
});

test("folder selection survives messages inserted above it and Enter opens that session", async () => {
  const { setState } = await import("../../data/store.js");
  setState({ sessions: {
    title: { id: "title", title: "Reservas" },
    other: { id: "other", title: "Other", cwd: "/dev/reservas", state: "saved" },
  } });
  resumedIds.length = 0;
  try {
    await mount({ initialStep: "search" });
    await withRequests("/api/search/messages", async (request) => {
      const pending = await request("reservas");
      await press("ArrowDown");
      expect(text(selected())).toContain("Other");
      await pending.reply(result("reservas found"));
      expect(byClass("pal-msg")).toHaveLength(1);
      expect(text(selected())).toContain("Other");
      await press("Enter");
      expect(resumedIds).toEqual(["other"]);
    });
  } finally { setState({ sessions: {} }); }
});

test("roster refresh keeps the chosen session by ID, falling back to first on removal", async () => {
  const { setState } = await import("../../data/store.js");
  const row = (id, updated) => ({ id, title: `Plan ${id}`, updated });
  const a = row("a", 3), b = row("b", 2), c = row("c", 1), d = row("d", 4);
  try {
    setState({ sessions: { a, b, c } });
    await mount({ initialStep: "search" });
    await type("plan");
    await press("ArrowDown");
    setState({ sessions: { d, a, b: { ...b, title: "Plan renamed" }, c } });
    await flush();
    expect(text(selected())).toContain("Plan renamed");
    setState({ sessions: { d, a, c } });
    await flush();
    expect(text(selected())).toContain("Plan d");
    setState({ sessions: { d, a, b, c } });
    await flush();
    expect(text(selected())).toContain("Plan d");
  } finally { setState({ sessions: {} }); }
});

test("model-only match shows the matching model alongside the project", async () => {
  const { setState } = await import("../../data/store.js");
  setState({ sessions: { s: { id: "s", title: "Invoices", model: "anthropic/sonnet", cwd: "/dev/demo" } } });
  try {
    await mount({ initialStep: "search" });
    await type("sonnet");
    expect(byClass("pal-detail").map(text)).toEqual(["anthropic/sonnet · dev/demo"]);
  } finally { setState({ sessions: {} }); }
});

test("command name prefixes lead but fuzzy commands stay below title hits", async () => {
  const { setState } = await import("../../data/store.js");
  setState({ activeSession: "s", sessions: { s: { id: "s", title: "Compact settings pact" } } });
  try {
    await mount({ initialStep: "search", context: "mobile" });
    await type("compact");
    expect(text(selected())).toContain("Compact context");
    await type("settings");
    expect(text(selected())).toContain("Settings");
    await type("pact");
    expect(text(selected())).toContain("Compact settings pact");
  } finally { setState({ sessions: {}, activeSession: null }); }
});

test("owners are listed in Recent by recency, with their face, and searchable by name or project", async () => {
  const { setState } = await import("../../data/store.js");
  const now = Date.now();
  setState({
    sessions: {
      s1: { id: "s1", title: "Fix login", cwd: "/home/u/dev/app", state: "idle", updated: now - 1000 },
      o1: { id: "o1", title: "Winerim", kind: "owner", cwd: "/home/u/dev/winerim", state: "idle", updated: now },
    },
    owners: { list: [{ id: "ow1", name: "Winerim", root: "/home/u/dev/winerim", session_id: "o1", session_state: "saved", closed: true, updated: now }], loaded: true },
  });
  await mount({ initialStep: "search" });
  expect(groups()).toContain("Recent");
  const rows = rowTexts();
  // Owner first (more recent), exactly once: its conversation row is hidden.
  expect(rows.filter((r) => r.includes("Winerim"))).toHaveLength(1);
  expect(rows[0]).toContain("Winerim");
  expect(byClass("pal-face")).toHaveLength(1);

  await type("winerim");
  expect(rowTexts().some((r) => r.includes("Winerim"))).toBe(true);
  await type("zzz-no-match");
  expect(byClass("pal-face")).toHaveLength(0);
  setState({ sessions: {}, owners: { list: [], loaded: true } });
});

test("opening an owner from the palette is an explicit resume", async () => {
  const { setState } = await import("../../data/store.js");
  const calls = [];
  mock.module("../../data/session-actions.js", () => ({
    ...realSessionActions,
    createSession: () => Promise.resolve("s1"),
    resumeSession: (id, opts) => { calls.push([id, opts]); return Promise.resolve(); },
  }));
  const { CommandPalette: Fresh } = await import("./CommandPalette.jsx?owner-open");
  const now = Date.now();
  setState({
    sessions: { o1: { id: "o1", title: "Winerim", kind: "owner", state: "saved", updated: now } },
    owners: { list: [{ id: "ow1", name: "Winerim", root: "/home/u/dev/winerim", session_id: "o1", session_state: "saved", closed: true, updated: now }], loaded: true },
  });
  hooks = []; effects = []; props = { open: true, onClose: () => {}, context: "conversation", initialStep: "search" };
  const render = () => { cursor = 0; tree = Fresh(props); const q = effects; effects = []; q.forEach((f) => f()); };
  for (let i = 0; i < 6; i++) { render(); for (let t = 0; t < 8; t++) await Promise.resolve(); }
  await type("winerim");
  await press("Enter");
  expect(calls).toEqual([["o1"]]);
  setState({ sessions: {}, owners: { list: [], loaded: true } });
});

test("RECENT without a query hides owner-launched sessions; typing brings them back", async () => {
  const { setState } = await import("../../data/store.js");
  const now = Date.now();
  setState({
    sessions: {
      u1: { id: "u1", title: "My own work", cwd: "/home/u/dev/app", state: "idle", updated: now - 2000 },
      c1: { id: "c1", title: "Child of owner", origin: "owner", cwd: "/home/u/dev/app", state: "idle", updated: now },
    },
    owners: { list: [], loaded: true },
  });
  await mount({ initialStep: "search" });
  expect(rowTexts().join(" ")).toContain("My own work");
  expect(rowTexts().join(" ")).not.toContain("Child of owner");

  await type("child");
  expect(rowTexts().join(" ")).toContain("Child of owner");
  setState({ sessions: {}, owners: { list: [], loaded: true } });
});

test("the search footer counts sessions and actions apart, not one opaque total", async () => {
  const { setState } = await import("../../data/store.js");
  const now = Date.now();
  setState({
    sessions: { u1: { id: "u1", title: "Work", cwd: "/home/u/dev/app", state: "idle", updated: now } },
    owners: { list: [{ id: "ow1", name: "Winerim", root: "/home/u/dev/winerim", session_id: "o1", session_state: "saved", updated: now }], loaded: true },
  });
  await mount({ initialStep: "search", context: "conversation" });
  const foot = text(byClass("ctxhint")[0]);
  expect(foot).toMatch(/^2 sessions · \d+ actions?$/);
  setState({ sessions: {}, owners: { list: [], loaded: true } });
});

test("while sharing, owners are listed without a query and a closed one is resumed and receives the share in its composer", async () => {
  const { setState, store, SHARE_CLOSED } = await import("../../data/store.js");
  const now = Date.now();
  const share = { id: "share-1", status: "ready", title: "", text: "", url: "https://example.test/a", files: [] };
  setState({
    sessions: {
      u1: { id: "u1", title: "My own work", cwd: "/home/u/dev/app", state: "idle", updated: now - 2000 },
      o1: { id: "o1", title: "Winerim", kind: "owner", cwd: "/home/u/dev/winerim", state: "saved", updated: now },
    },
    owners: { list: [{ id: "ow1", name: "Winerim", root: "/home/u/dev/winerim", session_id: "o1", session_state: "saved", closed: true, updated: now }], loaded: true },
    share,
  });
  const resumed = [];
  mock.module("../../data/session-actions.js", () => ({
    ...realSessionActions,
    resumeSession: (id) => { resumed.push(id); return Promise.resolve(); },
  }));
  await mount({ initialStep: "search", share });
  // No query: the owner is a row of its own, once, ahead of the older session.
  const rows = rowTexts();
  expect(rows.filter((r) => r.includes("Winerim"))).toHaveLength(1);
  expect(rows[0]).toContain("Winerim");

  await press("Enter");
  expect(resumed).toEqual(["o1"]);
  const drop = store.get().composerDrops.o1;
  expect(drop.text).toBe("https://example.test/a");
  expect(store.get().share.status).toBe("idle");
  setState({ sessions: {}, owners: { list: [], loaded: true }, share: SHARE_CLOSED, composerDrops: {} });
});

// Review 96c1996f (palette-review.test.jsx): while sharing, every owner is a
// destination without searching for it -- neither its age nor the Recent cap
// may hide it.
test("sharing still shows an owner older than seven days without query", async () => {
  const { setState, SHARE_CLOSED } = await import("../../data/store.js");
  const old = Date.now() - 8 * 86400000;
  const share = { id: "review", status: "ready", url: "https://example.test", files: [] };
  setState({
    sessions: { o1: { id: "o1", kind: "owner", title: "Dormant owner", state: "saved", updated: old } },
    owners: { list: [{ id: "own", name: "Dormant owner", root: "/repo", session_id: "o1", session_state: "saved", updated: old }], loaded: true },
    share,
  });
  await mount({ initialStep: "search", share });
  const before = rowTexts().join(" ");
  await type("Dormant");
  expect(rowTexts().join(" ")).toContain("Dormant owner");
  setState({ sessions: {}, owners: { list: [], loaded: true }, share: SHARE_CLOSED });
  expect(before).toContain("Dormant owner");
});

test("sharing keeps owners reachable without search when recent sessions fill the cap", async () => {
  const { setState, SHARE_CLOSED } = await import("../../data/store.js");
  const now = Date.now();
  const sessions = {};
  for (let i = 0; i < 9; i++) sessions["s" + i] = { id: "s" + i, title: "Recent " + i, state: "idle", updated: now - i };
  sessions.o1 = { id: "o1", kind: "owner", title: "Owner behind cap", state: "saved", updated: now - 1000 };
  const share = { id: "review", status: "ready", url: "https://example.test", files: [] };
  setState({ sessions, owners: { list: [{ id: "own", name: "Owner behind cap", root: "/repo", session_id: "o1", session_state: "saved", updated: now - 1000 }], loaded: true }, share });
  await mount({ initialStep: "search", share });
  const rows = rowTexts();
  setState({ sessions: {}, owners: { list: [], loaded: true }, share: SHARE_CLOSED });
  expect(rows[0]).toContain("Owner behind cap");
  // Owners come on top of the cap; the sessions keep theirs.
  expect(rows.filter((r) => r.includes("Recent ")).length).toBe(8);
});

test("outside a share, Recent keeps its seven-day window and its cap", async () => {
  const { setState } = await import("../../data/store.js");
  const now = Date.now();
  const old = now - 8 * 86400000;
  const sessions = {};
  for (let i = 0; i < 9; i++) sessions["s" + i] = { id: "s" + i, title: "Recent " + i, state: "idle", updated: now - i };
  setState({
    sessions,
    owners: { list: [
      { id: "own", name: "Dormant owner", root: "/repo", session_id: "o1", session_state: "saved", updated: old },
      { id: "own2", name: "Owner behind cap", root: "/repo2", session_id: "o2", session_state: "saved", updated: now - 1000 },
    ], loaded: true },
  });
  await mount({ initialStep: "search" });
  const rows = rowTexts().join(" ");
  setState({ sessions: {}, owners: { list: [], loaded: true } });
  expect(rows).not.toContain("Dormant owner");
  expect(rows).not.toContain("Owner behind cap");
});

test("a query lists matching messages under Messages, and choosing one jumps to it", async () => {
  const { setState, store } = await import("../../data/store.js");
  const realFetch = globalThis.fetch;
  const asked = [];
  globalThis.fetch = (url, opts) => {
    if (!url.startsWith("/api/search/messages")) return realFetch(url, opts);
    asked.push(url);
    const body = { matches: [
      { session_id: "s9", session_title: "Invoice formatting", message_id: "m7", role: "assistant", timestamp: 1765378620, snippet: "now uses Intl for each Currency" },
      { session_id: "o1", session_title: "Billing", owner_id: "own", owner_name: "Billing", message_id: "m2", role: "user", timestamp: 1765300000, snippet: "keep ISO currency codes" },
    ], has_more: false };
    return Promise.resolve({ ok: true, status: 200, text: () => Promise.resolve(JSON.stringify(body)), json: () => Promise.resolve(body) });
  };
  setState({
    sessions: {
      s9: { id: "s9", title: "Invoice formatting", state: "idle", updated: Date.now() },
      byFolder: { id: "byFolder", cwd: "/dev/currency", title: "Untitled", state: "idle", updated: 500 },
      byTitle: { id: "byTitle", cwd: "/dev/money", title: "Currency export", state: "idle", updated: 100 },
    },
    owners: { list: [{ id: "own", name: "Billing", root: "/repo", session_id: "o1", session_state: "idle", updated: Date.now() }], loaded: true },
    messageJump: null,
  });
  try {
    await mount({ initialStep: "search" });
    await type("c");
    await new Promise((r) => setTimeout(r, 220));
    await flush();
    // Earlier tests leave debounced searches behind: only this test's count.
    expect(asked.filter((u) => u.includes("q=c&"))).toEqual([]);
    await type("currency");
    await new Promise((r) => setTimeout(r, 220));
    await flush();
    expect(asked.filter((u) => u.includes("q=currency"))).toEqual(["/api/search/messages?q=currency&limit=10&readable=1"]);
    expect(groups()).toEqual(["Sessions", "Messages2 matches", "By project"]);
    expect(rowTexts()).toEqual([
      expect.stringContaining("Currency export"), expect.stringContaining("Invoice formatting"),
      expect.stringContaining("Billing"), expect.stringContaining("Untitled"),
    ]);
    const rows = byClass("pal-msg");
    expect(rows.map(text)).toEqual([
      expect.stringContaining("Invoice formatting"),
      expect.stringContaining("Billing"),
    ]);
    await click(rows[0]);
    await flush();
    expect(store.get().messageJump).toMatchObject({ sessionId: "s9", msgId: "m7", terms: ["currency"] });
  } finally {
    globalThis.fetch = realFetch;
    setState({ sessions: {}, owners: { list: [], loaded: true }, messageJump: null });
  }
});

for (const context of ["conversation", "mobile"]) {
  test(`${context}: Jump to milestone renders typed rows and scrolls on click and Enter`, async () => {
    const { store, setState } = await import("../../data/store.js");
    const { sessions, activeSession } = store.get();
    const messages = [
      { msg_id: "u1", role: "user", content: [{ type: "text", text: "Check build" }] },
      { _type: "tool_start", tool_call_id: "v1", tool_name: "verify", args: { checks: ["test"] }, status: "done", result: "Tests passed" },
      { _type: "tool_start", tool_call_id: "b1", tool_name: "bash", args: { command: "npm run build" }, status: "error", result: "Build failed" },
      { _type: "compaction_marker", _msg_id: "cm1", summary: "Compacted context", tokensBefore: 120000 },
    ];
    const jumps = [];
    const anchors = ["wp-u1-0", "doc-1", "compaction-cm1-0"].map((id) => ({
      dataset: { streamAnchor: id },
      scrollIntoView: () => jumps.push(id),
    }));
    const previousDocument = globalThis.document;
    globalThis.document = { ...previousDocument, querySelectorAll: (selector) => selector === "[data-stream-anchor]" ? anchors : [] };
    setState({ activeSession: "s1", sessions: { s1: { id: "s1", title: "Build", messages } } });
    const rowClass = context === "mobile" ? "m-row" : "row";
    async function openMilestones() {
      await mount({ context, initialStep: "search" });
      await click(byClass(rowClass).find((row) => text(row).includes("Jump to milestone")));
    }
    try {
      await openMilestones();
      expect(byClass("pal-ms-tag").map((tag) => tag.props.class)).toEqual([
        "pal-ms-tag is-user", "pal-ms-tag is-verify", "pal-ms-tag is-error", "pal-ms-tag is-compact",
      ]);
      await click(byClass(rowClass).find((row) => text(row).includes("Compacted context")));
      expect(jumps).toEqual(["compaction-cm1-0"]);

      await openMilestones();
      await press("ArrowDown");
      await press("Enter");
      expect(jumps).toEqual(["compaction-cm1-0", "doc-1"]);
    } finally {
      globalThis.document = previousDocument;
      setState({ sessions, activeSession });
    }
  });
}


test("name hits lead, then exact titles, then prefix hits by recency, ignoring accents", async () => {
  const { setState } = await import("../../data/store.js");
  const titles = ["Menú", "Menú de verano", "Menú de invierno", "Nuevo menú"];
  const sessions = Object.fromEntries(titles.map((title, i) => [`s${i}`, { id: `s${i}`, title, updated: i + 10 }]));
  setState({ sessions, owners: { list: [{ id: "o", session_id: "own", name: "Menú", root: "/repo", updated: 1 }] } });
  try {
    await mount({ initialStep: "search" });
    await type("menu");
    expect(byClass("pal-result")[0].key).toBe("own");
    expect(byClass("pal-result").map((row) => row.key)).toEqual(["own", "s0", "s2", "s1", "s3"]);
  } finally {
    setState({ sessions: {}, owners: { list: [], loaded: true } });
  }
});

test("new session distinguishes names, indents expanded folders and searches collapsed ones", async () => {
  const { setState } = await import("../../data/store.js");
  const paths = ["/home/u/north/dev/portal", "/home/u/south/dev/portal", "/home/u/dev/moa/reports",
    "/home/u/studio/winter/guide-to-restaurants-on-the-coast"];
  const sessions = Object.fromEntries(paths.map((cwd, i) => [`s${i}`, { cwd, ownerId: i === 2 ? "o" : "" }]));
  setState({ sessions, owners: { list: [{ id: "o", root: "/home/u/dev/moa", name: "Moa", session_id: "own" }] } });
  try {
    await mount({ context: "mobile" });
    const labels = byClass("name").map(text);
    expect(labels).toContain("portal · north");
    expect(labels).toContain("portal · south");
    expect(labels).not.toContain("reports");
    expect(byClass("pal-detail").map(text)).toContain("~/…/guide-to-restaurants-on-the-coast");
    await click(byClass("pal-more")[0]);
    expect(byClass("is-nested").map((n) => n.props.title)).toEqual([paths[2]]);
    await click(byClass("pal-more")[0]);
    expect(byClass("is-nested")).toHaveLength(0);
    await type("reports");
    expect(byClass("pal-project").map((n) => n.props.title)).toEqual([paths[2]]);
  } finally {
    setState({ sessions: {}, owners: { list: [], loaded: true } });
  }
});

test("a broad mobile query renders one page, not 5,100 session options", async () => {
  const { setState } = await import("../../data/store.js");
  const sessions = {};
  for (let i = 0; i < 5100; i++) sessions[i] = { id: String(i), title: `Report ${i}`, updated: i };
  setState({ sessions });
  try {
    await mount({ initialStep: "search", context: "mobile" });
    await type("report");
    expect(byClass("pal-result")).toHaveLength(8);
    expect(nodes().filter((n) => n.props?.role === "option").length).toBeLessThan(30);
    expect(text(byClass("pal-result")[0])).toContain("Report 5099");
    await click(byClass("pal-more")[0]);
    expect(byClass("pal-result")).toHaveLength(16);
    await type("report 1888");
    expect(byClass("pal-result").map(text)).toEqual([expect.stringContaining("Report 1888")]);
  } finally {
    setState({ sessions: {} });
  }
});

function scrolledList() {
  const list = { scrollTop: 240, querySelector: () => null, style: { setProperty() {} } };
  nodes().find((n) => n.props?.role === "listbox").ref.current = list;
  return list;
}

test("Recent scrolls to the first row when a new session displaces the chosen eighth", async () => {
  const { setState } = await import("../../data/store.js");
  const now = Date.now();
  const sessions = {};
  for (let i = 1; i <= 8; i++) sessions[i] = { id: String(i), title: `Plan ${i}`, updated: now - i };
  setState({ sessions });
  try {
    await mount({ initialStep: "search" });
    for (let i = 0; i < 7; i++) await press("ArrowDown");
    expect(selected().key).toBe("8");
    const list = scrolledList();
    setState({ sessions: { ...sessions, fresh: { id: "fresh", title: "New", updated: now } } });
    await flush();
    expect(selected().key).toBe("fresh");
    expect(list.scrollTop).toBe(0);
  } finally { setState({ sessions: {} }); }
});

test("New session opens at the top of a scrolled palette", async () => {
  await mount({ initialStep: "search" });
  const list = scrolledList();
  await click(byClass("row").find((row) => text(row).includes("New session…")));
  expect(list.scrollTop).toBe(0);
});
