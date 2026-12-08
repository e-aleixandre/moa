import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("./inspector.js", import.meta.url), "utf8");

test("removes existing service worker registrations", async () => {
  let unregistered = 0;
  const document = {
    currentScript: { getAttribute: () => "https://shell.test" },
    documentElement: { style: {} },
    addEventListener() {},
    removeEventListener() {},
    createElement: () => ({ style: {}, setAttribute() {} }),
  };
  const window = {
    parent: { postMessage() {} },
    location: { href: "https://app.test/" },
    addEventListener() {},
    removeEventListener() {},
    getComputedStyle: () => ({}),
    scrollBy() {},
  };
  const navigator = {
    serviceWorker: {
      getRegistrations: async () => [
        { unregister: async () => { unregistered++; } },
        { unregister: async () => { unregistered++; } },
      ],
    },
  };

  vm.runInNewContext(source, { window, document, navigator, MouseEvent: class {} });
  await new Promise((resolve) => setImmediate(resolve));
  expect(unregistered).toBe(2);
});

//
// The bridge is run against the real inspector source with a fake `navigation`
// on its window, so what is asserted is what the file actually does: it reads
// its own frame's entry list, and never reaches for `history`.
function navBridge({ navigation = null } = {}) {
  const listeners = {};
  const sent = [];
  const historyCalls = [];
  const document = {
    currentScript: { getAttribute: () => "https://shell.test" },
    documentElement: { style: {} },
    addEventListener() {},
    removeEventListener() {},
    elementFromPoint: () => null,
    createElement: () => ({ style: {}, setAttribute() {} }),
  };
  const window = {
    parent: { postMessage: (msg) => sent.push(msg) },
    location: { href: "https://app.test/" },
    navigation,
    // Legacy traversal is joint with moa's own session history: if the bridge
    // ever touched it, these would record it.
    history: {
      get length() { historyCalls.push("length"); return 5; },
      back: () => historyCalls.push("back"),
      go: () => historyCalls.push("go"),
    },
    addEventListener(type, listener) { listeners[type] = listener; },
    removeEventListener() {},
    getComputedStyle: () => ({ overflowX: "visible", overflowY: "visible" }),
    scrollBy() {},
  };
  vm.runInNewContext(source, { window, document, MouseEvent: class {} });
  return {
    relay(data, { origin = "https://shell.test", source: from = window.parent } = {}) {
      listeners.message({ source: from, origin, data });
    },
    sent,
    historyCalls,
  };
}

function fakeNavigation({ canGoBack = false, back } = {}) {
  const traverse = back || (() => ({ committed: Promise.resolve(), finished: Promise.resolve() }));
  const nav = {
    canGoBack,
    listeners: {},
    backCalls: 0,
    addEventListener(type, listener) { nav.listeners[type] = listener; },
    removeEventListener() {},
    back() {
      nav.backCalls += 1;
      return traverse();
    },
  };
  return nav;
}

const reports = (sent) => sent.filter((msg) => msg.type === "moa-preview-navigation");

test("the hello mints the epoch and the answer reports this frame's own canGoBack", () => {
  const nav = fakeNavigation({ canGoBack: true });
  const { relay, sent, historyCalls } = navBridge({ navigation: nav });

  relay({ type: "moa-hello", navigationEpoch: 3 });

  expect(reports(sent)).toEqual([{ type: "moa-preview-navigation", navigationEpoch: 3, supported: true, canGoBack: true }]);
  expect(historyCalls).toEqual([]);
});

test("a browser without the Navigation API answers supported false and never goes back", () => {
  const { relay, sent, historyCalls } = navBridge({ navigation: null });

  relay({ type: "moa-hello", navigationEpoch: 1 });
  relay({ type: "moa-preview-back", navigationEpoch: 1 });

  expect(reports(sent)).toEqual([
    { type: "moa-preview-navigation", navigationEpoch: 1, supported: false, canGoBack: false },
    { type: "moa-preview-navigation", navigationEpoch: 1, supported: false, canGoBack: false },
  ]);
  expect(historyCalls).toEqual([]);
});

test("a partial Navigation API is treated as unsupported", () => {
  const { relay, sent } = navBridge({ navigation: { canGoBack: true, addEventListener() {} } });

  relay({ type: "moa-hello", navigationEpoch: 1 });

  expect(reports(sent).at(-1).supported).toBe(false);
});

