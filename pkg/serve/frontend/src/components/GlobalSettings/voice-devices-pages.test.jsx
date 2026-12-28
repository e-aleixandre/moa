// The pages of Voice & Devices, rendered for real over a fake server: that
// every way in lands where it should, what each row says of its state, and
// what the webhook form refuses.
import { test, expect, mock, afterEach, beforeEach } from "bun:test";
import { readFileSync } from "node:fs";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";

const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const { store, setState } = await import("../../data/store.js");
const { MODEL_CATALOG_IDLE } = await import("../../data/model-catalog.js");
const { GlobalSettings } = await import("./GlobalSettings.jsx?voice-devices-pages");
const { GROUP_OF, SETTINGS_PAGES } = await import("./settings-rows.js");

const VOICE = {
  default: "chatgpt-plan", provider: "", paid_provider: "", voice: "cove", voices: ["cove"], providers: [],
  calls: { hours: { from: "08:00", until: "22:00", tz: "Europe/Madrid" } },
};
const REMOTE = { configured: true, enabled: true, url: "https://moa.example.com/mcp", clients: [], webhooks: [], watches: [], activity: [] };
const HOOK = { id: "w1", last_at: "2026-12-28T10:00:00Z", last_code: 200, name: "Routine", host: "hooks.example.com", signed: true, header_names: ["Authorization"] };
const OWNER = { id: "o1", name: "Bistro", call_level: "ring", session_id: "s1" };

let root, uninstall, saved, sent, asked, answers, onWrite, clock;
const realNow = Date.now;

