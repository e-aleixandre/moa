// Run by NextQuestion.test.jsx in a clean process: a question answered over its
// conversation, with the real sheet and the real bar, and what comes after.
import { expect } from "bun:test";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";

installMiniDom();
delete globalThis.document.body; // no portal: the sheet is drawn in place
document.visibilityState = "visible";
globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {} };
globalThis.window = { addEventListener() {}, removeEventListener() {} };
globalThis.CSS = { escape: (s) => s };
let items = [];
globalThis.fetch = async (url, init) => (init?.method === "POST"
  ? new Response(null, { status: 204 })
  : new Response(JSON.stringify(String(url).includes("/for-you") ? { items, news: [] } : { requests: [], checklist: [], scheduled: [] }), { status: 200 }));

const root = document.createElement("div");
const proto = Object.getPrototypeOf(root);
Object.defineProperty(proto, "isConnected", { get() { return root.contains(this); } });
proto.focus = function () { document.activeElement = this; };
document.querySelector = (selector) => root.byClass("composer").find((n) => selector === `textarea[data-composer="${n.getAttribute("data-composer")}"]`) || null;

const { store, setState, updateSession, TASKS_INITIAL } = await import("../../data/store.js");
const { openQuestion } = await import("../../data/for-you.js");
const { NOTICE_MS } = await import("../../data/question-notice.js");
const { useStore } = await import("../../hooks/useStore.js");
const { QuestionSheet } = await import("../../components/ForYou/QuestionSheet.jsx");
const { SessionLiveBar } = await import("./SessionLiveBar.jsx");

// A fake clock. wait(ms) lets the requests answer and then moves it.
let now = 0;
const timers = new Map();
let ids = 0;
globalThis.setTimeout = (fn, ms = 0) => { timers.set(++ids, { fn, at: now + ms }); return ids; };
globalThis.clearTimeout = (id) => timers.delete(id);
globalThis.requestAnimationFrame = (fn) => globalThis.setTimeout(fn, 16);
globalThis.cancelAnimationFrame = globalThis.clearTimeout;
globalThis.setInterval = () => 0;
globalThis.clearInterval = () => {};
const answered = async () => { for (let i = 0; i < 3; i++) await act(async () => { await Bun.sleep(1); }); };
const wait = async (ms) => {
  await answered();
  for (const end = now + ms; now < end;) {
    now = Math.min(end, now + 20);
    act(() => { for (const [id, t] of [...timers]) if (t.at <= now) { timers.delete(id); t.fn(); } });
  }
  await answered();
};

// The conversation as its screens draw it: a command's output takes the place
// of the bar and the composer.
let output = false;
function Conversation() {
  const session = useStore((s) => s.sessions[s.activeSession]);
  if (output) return <pre class="output" />;
  return (
    <>
      <SessionLiveBar session={session} agents={[]} />
      <div class="composer" data-composer={session.id} />
    </>
  );
}
const paint = () => act(() => render(<><button class="door" /><Conversation /><QuestionSheet /></>, root));
const one = (name) => root.byClass(name)[0] || null;
const composer = () => one("composer");
const item = (id, session) => ({ kind: "question", id, session_id: session, async: true, since: "2026-12-23T10:00:00Z", questions: [{ question: `Ship ${id}?`, options: ["Yes", "No"] }] });
const known = (list) => { items = list; act(() => setState({ forYou: { items: list, news: [], loaded: true } })); };
const show = (id) => act(() => setState({ activeSession: id, tileTree: { type: "tile", id: 1, sessionId: id }, focusedTile: 1 }));
const click = (node) => act(async () => { node.dispatch("click"); });
const choose = async () => { await click(root.byClass("dc-option")[0]); await click(one("is-confirm")); };

const start = async (isMobile, ids = ["q1", "q2"]) => {
  output = false;
  act(() => setState({
    isMobile, sessionsLoaded: true, view: null, inboxOpen: false, drawerOpen: false, tasks: { ...TASKS_INITIAL }, nextQuestion: null, openQuestion: null,
    sessions: { s1: { id: "s1", title: "Web", state: "idle", messages: [] }, s2: { id: "s2", title: "Menu", state: "idle", messages: [] } },
  }));
  show("s1");
  known(ids.map((id, i) => item(id, i ? "s2" : "s1")));
  paint();
  await wait(200);
};

for (const phone of [false, true]) {
  // Answered with a command's output in the place of the bar; the other one is
  // answered elsewhere, and the way back finds the conversation whole.
  await start(phone);
  output = true;
  paint();
  act(() => openQuestion("q1", "s1"));
  await wait(200);
  await choose();
  items = [item("q2", "s2")];
  await wait(1000);
  expect(store.get().openQuestion).toBeNull();
  expect(store.get().nextQuestion).toMatchObject({ from: "s1", key: "q2" });
  known([]);
  expect(store.get().nextQuestion).toBeNull();
  output = false;
  paint();
  expect(composer()).toBeTruthy();
  expect(one("zl-live-next")).toBeNull();

  // Gone to another conversation while "Sent" shows: the offer is made with its
  // bar already gone. It ends by its time with the other one still waiting.
  await start(phone);
  act(() => openQuestion("q1", "s1"));
  await wait(200);
  items = [item("q2", "s2")];
  await choose();
  await wait(360);
  show("s2");
  expect(store.get().nextQuestion).toBeNull();
  await wait(100);
  expect([store.get().openQuestion, store.get().nextQuestion?.from]).toEqual([null, "s1"]);
  await wait(NOTICE_MS);
  expect(store.get().nextQuestion).toBeNull();
  known([]);
  show("s1");
  expect(composer()).toBeTruthy();
  expect(one("zl-live-next")).toBeNull();

  // And whatever is left in the store, with nothing waiting nothing is drawn.
  act(() => setState({ nextQuestion: { from: "s1", key: "q2", who: "Menu" } }));
  expect(composer()).toBeTruthy();
  expect(one("zl-live-next")).toBeNull();
  act(() => setState({ nextQuestion: { from: "s1", key: null } }));
  expect(composer()).toBeTruthy();
  expect(one("zl-live-next")).toBeNull();
}

// The row that opened it is gone with the answer: on the desktop the focus goes
// to the composer; on the phone that would bring the keyboard up.
for (const phone of [false, true]) {
  await start(phone);
  act(() => updateSession("s1", { pendingAsk: { id: "q1", async: true, questions: item("q1").questions } }));
  await wait(200);
  await click(one("zl-live-tally"));
  one("zl-pin-act").focus();
  await click(one("zl-pin-act"));
  await wait(200);
  await choose();
  items = [item("q2", "s2")];
  act(() => updateSession("s1", { pendingAsk: null }));
  await wait(1000);
  expect(store.get().openQuestion).toBeNull();
  if (phone) expect(document.activeElement).not.toBe(composer());
  else expect(document.activeElement).toBe(composer());
  // The line is not what has it: that would keep it from going.
  await wait(NOTICE_MS);
  expect(store.get().nextQuestion).toBeNull();
}

// A door that is still there has it back.
await start(false);
one("door").focus();
act(() => openQuestion("q1", "s1"));
await wait(200);
await choose();
await wait(1000);
expect(document.activeElement).toBe(one("door"));
process.exit(0);
