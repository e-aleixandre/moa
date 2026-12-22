// The Hooks screen with its real hooks, store and requests, against a server
// kept in memory. Run by EventHooks.test.js in a process of its own.
import { expect } from "bun:test";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";

installMiniDom();
globalThis.location = { origin: "https://moa.test", search: "", pathname: "/" };
let clipboard = null;
let allowClipboard = true;
globalThis.ClipboardItem = class { constructor(items) { this.items = items; } };
Object.defineProperty(globalThis, "navigator", { configurable: true, value: { clipboard: {
  async write([item]) {
    if (!allowClipboard) throw new Error("denied");
    clipboard = await (await item.items["text/plain"]).text();
  },
} } });

const server = { public_url: "", hooks: [] };
const secrets = {};
const requests = [];
let revision = 0;
let refuse = null;
const answer = (status, body) => new Response(typeof body === "string" ? body : JSON.stringify(body), { status });
globalThis.fetch = async (path, { method, body } = {}) => {
  const data = body ? JSON.parse(body) : undefined;
  requests.push({ method, path, data });
  if (path.startsWith("/api/events/")) return answer(200, { id: "ev_1", state: "routed" });
  if (!path.startsWith("/api/event-hooks")) return answer(200, []);
  if (refuse && method !== "GET") { const r = refuse; refuse = null; return answer(...r); }
  const [, name, verb] = path.match(/^\/api\/event-hooks(?:\/([^/?]+))?(?:\/([a-z]+))?/);
  const hook = server.hooks.find((h) => h.name === name);
  if (verb === "url") return answer(200, { path: `/hooks/${name}/${secrets[name]}` });
  if (verb === "rotate") secrets[name] += "-new";
  if (method === "POST" && !name) {
    server.hooks.push({ when_none: "inbox", when_many: "inbox", create: {}, rate: 10, autorun: false, ...data, revision: `r${++revision}` });
    secrets[data.name] = "s3cr3t";
  }
  if (method === "PATCH" && name) {
    const { revision: seen, ...patch } = data;
    expect(seen).toBe(hook.revision);
    Object.assign(hook, patch, { problem: patch.target ? undefined : hook.problem, revision: `r${++revision}` });
  }
  if (method === "PATCH" && !name) server.public_url = data.public_url;
  if (method === "DELETE") server.hooks = server.hooks.filter((h) => h !== hook);
  return answer(200, structuredClone(server));
};

const { store, setState } = await import("../../data/store.js");
const { closeEventHooks, openEventHooks } = await import("../../data/event-hooks.js");
const { subscribeToasts } = await import("../../data/notifications.js");
let toasts = [];
subscribeToasts((list) => { toasts = list; });
const { routeEventToOwner } = await import("../../data/events.js");
const { EventHooks } = await import("./EventHooks.jsx");

setState({ owners: { ...store.get().owners, loaded: true, list: [
  { id: "own_1", name: "Bakery", root: "/w/bakery", session_id: "s1" },
  { id: "own_2", name: "Bookshop", root: "/w/bookshop", session_id: "s2" },
] } });

const root = document.createElement("div");
const settle = () => act(async () => { for (let i = 0; i < 12; i++) await new Promise((r) => setTimeout(r)); });
const show = async (at) => {
  act(() => render(null, root));
  openEventHooks(at);
  act(() => render(<EventHooks at={store.get().hooksAt} />, root));
  await settle();
};
const buttons = () => root.all((n) => n.localName === "button");
const button = (text) => {
  const found = buttons().find((n) => (n.getAttribute("aria-label") || n.textContent).startsWith(text));
  if (!found) throw new Error(`no button "${text}" in: ${root.textContent}`);
  return found;
};
const click = async (text) => { act(() => button(text).dispatch("click")); await settle(); };
const type = async (label, value) => {
  const input = root.all((n) => n.localName === "input" && n.getAttribute("aria-label") === label)[0];
  input.value = value;
  act(() => input.dispatch("input"));
  await settle();
  return input;
};
const last = (method) => requests.filter((r) => r.method === method).at(-1);