test("an SPA route change reports the fresh value without a new document", () => {
  const nav = fakeNavigation({ canGoBack: false });
  const { relay, sent } = navBridge({ navigation: nav });
  relay({ type: "moa-hello", navigationEpoch: 7 });

  nav.canGoBack = true;
  nav.listeners.currententrychange();

  expect(reports(sent).at(-1)).toEqual({ type: "moa-preview-navigation", navigationEpoch: 7, supported: true, canGoBack: true });
});

test("the back command traverses this frame's own navigation, never history", () => {
  const nav = fakeNavigation({ canGoBack: true });
  const { relay, historyCalls } = navBridge({ navigation: nav });
  relay({ type: "moa-hello", navigationEpoch: 2 });

  relay({ type: "moa-preview-back", navigationEpoch: 2 });

  expect(nav.backCalls).toBe(1);
  expect(historyCalls).toEqual([]);
});

test("a command minted before the current document is ignored", () => {
  const nav = fakeNavigation({ canGoBack: true });
  const { relay } = navBridge({ navigation: nav });
  relay({ type: "moa-hello", navigationEpoch: 5 });

  relay({ type: "moa-preview-back", navigationEpoch: 4 });

  expect(nav.backCalls).toBe(0);
});

test("a command from the wrong origin or window is ignored", () => {
  const nav = fakeNavigation({ canGoBack: true });
  const { relay } = navBridge({ navigation: nav });
  relay({ type: "moa-hello", navigationEpoch: 1 });

  relay({ type: "moa-preview-back", navigationEpoch: 1 }, { origin: "https://evil.test" });
  relay({ type: "moa-preview-back", navigationEpoch: 1 }, { source: {} });

  expect(nav.backCalls).toBe(0);
});

test("a raced back rechecks canGoBack and reports instead of traversing", () => {
  const nav = fakeNavigation({ canGoBack: true });
  const { relay, sent } = navBridge({ navigation: nav });
  relay({ type: "moa-hello", navigationEpoch: 1 });

  // The last entry was consumed between the report and the click.
  nav.canGoBack = false;
  relay({ type: "moa-preview-back", navigationEpoch: 1 });

  expect(nav.backCalls).toBe(0);
  expect(reports(sent).at(-1)).toEqual({ type: "moa-preview-navigation", navigationEpoch: 1, supported: true, canGoBack: false });
});

test("a rejected traversal reports fresh status so the shell leaves busy", async () => {
  const nav = fakeNavigation({
    canGoBack: true,
    back: () => ({ committed: Promise.reject(new Error("cancelled")), finished: Promise.reject(new Error("cancelled")) }),
  });
  const { relay, sent } = navBridge({ navigation: nav });
  relay({ type: "moa-hello", navigationEpoch: 1 });

  relay({ type: "moa-preview-back", navigationEpoch: 1 });
  await new Promise((resolve) => setTimeout(resolve, 0));

  expect(reports(sent).at(-1)).toEqual({ type: "moa-preview-navigation", navigationEpoch: 1, supported: true, canGoBack: true });
});

test("SecurityError is reported to the parent on every rejected native traversal", async () => {
  const securityError = () => Object.assign(new Error("Invalid state"), { name: "SecurityError" });
  const nav = fakeNavigation({
    canGoBack: true,
    back: () => ({ committed: Promise.reject(securityError()), finished: Promise.reject(securityError()) }),
  });
  const { relay, sent } = navBridge({ navigation: nav });
  relay({ type: "moa-hello", navigationEpoch: 9 });

  relay({ type: "moa-preview-back", navigationEpoch: 9 });
  await new Promise((resolve) => setTimeout(resolve, 0));
  relay({ type: "moa-preview-back", navigationEpoch: 9 });
  await new Promise((resolve) => setTimeout(resolve, 0));

  const securityReports = reports(sent).filter((report) => report.backError === "SecurityError");
  expect(securityReports).toHaveLength(4);
  expect(securityReports.every((report) => report.navigationEpoch === 9 && report.canGoBack === true)).toBe(true);
});

test("a throwing back() does not fall through to legacy traversal", () => {
  const nav = fakeNavigation({ canGoBack: true, back: () => { throw new Error("no"); } });
  const { relay, sent, historyCalls } = navBridge({ navigation: nav });
  relay({ type: "moa-hello", navigationEpoch: 1 });

  relay({ type: "moa-preview-back", navigationEpoch: 1 });

  expect(historyCalls).toEqual([]);
  expect(reports(sent).at(-1).canGoBack).toBe(true);
});