beforeEach(() => {
  saved = { fetch: globalThis.fetch, raf: globalThis.requestAnimationFrame, caf: globalThis.cancelAnimationFrame, store: store.get() };
  uninstall = installMiniDom();
  globalThis.requestAnimationFrame ??= (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame ??= (id) => clearTimeout(id);
  setState({ modelCatalog: MODEL_CATALOG_IDLE, owners: { list: [OWNER], loaded: true }, toasts: [] });
  sent = [];
  asked = 0;
  onWrite = () => ({});
  clock = 0;
  Date.now = () => realNow() + clock;
});

afterEach(() => {
  Date.now = realNow;
  render(null, root);
  setState({ modelCatalog: saved.store.modelCatalog, owners: saved.store.owners, toasts: saved.store.toasts });
  globalThis.fetch = saved.fetch;
  globalThis.requestAnimationFrame = saved.raf;
  globalThis.cancelAnimationFrame = saved.caf;
  uninstall();
});

const settle = () => new Promise((r) => setTimeout(r, 40));
// Waits for what the screen should come to say, not for an amount of time.
async function eventually(check, tries = 60) {
  for (let i = 0; ; i++) {
    try { return check(); } catch (error) { if (i === tries) throw error; }
    await settle();
  }
}

// A route is what the GET answers: a body, an Error for a 500, or undefined
// for one that never does.
async function open(routes = {}, props = {}) {
  answers = { "/api/voice/status": VOICE, "/api/pulse/devices": { devices: [] }, "/api/remote-mcp": REMOTE, "/api/models": [], ...routes };
  globalThis.fetch = (url, init = {}) => {
    const path = String(url);
    const method = init.method || "GET";
    if (method !== "GET") {
      sent.push({ method, path, body: init.body && JSON.parse(init.body) });
      // Error(409) is that status; a promise answers when the test says.
      return Promise.resolve(onWrite(method, path, sent.at(-1).body)).then((a) => (
        a instanceof Error ? new Response(a.message, { status: a.status || 500 }) : Response.json(a)
      ));
    }
    asked++;
    if (!(path in answers)) return Promise.resolve(Response.json({}));
    const answer = answers[path];
    if (answer === undefined) return new Promise(() => {});
    if (answer instanceof Error) return Promise.resolve(new Response(answer.message, { status: 500 }));
    return Promise.resolve(Response.json(answer));
  };
  asked = 0;
  root = document.createElement("div");
  render(h(GlobalSettings, { open: true, initialPage: "voice-devices", onClose() {}, ...props }), root);
  // The first requests leave from the effects: before them, nothing is wired.
  await eventually(() => expect(asked).toBeGreaterThan(0));
  await settle();
}

const buttons = () => root.all((n) => n.localName === "button");
const button = (name) => buttons().find((b) => (b.getAttribute("aria-label") || b.textContent).startsWith(name));
const press = async (name) => {
  const b = await eventually(() => {
    const found = button(name);
    if (!found || off(found)) throw new Error(`no button ${name}: ${buttons().map((x) => x.getAttribute("aria-label") || x.textContent).join(" | ")}`);
    return found;
  });
  clock += 1000; // a tap meant for what has been on screen for a while
  b.dispatch("click");
  await settle();
};
// Preact writes `disabled` as an attribute here, and dispatch() ignores it: a
// click on a disabled button does reach its handler.
const off = (b) => b.hasAttribute("disabled");
const title = () => root.byClass("zl-set-title").at(-1)?.textContent;
// What a row says, and the tone of its dot.
const reading = (label) => {
  const row = button(`${label}:`);
  const dot = row.all((n) => /\bis-(ok|bad|warn|muted)\b/.test(n.className))[0];
  return [row.byClass("zl-set-v")[0].textContent.replace("›", ""), dot?.className.match(/is-(ok|bad|warn|muted)/)[1] ?? null];
};
const readings = () => Object.fromEntries(
  ["Calls", "Calls from owners", "Paired devices", "Connected apps", "Alerts to apps"].map((l) => [l, reading(l)]),
);

const PAGES = ["calls", "owner-calls", "this-device", "paired-devices", "connected-apps", "app-alerts"];

test("Voice & Devices is where it was, and leads to every page and back", async () => {
  await open({}, { initialPage: "root" });
  await press("Voice & Devices");
  for (const id of PAGES) {
    await press(`${SETTINGS_PAGES[id]}:`);
    await eventually(() => expect(title()).toBe(SETTINGS_PAGES[id]));
    await press("Back");
    await eventually(() => expect(button("Calls from owners:")).toBeTruthy());
  }
});

test("opening Settings straight on a page shows it, with its group behind", async () => {
  for (const id of PAGES) {
    await open({}, { initialPage: id });
    await eventually(() => expect(title()).toBe(SETTINGS_PAGES[id]));
    await press("Back");
    await eventually(() => expect(button("Calls from owners:")).toBeTruthy());
    render(null, root);
  }
  // Saved passwords moved one level down, under This device.
  await open({}, { initialPage: "saved-secrets" });
  await press("Back");
  await eventually(() => expect(title()).toBe("This device"));
});

test("the paths other screens and the docs send people to exist", () => {
  const read = (p) => readFileSync(new URL(p, import.meta.url), "utf8").replace(/\n(\/\/)?\s*/g, " ");
  const files = ["../../../../remote_mcp.go", "../../../../remote_watch.go", "../../../../device_auth.go", "../../../../../../docs/automation.md", "../../../../../../docs/serve.md", "../../../../../../docs/owners.md", "../../../../../../docs/configuration.md", "../../../../../../README.md"];
  const inGroup = Object.keys(SETTINGS_PAGES).filter((id) => GROUP_OF[id] === "voice-devices").map((id) => SETTINGS_PAGES[id]);
  let found = 0;
  for (const file of files) {
    const text = read(file);
    // Voice, Devices and Remote MCP were never, or are no longer, places in Settings.
    expect(text).not.toMatch(/Settings (›|→) (Voice(?! & )|Devices|Remote MCP)|Devices (›|→) Remote MCP/);
    for (const m of text.matchAll(/Voice & Devices\*{0,2} (?:›|→) \*{0,2}([A-Z][a-z]+(?: [a-z]+)*)/g)) {
      found++;
      expect(inGroup.some((name) => m[1].startsWith(name))).toBe(true);
    }
  }
  expect(found).toBeGreaterThanOrEqual(5);
});

test("each row says that its thing works", async () => {
  await open({
    "/api/pulse/devices": { devices: [{ id: "1", label: "iPhone", expires_at: "2999-01-01T00:00:00Z" }] },
    "/api/remote-mcp": { ...REMOTE, clients: [{ id: "c", name: "Grok", kind: "token" }], webhooks: [HOOK] },
  });
  await eventually(() => expect(readings()).toEqual({
    Calls: ["ChatGPT plan", "ok"],
    "Calls from owners": ["08:00 to 22:00", "ok"],
    "Paired devices": ["1 device", null],
    "Connected apps": ["1 app", "ok"],
    "Alerts to apps": ["1 webhook", "ok"],
  }));
});

test("each row says that its thing is not set up", async () => {
  setState({ owners: { list: [{ ...OWNER, call_level: "never" }], loaded: true } });
  await open({ "/api/voice/status": { ...VOICE, default: "" }, "/api/remote-mcp": { configured: false } });
  await eventually(() => expect(readings()).toEqual({
    Calls: ["Connect a plan", "muted"],
    "Calls from owners": ["No one", "muted"],
    "Paired devices": ["None", null],
    "Connected apps": ["Not set up", "muted"],
    "Alerts to apps": ["Not set up", "muted"],
  }));
  await press("Connected apps:");
  await eventually(() => expect(root.textContent).toContain("Not set up on this server"));
});

test("a failing webhook is red, and remote control off is not green", async () => {
  const webhooks = [HOOK, { ...HOOK, id: "w2", last_at: "2026-12-28T10:00:00Z", last_error: "no answer" }];
  await open({ "/api/remote-mcp": { ...REMOTE, webhooks } });
  await eventually(() => expect(reading("Alerts to apps")).toEqual(["1 failing", "bad"]));
  await eventually(() => expect(reading("Connected apps")).toEqual(["No apps yet", "muted"]));
  render(null, root);
  await open({ "/api/remote-mcp": { ...REMOTE, webhooks, enabled: false, clients: [{ id: "c", name: "Grok" }] } });
  await eventually(() => expect(reading("Alerts to apps")).toEqual(["Off", "muted"]));
  await eventually(() => expect(reading("Connected apps")).toEqual(["Off", "muted"]));
});

test("a row still loading cannot be opened and claims nothing", async () => {
  await open({ "/api/voice/status": undefined, "/api/pulse/devices": undefined, "/api/remote-mcp": undefined });
  for (const [label, [value, tone]] of Object.entries(readings())) {
    expect([label, value, tone]).toEqual([label, "…", null]);
    await eventually(() => expect(button(`${label}: loading`)).toBeTruthy());
  }
});

test("a row whose request failed says so, and its page tells what to do", async () => {
  const down = new Error("boom");
  await open({ "/api/voice/status": down, "/api/pulse/devices": down, "/api/remote-mcp": down });
  await eventually(() => expect(reading("Connected apps")[0]).toBe("Unavailable"));
  for (const [label, [value, tone]] of Object.entries(readings())) {
    expect([label, value]).toEqual([label, "Unavailable"]);
    expect(["muted", null]).toContain(tone);
  }
  await press("Alerts to apps:");
  await eventually(() => expect(root.textContent).toContain("Check the connection and try again."));
});

const fields = () => root.all((n) => n.localName === "input");
const fill = async (label, value) => {
  const wrap = root.all((n) => n.localName === "label" && n.textContent.startsWith(label))[0];
  const input = wrap.all((n) => n.localName === "input")[0];
  input.value = value;
  input.dispatch("input");
  await settle();
};
const submit = async () => { root.all((n) => n.localName === "form")[0].dispatch("submit"); await settle(); };

test("half a header is said and never saved", async () => {
  await open({}, { initialPage: "app-alerts" });
  await press("Add webhook");
  await fill("Name", "Routine");
  await fill("Webhook URL", "https://hooks.example.com/x");
  for (const [name, value] of [["Authorization", ""], ["", "Bearer abc"]]) {
    await fill("Header name", name);
    await fill("Header value", value);
    await eventually(() => expect(root.textContent).toContain("Fill in both, or leave both empty."));
    await submit();
    expect(sent).toEqual([]);
  }
  await fill("Header name", "Authorization");
  await eventually(() => expect(root.textContent).not.toContain("Fill in both"));
  await submit();
  await eventually(() => expect(sent).toMatchObject([{ method: "POST", path: "/api/remote-mcp/webhooks", body: { headers: { Authorization: "Bearer abc" } } }]));
});

test("a secret being typed is masked, and nothing on screen holds it once saved", async () => {
  await open({}, { initialPage: "app-alerts" });
  await press("Add webhook");
  await fill("Name", "Routine");
  await fill("Webhook URL", "https://hooks.example.com/x");
  await fill("Secret", "hmac-secret");
  await fill("Header name", "Authorization");
  await fill("Header value", "Bearer header-secret");
  for (const input of fields().filter((f) => /secret/.test(f.value))) expect(input.type || input.getAttribute("type")).toBe("password");
  await eventually(() => expect(root.textContent).not.toMatch(/hmac-secret|header-secret/));
  await submit();
  await eventually(() => expect(sent).toHaveLength(1));
  await eventually(() => expect(fields()).toEqual([]));
  await eventually(() => expect(root.textContent + JSON.stringify(store.get().toasts ?? [])).not.toMatch(/hmac-secret|header-secret/));
});

// ── What is confirmed is what is done ──────────────────────────────────────

const held = () => { let answer; const promise = new Promise((r) => { answer = r; }); return { promise, answer }; };
const dialog = () => root.all((n) => n.getAttribute("aria-label") === "Confirm the connection")[0];
const APPS = [{ id: "a", name: "Alpha", kind: "token", last_used_at: "2026-12-28T10:00:00Z" }, { id: "b", name: "Beta", kind: "token" }];

test("approving confirms the code that was looked up", async () => {
  onWrite = (_m, _p, body) => (body.confirm ? { client_name: "Alpha" } : { client_name: `App ${body.code}`, redirect_host: "a.example" });
  await open({}, { initialPage: "connected-apps" });
  await fill("Connection code", " AAAA-1111 ");
  await submit();
  await eventually(() => expect(dialog().textContent).toContain("Connect App AAAA-1111?"));
  await press("Connect");
  await eventually(() => expect(sent.map((r) => r.body)).toEqual([{ code: "AAAA-1111" }, { code: "AAAA-1111", confirm: true }]));
  await eventually(() => expect(dialog()).toBeUndefined());
});

test("a code changed while the first is looked up is not answered with the first one's app", async () => {
  const first = held();
  onWrite = (_m, _p, body) => (body.code === "AAAA-1111" ? first.promise : { client_name: "Beta" });
  await open({}, { initialPage: "connected-apps" });
  await fill("Connection code", "AAAA-1111");
  await submit();
  await fill("Connection code", "BBBB-2222");
  first.answer({ client_name: "Alpha" });
  await settle();
  await settle();
  expect(dialog()).toBeUndefined();
  await submit();
  await eventually(() => expect(dialog().textContent).toContain("Connect Beta?"));
  await press("Connect");
  await eventually(() => expect(sent.at(-1).body).toEqual({ code: "BBBB-2222", confirm: true }));
});

test("a double tap on Continue does not connect", async () => {
  onWrite = () => ({ client_name: "Alpha" });
  await open({}, { initialPage: "connected-apps" });
  await fill("Connection code", "AAAA-1111");
  await submit();
  await eventually(() => expect(dialog()).toBeTruthy());
  button("Connect").dispatch("click");
  await settle();
  expect(sent).toHaveLength(1);
});

test("turning remote control off sends it once, whatever the taps, and an older read does not undo it", async () => {
  await open({}, { initialPage: "connected-apps" });
  await eventually(() => expect(button("Remote control")).toBeTruthy());
  const change = held();
  onWrite = () => change.promise;
  await press("Remote control");
  button("Remote control").dispatch("click");
  clock += 1000;
  button("Remote control").dispatch("click");
  await settle();
  expect(sent).toEqual([{ method: "PATCH", path: "/api/remote-mcp", body: { enabled: false } }]);
  expect(off(button("Remote control"))).toBe(true);
  answers["/api/remote-mcp"] = { ...REMOTE, enabled: false };
  change.answer({ ...REMOTE, enabled: false });
  await eventually(() => expect(off(button("Remote control"))).toBe(false));
  // The third tap of a nervous finger, right after the answer.
  expect(sent).toHaveLength(1);
  expect(button("Remote control").getAttribute("aria-checked")).toBe("false");
});

test("the switch goes back when the change fails", async () => {
  await open({}, { initialPage: "connected-apps" });
  await eventually(() => expect(button("Remote control")).toBeTruthy());
  onWrite = () => new Error("no");
  answers["/api/remote-mcp"] = new Error("no");
  await press("Remote control");
  await eventually(() => expect(root.textContent).toContain("Could not refresh"));
  expect(button("Remote control").getAttribute("aria-checked")).toBe("true");
});

test("a read that left before a change does not bring back what it removed", async () => {
  const slow = held();
  await open({ "/api/remote-mcp": { ...REMOTE, clients: APPS } }, { initialPage: "connected-apps" });
  await eventually(() => expect(button("Revoke Alpha")).toBeTruthy());
  // The next poll hangs; the change happens meanwhile.
  const inner = globalThis.fetch;
  let polls = 0;
  globalThis.fetch = (url, init = {}) => (String(url) === "/api/remote-mcp" && (init.method || "GET") === "GET" && polls++ === 0 ? slow.promise : inner(url, init));
  await eventually(() => expect(polls).toBe(1), 200);
  answers["/api/remote-mcp"] = { ...REMOTE, clients: [APPS[1]] };
  await press("Revoke Alpha");
  await eventually(() => expect(button("Revoke Alpha")).toBeUndefined());
  slow.answer(Response.json({ ...REMOTE, clients: APPS }));
  await settle();
  await settle();
  expect(button("Revoke Alpha")).toBeUndefined();
}, 15000);

test("revoking an app revokes that one, and the second tap does not reach the next", async () => {
  await open({ "/api/remote-mcp": { ...REMOTE, clients: APPS } }, { initialPage: "connected-apps" });
  await eventually(() => expect(button("Revoke Alpha")).toBeTruthy());
  onWrite = () => { answers["/api/remote-mcp"] = { ...REMOTE, clients: [APPS[1]] }; return {}; };
  await press("Revoke Alpha");
  await eventually(() => expect(button("Revoke Alpha")).toBeUndefined());
  await eventually(() => expect(off(button("Revoke Beta"))).toBe(false));
  button("Revoke Beta").dispatch("click");
  await settle();
  expect(sent.map((r) => r.path)).toEqual(["/api/remote-mcp/clients/a/revoke"]);
  await press("Revoke Beta");
  expect(sent.map((r) => r.path)).toEqual(["/api/remote-mcp/clients/a/revoke", "/api/remote-mcp/clients/b/revoke"]);
});

// The keyboard and a screen reader click with detail 0, on the button they name.
test("a click with no pointer behind it is never ignored", async () => {
  await open({ "/api/remote-mcp": { ...REMOTE, clients: APPS } }, { initialPage: "connected-apps" });
  await eventually(() => expect(button("Revoke Alpha")).toBeTruthy());
  onWrite = () => { answers["/api/remote-mcp"] = { ...REMOTE, clients: [APPS[1]] }; return {}; };
  await press("Revoke Alpha");
  await eventually(() => expect(off(button("Revoke Beta"))).toBe(false));
  // The layout has just changed, for the switch and for the row alike.
  button("Remote control").dispatch("click", { detail: 1 });
  await settle();
  expect(sent).toHaveLength(1);
  button("Remote control").dispatch("click", { detail: 0 });
  await eventually(() => expect(sent.at(-1)).toMatchObject({ method: "PATCH", body: { enabled: false } }));
  await eventually(() => expect(off(button("Revoke Beta"))).toBe(false));
  button("Revoke Beta").dispatch("click", { detail: 0 });
  await eventually(() => expect(sent.at(-1).path).toBe("/api/remote-mcp/clients/b/revoke"));
});

const WATCH = (id, extra = {}) => ({ id, webhook_id: "w1", events: ["session.done"], client: "Grok", state: "active", ...extra });

test("deleting a watch deletes that one, and the second tap does not reach the next", async () => {
  const [one, two] = [WATCH("r1"), WATCH("r2", { events: ["task.done"] })];
  await open({ "/api/remote-mcp": { ...REMOTE, webhooks: [HOOK], watches: [one, two] } }, { initialPage: "app-alerts" });
  await eventually(() => expect(button("Delete watch Session finished")).toBeTruthy());
  onWrite = () => { answers["/api/remote-mcp"] = { ...REMOTE, webhooks: [HOOK], watches: [two] }; return {}; };
  await press("Delete watch Session finished");
  await eventually(() => expect(button("Delete watch Session finished")).toBeUndefined());
  await eventually(() => expect(off(button("Delete watch Task done"))).toBe(false));
  button("Delete watch Task done").dispatch("click");
  await settle();
  expect(sent.map((r) => [r.method, r.path])).toEqual([["DELETE", "/api/remote-mcp/watches/r1"]]);
});

test("deleting a webhook names its watches, sends them, and asks again when there are others", async () => {
  await open({ "/api/remote-mcp": { ...REMOTE, webhooks: [HOOK], watches: [WATCH("r1")] } }, { initialPage: "app-alerts" });
  await press("Delete Routine");
  await eventually(() => expect(root.textContent).toContain("Delete Routine and its 1 watch?"));
  const confirm = () => buttons().find((b) => b.textContent === "Delete" && b.className.includes("zl-set-dev-go"));
  // The second tap of a double tap is not an answer to a question just shown.
  confirm().dispatch("click");
  await settle();
  expect(sent).toEqual([]);

  onWrite = () => {
    answers["/api/remote-mcp"] = { ...REMOTE, webhooks: [HOOK], watches: [WATCH("r1"), WATCH("r2")] };
    return Object.assign(new Error("other watches"), { status: 409 });
  };
  clock += 1000;
  confirm().dispatch("click");
  await eventually(() => expect(root.textContent).toContain("An app added a watch. Delete Routine and its 2 watches?"));
  expect(sent.map((r) => r.path)).toEqual(["/api/remote-mcp/webhooks/w1?watches=r1"]);

  onWrite = () => { answers["/api/remote-mcp"] = REMOTE; return {}; };
  await eventually(() => expect(off(confirm())).toBe(false));
  clock += 1000;
  confirm().dispatch("click");
  await eventually(() => expect(root.textContent).toContain("No webhooks yet"));
  expect(sent.at(-1).path).toBe("/api/remote-mcp/webhooks/w1?watches=r1,r2");
});

// ── Green only for what is known ───────────────────────────────────────────

test("when the last read fails, the row stops saying what the one before said", async () => {
  await open({ "/api/remote-mcp": { ...REMOTE, clients: APPS, webhooks: [HOOK] } });
  await eventually(() => expect(reading("Connected apps")).toEqual(["2 apps", "ok"]));
  answers["/api/remote-mcp"] = new Error("down");
  await eventually(() => expect(reading("Connected apps")).toEqual(["Unavailable", "muted"]), 200);
  expect(reading("Alerts to apps")).toEqual(["Unavailable", "muted"]);
}, 15000);

test("a delivery is green only once it arrived", async () => {
  const states = { delivered: "ok", sending: "muted", dropped: "warn", failed: "bad" };
  const watches = Object.keys(states).map((s) => WATCH(s, { note: s, state: "fired", last_status: s, last_fired_at: "2026-12-28T10:00:00Z" }));
  await open({ "/api/remote-mcp": { ...REMOTE, webhooks: [{ ...HOOK, last_at: null }], watches } }, { initialPage: "app-alerts" });
  await eventually(() => expect(root.byClass("zl-set-dev")).toHaveLength(5));
  const tone = (row) => row.all((n) => /\bis-(ok|bad|warn|muted)\b/.test(n.className))[0].className.match(/is-(ok|bad|warn|muted)/)[1];
  expect(root.byClass("zl-set-dev").map(tone)).toEqual(["muted", ...Object.values(states)]);
});

test("Calls from owners is green only when one of them can call", async () => {
  const paid = { ...VOICE, default: "", owner_calls_paid_provider: "xai-api", providers: [{ id: "xai-api", state: "ready" }] };
  const say = async (status, owner) => {
    setState({ owners: { list: [{ ...OWNER, ...owner }], loaded: true } });
    await open({ "/api/voice/status": status });
    await eventually(() => expect(button("Calls from owners: loading")).toBeUndefined());
    const got = reading("Calls from owners");
    render(null, root);
    return got;
  };
  expect(await say({ ...VOICE, default: "" })).toEqual(["Connect a plan", "warn"]);
  expect(await say(paid)).toEqual(["Confirm the cost", "warn"]);
  expect(await say(paid, { call_cost_ack_provider: "openai-live-api" })).toEqual(["Confirm the cost", "warn"]);
  expect(await say({ ...paid, providers: [] }, { call_cost_ack_provider: "xai-api" })).toEqual(["Connect a plan", "warn"]);
  expect(await say(paid, { call_cost_ack_provider: "xai-api" })).toEqual(["08:00 to 22:00", "ok"]);
});

// ── Paired devices ─────────────────────────────────────────────────────────

test("a device that could not be revoked goes back alone", async () => {
  const device = (id, label) => ({ id, label, expires_at: "2999-01-01T00:00:00Z" });
  await open({ "/api/pulse/devices": { devices: [device("1", "iPhone"), device("2", "iPad")] } }, { initialPage: "paired-devices" });
  const replies = { 1: held(), 2: held() };
  onWrite = (_m, path) => replies[path.match(/devices\/(\d)/)[1]].promise;
  const go = () => root.byClass("zl-set-dev-go")[0];
  for (const label of ["iPhone", "iPad"]) {
    await press(`Revoke ${label}`);
    await eventually(() => expect(go()).toBeTruthy());
    // Armed is not confirmed: the second tap of a double tap does nothing.
    const before = sent.length;
    go().dispatch("click");
    expect(sent).toHaveLength(before);
    clock += 1000;
    go().dispatch("click");
    await eventually(() => expect(sent).toHaveLength(before + 1));
  }
  replies[2].answer({});
  await settle();
  replies[1].answer(new Error("no"));
  await eventually(() => expect(button("Revoke iPhone")).toBeTruthy());
  expect(button("Revoke iPad")).toBeUndefined();
});