// ── Empty, then add ──
await show();
expect(root.textContent).toContain("Let other services send events to moa");
await click("Add a hook");
await type("Name", "orders");
expect(root.textContent).not.toContain("When an event arrives"); // nothing to say before a destination
await click("Choose a destination");
await click("Bakery");
await click("Start on its own");
expect(root.textContent).not.toContain("Limit per hour"); // an owner has no limit
act(() => root.all((n) => n.localName === "form")[0].dispatch("submit"));
await settle();
expect(last("POST").data).toMatchObject({ name: "orders", target: { kind: "owner", id: "own_1" }, autorun: true });
expect(root.textContent).toContain("Copy this URL and paste it");

// ── The secret goes to the clipboard and nowhere else ──
await click("Copy URL");
expect(clipboard).toBe("https://moa.test/hooks/orders/s3cr3t");
expect(root.textContent).not.toContain("s3cr3t");
expect(JSON.stringify(store.get().eventHooks)).not.toContain("s3cr3t");

// ── Only what applies to the destination ──
await click("Bakery");
await click("Folder");
await click("bakery");
expect(root.textContent).toContain("If no session is open");
expect(root.textContent).toContain("Limit per hour");
expect(root.textContent).not.toContain("Skip permissions");
await click("Open a new one");
expect(last("PATCH").data).toMatchObject({ when_none: "create" });
expect(root.textContent).toContain("Skip permissions");
const rate = await type("Limit per hour", "0");
act(() => rate.dispatch("blur"));
await settle();
expect(server.hooks[0].rate).toBe(10);
const again = await type("Limit per hour", "25");
act(() => again.dispatch("blur"));
await settle();
expect(server.hooks[0].rate).toBe(25);

// ── A new URL asks first ──
await click("Back");
await click("orders");
let posts = requests.length;
await click("Replace URL…");
expect(requests.length).toBe(posts);
expect(root.textContent).toContain("Replace this URL?");
await click("Replace URL");
expect(root.textContent).toContain("The old URL no longer works");
// A browser that refuses the clipboard gets the URL to copy by hand.
allowClipboard = false;
await click("Copy URL");
expect(root.textContent).toContain("https://moa.test/hooks/orders/s3cr3t-new");
allowClipboard = true;

// ── A broken hook is fixed from the list ──
server.hooks[0].problem = "owner_missing";
server.hooks[0].target = { kind: "owner", name: "Old Bakery" };
await show();
expect(root.textContent).toContain("There is no owner called Old Bakery");
await click("Fix orders");
await click("Bookshop");
expect(last("PATCH").data.target).toMatchObject({ kind: "owner", id: "own_2" });
expect(root.textContent).not.toContain("Old Bakery");

// ── An edit over newer settings is refused and the list read again ──
await click("orders");
refuse = [409, "this hook changed somewhere else; check it and try again"];
await click("Start on its own");
expect(last("GET").path).toBe("/api/event-hooks");
expect(toasts.at(-1).detail).toContain("changed somewhere else");

// ── From a waiting event: the hook first, then the event ──
posts = requests.length;
await act(() => routeEventToOwner("ev_1", "own_1", store.get().eventHooks.hooks[0]));
const sent = requests.slice(posts).filter((r) => r.method !== "GET");
expect(sent.map((r) => r.path)).toEqual(["/api/event-hooks/orders", "/api/events/ev_1/route"]);
refuse = [500, "could not read or save moa's settings"];
posts = requests.length;
await routeEventToOwner("ev_1", "own_1", store.get().eventHooks.hooks[0]).then(() => { throw new Error("sent anyway"); }, () => {});
expect(requests.slice(posts).some((r) => r.path.endsWith("/route"))).toBe(false);

// ── Deleting asks first and goes back to the list ──
await show({ page: "hook", name: "orders" });
await click("Delete hook");
expect(server.hooks).toHaveLength(1);
expect(root.textContent).toContain("The events you already have are kept");
await click("Delete");
expect(server.hooks).toHaveLength(0);
expect(root.textContent).toContain("Let other services send events to moa");

closeEventHooks();
act(() => render(null, root));
process.exit(0);