test("an older shell that never says hello gets no navigation report at all", () => {
  const nav = fakeNavigation({ canGoBack: true });
  const { relay, sent } = navBridge({ navigation: nav });

  relay({ type: "moa-hello" });
  nav.listeners.currententrychange();

  expect(reports(sent)).toEqual([]);
  expect(sent.filter((msg) => msg.type === "moa-ready")).toEqual([{ type: "moa-ready" }, { type: "moa-ready" }]);
});


// ── Route and reload ────────────────────────────────────────────────────────

function routeBridge(initial = { pathname: "/", search: "" }) {
  const listeners = {};
  const sent = [];
  const timers = [];
  const location = { ...initial, href: "https://app.test/", reloaded: 0, reload() { location.reloaded += 1; } };
  const history = {
    pushState(_s, _t, url) { const u = new URL(url, "https://app.test"); location.pathname = u.pathname; location.search = u.search; },
    replaceState(_s, _t, url) { const u = new URL(url, "https://app.test"); location.pathname = u.pathname; location.search = u.search; },
  };
  const document = {
    currentScript: { getAttribute: () => "https://shell.test" },
    documentElement: { style: {} },
    addEventListener() {},
    removeEventListener() {},
    createElement: () => ({ style: {}, setAttribute() {} }),
  };
  const window = {
    parent: { postMessage: (msg) => sent.push(msg) },
    location,
    history,
    addEventListener(type, listener) { listeners[type] = listener; },
    removeEventListener() {},
  };
  vm.runInNewContext(source, { window, document, MouseEvent: class {}, setTimeout: (fn) => timers.push(fn) });
  return {
    relay(data) { listeners.message({ source: window.parent, origin: "https://shell.test", data }); },
    sent, timers, location, history, listeners,
  };
}
const routes = (sent) => sent.filter((msg) => msg.type === "moa-route").map((msg) => msg.path);

test("the bridge announces the current route when it starts", () => {
  const { sent } = routeBridge({ pathname: "/billing", search: "?plan=pro" });
  expect(routes(sent)).toEqual(["/billing?plan=pro"]);
});

test("a single-page navigation reports the new route once", () => {
  const { sent, history } = routeBridge();
  history.pushState({}, "", "/subruta?x=1");
  history.replaceState({}, "", "/subruta?x=1");
  expect(routes(sent)).toEqual(["/", "/subruta?x=1"]);
});

test("a popstate reports the route the document went back to", () => {
  const { sent, location, listeners } = routeBridge();
  location.pathname = "/back";
  listeners.popstate();
  expect(routes(sent).at(-1)).toBe("/back");
});

test("the hello repeats the route so a shell that arrived late learns it", () => {
  const { sent, relay } = routeBridge({ pathname: "/a", search: "" });
  relay({ type: "moa-hello", navigationEpoch: 1 });
  expect(routes(sent)).toEqual(["/a", "/a"]);
});

test("reload acknowledges first and then reloads this document, not the app root", () => {
  const { sent, relay, timers, location } = routeBridge({ pathname: "/subruta", search: "" });
  relay({ type: "moa-reload" });
  expect(sent.at(-1)).toEqual({ type: "moa-reloading" });
  expect(location.reloaded).toBe(0);
  timers.forEach((fn) => fn());
  expect(location.reloaded).toBe(1);
  expect(location.pathname).toBe("/subruta");
});

test("a reload request from another origin is ignored", () => {
  const { sent, listeners, timers } = routeBridge();
  listeners.message({ source: {}, origin: "https://evil.test", data: { type: "moa-reload" } });
  expect(sent.some((msg) => msg.type === "moa-reloading")).toBe(false);
  expect(timers.length).toBe(0);
});

test("inspect listens for click in the capture phase, with nothing laid over the app", () => {
  const added = [];
  const document = {
    currentScript: { getAttribute: () => "https://shell.test" },
    documentElement: { style: {} },
    addEventListener(type, _fn, capture) { added.push([type, capture]); },
    removeEventListener() {},
    createElement: () => ({ style: {}, setAttribute() {} }),
  };
  const listeners = {};
  const window = {
    parent: { postMessage() {} },
    location: { pathname: "/", search: "", href: "https://app.test/" },
    addEventListener(type, listener) { listeners[type] = listener; },
    removeEventListener() {},
  };
  vm.runInNewContext(source, { window, document, MouseEvent: class {} });
  listeners.message({ source: window.parent, origin: "https://shell.test", data: { type: "moa-inspect", enabled: true } });
  expect(added).toContainEqual(["click", true]);
});

test("the old synthetic relay is gone", () => {
  for (const gone of ["moa-scroll", "moa-tap", "moa-inspect-tap", "moa-view", "moa-wheel-zoom"]) {
    expect(source).not.toContain(gone);
  }
});
