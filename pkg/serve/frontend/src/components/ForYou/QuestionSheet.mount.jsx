// Run by QuestionSheet.test.jsx in a clean process: real hooks, a real store.
import { expect } from "bun:test";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";

installMiniDom();
delete globalThis.document.body; // no portal: the sheet is drawn in place
const posts = [];
let items = [];
globalThis.fetch = async (url, init) => {
  if (init?.method === "POST") { posts.push([String(url), JSON.parse(init.body)]); return new Response(null, { status: 204 }); }
  return new Response(JSON.stringify(String(url).includes("/for-you") ? { items, news: [] } : { state: "withdrawn", reason: "Not needed." }), { status: 200 });
};
const { store, setState } = await import("../../data/store.js");
const { closeQuestion, openQuestion } = await import("../../data/for-you.js");
const { pushLayer } = await import("../../data/overlay-layers.js");
const { handleBack } = await import("../../data/native-back.js");
const { QuestionSheet } = await import("./QuestionSheet.jsx");

const item = (id, session, extra = {}) => ({ kind: "question", id, session_id: session, async: true, since: "2026-12-23T10:00:00Z", questions: [{ question: `Ship ${id}?`, options: ["Yes", "No"] }], ...extra });
const ask = (id) => ({ id, async: true, questions: [{ question: `Ship ${id}?`, options: ["Yes", "No"] }] });
const root = document.createElement("div");
// The motion runs ten times faster: these are its real timers, not its pace.
const later = globalThis.setTimeout;
globalThis.setTimeout = (fn, ms = 0, ...args) => later(fn, ms / 10, ...args);
const settle = async (ms = 50) => { await act(async () => { await Bun.sleep(Math.max(5, ms / 10)); }); };
const one = (name) => root.byClass(name)[0] || null;
const tap = async (node) => { await act(async () => { node.dispatch("click"); }); await settle(); };
const known = (list) => { items = list; act(() => setState({ forYou: { items: list, news: [], loaded: true } })); };
const isOpen = () => !!one("dc-sheet") && !one("dc-sheet").className.includes("is-leaving");

act(() => setState({
  isMobile: true, activeSession: "s1", sessionsLoaded: true, view: null, inboxOpen: false,
  sessions: { s1: { id: "s1", title: "Web", state: "idle" }, s2: { id: "s2", title: "Menu", state: "idle" } },
}));
act(() => render(<QuestionSheet />, root));
expect(one("dc-sheet")).toBeNull();

// So new that For you has not read it: the conversation's own is enough. It is
// under the sheet, so there is no link to it.
act(() => setState((s) => ({ sessions: { ...s.sessions, s1: { ...s.sessions.s1, pendingAsk: ask("q1") } } })));
act(() => openQuestion("q1", "s1"));
await settle();
expect(one("dc-question").textContent).toBe("Ship q1?");
expect(one("dc-session")).toBeNull();

// Answered: it goes by itself and the place never changed.
known([item("q1", "s1")]);
await tap(root.byClass("dc-option")[1]);
expect(posts).toEqual([]);
await tap(one("is-confirm"));
expect(posts).toEqual([["/api/sessions/s1/ask", { id: "q1", answers: ["No"] }]]);
items = [];
await settle(500);
expect(store.get().openQuestion).toBeNull();
expect(isOpen()).toBe(false);
expect([store.get().view, store.get().activeSession]).toEqual([null, "s1"]);
expect(store.get().forYou.items).toEqual([]);
await settle(400);

// A question of another session, opened from its owner's conversation: the link
// leads there and leaves the question.
known([item("q2", "s2")]);
act(() => openQuestion("q2", "s1"));
await settle();
await tap(one("dc-session"));
expect(store.get().activeSession).toBe("s2");
expect(store.get().openQuestion).toBeNull();
await settle(400);

// A notification takes the user elsewhere: the question does not follow.
act(() => openQuestion("q2", "s2"));
await settle();
expect(isOpen()).toBe(true);
await act(async () => { setState({ activeSession: "s1" }); });
await settle();
expect(store.get().openQuestion).toBeNull();
await settle(400);

// The tap that opens it can also move the focus to its pane.
await act(async () => { openQuestion("q2", "s2"); setState({ activeSession: "s2" }); });
await settle();
expect(isOpen()).toBe(true);
// Android's Back closes it before anything under it.
const under = [];
let handled = false;
await act(async () => { handled = handleBack({ escape: () => { closeQuestion(); return {}; }, actions: { updateSession: () => under.push(1) } }); });
expect([handled, under]).toEqual([true, []]);
await settle(400);
expect(one("dc-sheet")).toBeNull();

