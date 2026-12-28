// Run by Offline.test.js in a clean process: the real screens and composer,
// with their real hooks, while the connection comes and goes.
import { expect } from "bun:test";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../../testing/mini-dom.js";

installMiniDom();
document.addEventListener = () => {};
document.removeEventListener = () => {};
document.activeElement = document.body;
document.visibilityState = "visible";
globalThis.visualViewport = { height: 844, offsetTop: 0, scale: 1, addEventListener() {}, removeEventListener() {} };
globalThis.window = Object.assign(globalThis, { innerWidth: 390, innerHeight: 844, addEventListener() {}, removeEventListener() {} });
globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {} };
globalThis.requestAnimationFrame = (fn) => setTimeout(fn, 1);
globalThis.cancelAnimationFrame = clearTimeout;
globalThis.fetch = async () => Response.json({ transcribe: true });
globalThis.AudioContext = class { resume() { return Promise.resolve(); } close() { return Promise.resolve(); } };
navigator.mediaDevices = { getUserMedia: async () => ({ getTracks: () => [{ stop() {} }] }) };
globalThis.MediaRecorder = class {
  start() { this.state = "recording"; }
  stop() { this.state = "inactive"; this.ondataavailable?.({ data: new Blob([new Uint8Array(4096)], { type: "audio/webm" }) }); this.onstop?.(); }
};

const { setState, store } = await import("../../../data/store.js");
const { editUnsent } = await import("../../../data/unsent.js");
const { Composer } = await import("../../Composer/Composer.jsx");
const { UnsentMessages } = await import("../../../components/UnsentMessages/UnsentMessages.jsx");
const { MobileSubagentView } = await import("./MobileSubagentView.jsx");
const { SubagentView } = await import("../../SubagentView/SubagentView.jsx");
globalThis.setInterval = () => 0;
globalThis.clearInterval = () => {};

const root = document.createElement("div");
const box = () => root.byClass("zl-ta").find((n) => n.localName === "textarea");
const link = (phase) => act(() => setState({ link: phase && { phase, since: Date.now() } }));
const running = { jobId: "j1", task: "Check the menu", title: "Check the menu", status: "running", async: true, startedAtMs: Date.now(), messages: [] };
const session = { id: "s1", title: "Bookings", state: "idle", messages: [{ role: "user", _msg_id: "u1", content: [{ type: "text", text: "Hi" }] }], subagents: { j1: running }, historyHydrated: true };
act(() => setState({ isMobile: true, sessionsLoaded: true, activeSession: "s1", view: null, sessions: { s1: session } }));

// A running delegation opens, and says the connection when it is gone.
for (const View of [MobileSubagentView, SubagentView]) {
  act(() => render(h(View, { session, jobId: "j1", onBack() {} }), root));
  expect(box()).toBeTruthy();
  expect(root.byClass("zl-link")).toHaveLength(0);
  link("offline");
  expect(root.byClass("zl-link-t")[0].textContent).toBe("No connection");
  link(null);
  expect(root.byClass("zl-link")).toHaveLength(0);
  act(() => render(null, root));
}

// Edit moves the message into the draft whole, or not at all.
const photo = (name) => ({ name, mime: "image/png", data: "AAAA", size: 3, isImage: true });
const element = { selector: "#menu", url: "http://localhost:3000/", tag: "div" };
const entry = (id, over = {}, draft = {}) => ({ id, steerId: `s-${id}`, sessionId: "s1", text: `Words of ${id}`, attachments: [], at: 1, state: "failed", saved: true, ...over, draft: { text: `Words of ${id}`, mentions: [], quotes: [], previewRef: null, ...draft } });
act(() => render(
  <div>
    <UnsentMessages session={session} render={() => null} />
    <Composer sessionId="s1" session={session} />
  </div>,
  root,
));
const chips = () => root.byClass("attach-chip").length;
const left = () => store.get().unsent.map((e) => e.id);
const edit = (e) => { act(() => setState((s) => ({ unsent: [...s.unsent.filter((x) => x.id !== e.id), e] }))); act(() => editUnsent(e.id)); };

edit(entry("seven", { attachments: Array.from({ length: 7 }, (_, i) => photo(`draft${i}.png`)) }));
expect(left()).toEqual([]);
expect(box().value).toBe("Words of seven");
const seven = chips();
expect(seven).toBeGreaterThan(0);

edit(entry("two", { attachments: [photo("a.png"), photo("b.png")] }));
expect(left()).toEqual(["two"]);
expect(box().value).toBe("Words of seven");
expect(chips()).toBe(seven);
expect(root.byClass("unsent-note").map((n) => n.textContent)).toEqual(["It doesn’t fit in your draft. Send that first."]);
act(() => setState({ unsent: [] }));

