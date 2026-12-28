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
const HOOK = { id: "w1", name: "Routine", host: "hooks.example.com", signed: true, header_names: ["Authorization"] };
const OWNER = { id: "o1", name: "Bistro", call_level: "ring", session_id: "s1" };

let root, uninstall, saved, sent, asked;

beforeEach(() => {
  saved = { fetch: globalThis.fetch, raf: globalThis.requestAnimationFrame, caf: globalThis.cancelAnimationFrame, store: store.get() };
  uninstall = installMiniDom();
  globalThis.requestAnimationFrame ??= (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame ??= (id) => clearTimeout(id);
  setState({ modelCatalog: MODEL_CATALOG_IDLE, owners: { list: [OWNER], loaded: true }, toasts: [] });
  sent = [];
  asked = 0;
});

afterEach(() => {
  render(null, root);
  setState({ modelCatalog: saved.store.modelCatalog, owners: saved.store.owners, toasts: saved.store.toasts });
  globalThis.fetch = saved.fetch;
  globalThis.requestAnimationFrame = saved.raf;
  globalThis.cancelAnimationFrame = saved.caf;
  uninstall();
});

const settle = () => new Promise((r) => setTimeout(r, 40));
// Waits for what the screen should come to say, not for an amount of time.
async function eventually(check) {
  for (let i = 0; ; i++) {
    try { return check(); } catch (error) { if (i === 60) throw error; }
    await settle();
  }
}

// A route is what the GET answers: a body, an Error for a 500, or undefined
// for one that never does.
async function open(routes = {}, props = {}) {
  const answers = { "/api/voice/status": VOICE, "/api/pulse/devices": { devices: [] }, "/api/remote-mcp": REMOTE, "/api/models": [], ...routes };
  globalThis.fetch = (url, init = {}) => {
    const path = String(url);
    const method = init.method || "GET";
    if (method !== "GET") {
      sent.push({ method, path, body: init.body && JSON.parse(init.body) });
      return Promise.resolve(Response.json({}));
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
    if (!found || found.disabled) throw new Error(`no button ${name}: ${buttons().map((x) => x.getAttribute("aria-label") || x.textContent).join(" | ")}`);
    return found;
  });
  b.dispatch("click");
  await settle();
};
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