// Answered with others waiting: back in the conversation, and the next one is
// offered there. Closing without an answer offers nothing.
expect(store.get().nextQuestion ?? null).toBeNull();
known([item("q5", "s2"), item("q6", "s1")]);
act(() => openQuestion("q5", "s2"));
await settle();
await tap(root.byClass("dc-option")[0]);
await tap(one("is-confirm"));
items = [item("q6", "s1")];
await settle(500);
expect(store.get().openQuestion).toBeNull();
expect(store.get().nextQuestion).toMatchObject({ from: "s2", key: "q6", who: "Web" });
// The next one is answered the same way, back in the same conversation, and
// with nothing else waiting nothing is offered.
await settle(400);
posts.length = 0;
act(() => openQuestion("q6", "s2"));
await settle();
expect(one("dc-question").textContent).toBe("Ship q6?");
expect(root.byClass("dc-option").some((n) => n.className.includes("is-on"))).toBe(false);
await tap(root.byClass("dc-option")[1]);
await tap(one("is-confirm"));
items = [];
await settle(500);
expect(posts).toEqual([["/api/sessions/s1/ask", { id: "q6", answers: ["No"] }]]);
expect([store.get().openQuestion, store.get().nextQuestion, store.get().activeSession]).toEqual([null, null, "s2"]);
await settle(400);

// It closes elsewhere while it is read: it says how, and leads out.
known([item("q3", "s2")]);
act(() => openQuestion("q3", "s2"));
await settle();
known([]);
await settle(20);
expect(root.textContent).toContain("withdrew this question: Not needed.");
await tap(one("dc-foot").byClass("is-primary")[0]);
expect(store.get().openQuestion).toBeNull();
await settle(400);

// On the desktop the letters answer, whatever was open under the question.
const keys = new Set();
globalThis.window = { addEventListener: (type, fn) => type === "keydown" && keys.add(fn), removeEventListener: (type, fn) => keys.delete(fn) };
const press = async (key, init = {}) => { await act(async () => { for (const fn of [...keys]) fn({ key, target: root, preventDefault() {}, ...init }); }); };
const chosen = () => root.byClass("dc-option").findIndex((n) => n.className.includes("is-on"));
const closeDrawer = pushLayer("artifacts");
act(() => setState({ isMobile: false }));
known([item("q7", "s2")]);
act(() => openQuestion("q7", "s2"));
await settle(50);
await press("b");
expect(chosen()).toBe(1);
await press("c"); // the user's own words
expect(chosen()).toBe(2);
await press("a");
expect(chosen()).toBe(0);
// Something over the question takes them.
const closeViewer = pushLayer("viewer");
await press("b");
await press("Enter", { ctrlKey: true });
expect(chosen()).toBe(0);
closeViewer();
posts.length = 0;
await press("Enter", { ctrlKey: true });
await settle();
expect(posts).toEqual([["/api/sessions/s2/ask", { id: "q7", answers: ["Yes"] }]]);
await settle(500);
known([]);
await settle(500);

// In the talk beside the question no key answers it; Escape only closes it.
globalThis.window.innerWidth = 1440;
known([item("q8", "s2", { requires_tap: true })]);
act(() => openQuestion("q8", "s2"));
await settle();
await press("a");
await tap(one("is-ask"));
const field = one("dc-panel").byClass("dc-field")[0];
const touch = (node) => act(async () => { node.dispatch("pointerdown"); });
await touch(field);
posts.length = 0;
await press("Enter", { ctrlKey: true, shiftKey: true, target: field });
await press("Enter", { metaKey: true, target: root }); // focus lost to the page
await press("b");
expect(posts).toEqual([]);
expect(chosen()).toBe(0);
let stopped = 0;
const escape = () => press("Escape", { stopPropagation: () => { stopped++; } });
await escape();
await settle();
expect(one("dc-panel")).toBeNull();
expect(stopped).toBe(1);
expect(isOpen()).toBe(true);
await press("b");
expect(chosen()).toBe(1);
act(() => closeQuestion());
await settle(500);
closeDrawer();

// The talk over the question: the same step back.
act(() => setState({ isMobile: true }));
act(() => openQuestion("q8", "s2"));
await settle();
await tap(one("is-ask"));
expect(one("dc-talkpage")).not.toBeNull();
await escape();
await settle(500);
expect(one("dc-talkpage")).toBeNull();
expect(stopped).toBe(2);
expect(isOpen()).toBe(true);
act(() => closeQuestion());
await settle(500);

// A session's question its owner has: once the owner took it to the user, Ask
// leads to that one, in the same sheet; until then there is no Ask.
const held = { ...ask("h1"), with_owner: "Norte" };
const hold = (extra) => act(() => setState((s) => ({ sessions: { ...s.sessions, s1: { ...s.sessions.s1, pendingAsk: { ...held, ...extra } } } })));
hold({});
known([]);
act(() => openQuestion("h1", "s1", { talk: true })); // as its line in the chat does
await settle();
expect(one("dc-question").textContent).toBe("Ship h1?");
expect(one("is-ask")).toBeNull();
expect(one("dc-talkpage")).toBeNull();
hold({ raised: true });
known([item("o1", "s2", { original: { id: "h1", session_id: "s1", questions: ["Ship h1?"] } })]);
await settle();
posts.length = 0;
await tap(one("is-ask"));
expect(store.get().openQuestion).toEqual({ key: "o1", from: "s1", talk: true });
expect(root.byClass("dc-sheet").length).toBe(1);
expect(one("dc-question").textContent).toBe("Ship o1?");
expect(one("dc-talkpage")).not.toBeNull();
expect(posts).toEqual([]);
act(() => render(null, root));
process.exit(0);