// An eighth still fits; then the picked element, of which a draft holds one.
edit(entry("one", { attachments: [photo("c.png")] }, { previewRef: element }));
expect(left()).toEqual([]);
expect(box().value).toContain("Words of one");
expect(store.get().previewRefs.s1).toEqual(element);
edit(entry("element", {}, { previewRef: { ...element, selector: "#other" } }));
expect(left()).toEqual(["element"]);
expect(store.get().previewRefs.s1).toEqual(element);
act(() => setState({ unsent: [] }));

// And the quotes, of which it holds six.
const quotes = (n, from) => Array.from({ length: n }, (_, i) => ({ kind: "selection", text: `quote ${from}${i}`, author: "moa", msgId: `q${from}${i}` }));
edit(entry("quotes", {}, { quotes: quotes(5, "a") }));
expect(left()).toEqual([]);
edit(entry("more", {}, { quotes: quotes(2, "b") }));
expect(left()).toEqual(["more"]);
expect(store.get().quoteDrafts.s1).toHaveLength(5);
act(() => { setState({ unsent: [], quoteDrafts: {} }); });

// A mention of the draft keeps its target: two sessions can share a title.
const type = (text) => act(() => { box().value = text; box().dispatch("input"); });
const mention = (id) => ({ mentions: [{ kind: "session", label: "Twin", id }] });
type("");
edit(entry("first", {}, { text: "Ask @Twin", ...mention("a") }));
expect(left()).toEqual([]);
edit(entry("same", {}, { text: "Again @Twin", ...mention("a") }));
expect(left()).toEqual([]);
edit(entry("other", {}, { text: "Tell @Twin", ...mention("b") }));
expect(left()).toEqual(["other"]);
expect(box().value).not.toContain("Tell");
type("Nobody now");
edit(entry("other", {}, { text: "Tell @Twin", ...mention("b") }));
expect(left()).toEqual([]);

// Edit during another send waits for it, whether it goes out or not: what the
// send clears on its way out must not take the photo along.
const pause = (ms = 30) => act(() => new Promise((r) => setTimeout(r, ms)));
const clear = () => { while (root.byClass("attach-chip-remove").length) act(() => root.byClass("attach-chip-remove")[0].dispatch("click")); type(""); };
for (const outcome of ["sent", "refused", "unanswered"]) {
  clear();
  act(() => setState({ unsent: [], previewRefs: {}, quoteDrafts: {} }));
  let answer;
  globalThis.fetch = (path) => (path.endsWith("/send") ? new Promise((yes, no) => { answer = () => {
    if (outcome === "sent") yes(Response.json({ action: "send" }, { status: 202 }));
    else if (outcome === "refused") yes(new Response("queue full", { status: 503 }));
    else no(new TypeError("Failed to fetch"));
  }; }) : Promise.resolve(Response.json({})));
  type("Another message");
  act(() => root.byClass("zl-send")[0].dispatch("keydown", { key: "Enter" }));
  await pause();
  expect(answer).toBeTruthy();
  edit(entry("photo", { text: "", attachments: [photo("kept.png")] }, { text: "" }));
  expect([left(), chips()]).toEqual([["photo"], 0]);
  answer();
  await pause();
  expect(left()).not.toContain("photo");
  expect([outcome, chips()]).toEqual([outcome, 1]);
  expect(box().value).toBe(outcome === "refused" ? "Another message" : "");
}

// The same with a voice message, which empties the box at once and puts its
// own files back when it fails.
clear();
act(() => setState({ unsent: [] }));
let failVoice;
globalThis.fetch = (path) => (path.endsWith("/voice-send")
  ? new Promise((yes) => { failVoice = () => yes(new Response("not understood", { status: 422 })); })
  : Promise.resolve(Response.json({})));
act(() => root.byClass("zl-mic")[0].dispatch("click"));
await pause(600); // a shorter recording is a slip
act(() => root.byClass("zl-dictation-send")[0].dispatch("click"));
await pause();
expect(failVoice).toBeTruthy();
edit(entry("photo", { text: "", attachments: [photo("kept.png")] }, { text: "" }));
expect([left(), chips()]).toEqual([["photo"], 0]);
failVoice();
await pause();
expect([left(), chips()]).toEqual([[], 1]);

// One sent or taken from elsewhere while Edit waited is not brought back.
clear();
act(() => setState({ unsent: [], composerDrops: { s1: { id: "late", unsentId: "gone", text: "Already sent", attachments: [photo("gone.png")] } } }));
expect([box().value, chips()]).toEqual(["", 0]);
process.exit(0);
