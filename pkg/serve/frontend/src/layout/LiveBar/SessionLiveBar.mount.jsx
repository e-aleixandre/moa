// Run by SessionLiveBar.test.jsx in a clean process: real hooks, a fake clock.
import { expect } from "bun:test";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";

installMiniDom();
document.visibilityState = "visible";
const kept = new Map();
globalThis.localStorage = { getItem: (k) => kept.get(k) ?? null, setItem: (k, v) => kept.set(k, v), removeItem: (k) => kept.delete(k) };
globalThis.fetch = async () => new Response(JSON.stringify({ requests: [], checklist: [], scheduled: [] }), { status: 200 });

const { store, setState, updateSession, TASKS_INITIAL } = await import("../../data/store.js");
const { noteContact } = await import("../../data/connection.js");
const { offerNextQuestion } = await import("../../data/next-question.js");
const { SessionLiveBar } = await import("./SessionLiveBar.jsx");
const { getToasts } = await import("../../data/notifications.js");
const { AFTER_HOLD_MS, NOTICE_MS, __resetQuestionNoticesForTests } = await import("../../data/question-notice.js");

let now = 1_000_000;
const timers = new Map();
globalThis.setTimeout = (fn, delay = 0) => { timers.set(fn, now + delay); return fn; };
globalThis.clearTimeout = (id) => timers.delete(id);
globalThis.requestAnimationFrame = (fn) => globalThis.setTimeout(fn, 16);
globalThis.cancelAnimationFrame = globalThis.clearTimeout;
globalThis.setInterval = () => 0;
globalThis.clearInterval = () => {};
const advance = (ms) => {
  now += ms;
  act(() => { for (const [fn, at] of [...timers]) if (at <= now) { timers.delete(fn); fn(); } });
};

const root = document.createElement("div");
const opened = [];
const paint = (props = {}) => act(() => {
  const session = store.get().sessions.s1;
  render(
    <SessionLiveBar
      session={session}
      agents={props.agents || []}
      phone={!!props.phone}
      forceCompact={!!props.keyboard}
      open={!!session.dockOpen}
      onToggle={(next) => updateSession("s1", { dockOpen: next })}
      onOpenTask={(id) => opened.push(id)}
    />,
    root,
  );
});
const one = (name) => root.byClass(name)[0] || null;
const tap = (node, props) => { act(() => node.dispatch("click")); paint(props); };
const ask = (id, extra = {}) => ({ id, async: true, requires_tap: true, questions: [{ question: `Ship ${id}?`, options: ["Yes", "No"] }], ...extra });
const set = (patch, props) => { act(() => updateSession("s1", patch)); paint(props); };
const titles = () => root.byClass("zl-group").map((n) => n.childNodes[0].textContent);

// There is no server here: what the bar says about the connection is not its test.
store.subscribe(() => { if (store.get().link) noteContact(); });

act(() => setState({
  isMobile: true, activeSession: "s1", sessionsLoaded: true, view: null, drawerOpen: false,
  sessions: { s1: { id: "s1", state: "idle", messages: [{ role: "user" }], historyHydrated: true, dockOpen: false } },
  tasks: { ...TASKS_INITIAL },
}));

// Repose: no bar at all.
paint({ phone: true });
expect(one("zl-live")).toBeNull();

// A blocking question keeps its card and never comes here.
set({ pendingAsk: { ...ask("q0"), async: false } }, { phone: true });
expect(one("zl-live-seg")).toBeNull();

// A question arrives while another place covers the conversation: it is
// counted, and its one announcement is not spent on nobody.
act(() => setState({ view: "tasks" }));
set({ pendingAsk: ask("q1") }, { phone: true });
expect(one("zl-live-notice")).toBeNull();
expect(one("is-wait").textContent).toBe("1question");
act(() => setState({ view: null }));
paint({ phone: true });
expect(one("zl-live-notice").textContent).toBe("Ship q1?");
expect(one("zl-live-sr").textContent).toBe("New question: Ship q1?");

// It folds into its count by itself, and opening the conversation again (or
// the app: the mark is on the device) does not announce it twice.
advance(NOTICE_MS + 1);
advance(1000);
expect(one("zl-live-notice")).toBeNull();
expect(one("zl-live-tally").className).toContain("is-waiting");
act(() => render(null, root));
__resetQuestionNoticesForTests();
paint({ phone: true });
expect(one("zl-live-notice")).toBeNull();
expect(one("is-wait")).toBeTruthy();

// Unfold, tap the question, and it opens over the conversation: the bar and
// its panel stay as they were.
const openedQuestion = () => { const q = store.get().openQuestion; act(() => setState({ openQuestion: null })); return q; };
tap(one("zl-live-tally"), { phone: true });
expect(titles()).toEqual(["Asked of you"]);
expect(one("zl-live-panel").textContent).toContain("Only you can answer");
tap(one("is-ask"), { phone: true });
expect(openedQuestion()).toEqual({ key: "q1", from: "s1" });
expect(store.get().view).toBeNull();
expect(one("zl-live-panel")).toBeTruthy();

// Answered with nothing else held: the panel goes and the next question
// arrives folded, not over the conversation.
set({ pendingAsk: null }, { phone: true });
paint({ phone: true });
expect(store.get().sessions.s1.dockOpen).toBe(false);
expect(one("zl-live")).toBeNull();
set({ pendingAsk: ask("q2") }, { phone: true });
expect(one("zl-live-panel")).toBeNull();
expect(one("zl-live-notice").textContent).toBe("Ship q2?");
// Tapping the notice is the direct way in.
tap(one("zl-live-notice"), { phone: true });
expect(openedQuestion()).toEqual({ key: "q2", from: "s1" });
expect(one("zl-live-panel")).toBeNull();
// It has been read: closing it at once does not find it still there.
advance(1000);
paint({ phone: true });
expect(one("zl-live-notice")).toBeNull();

// Another question takes the place of one still being said (a reconnection
// brings only the last): the new one is said too, and folds on its own time.
set({ pendingAsk: ask("q2b") }, { phone: true });
expect(one("zl-live-notice").textContent).toBe("Ship q2b?");
set({ pendingAsk: ask("q2c") }, { phone: true });
paint({ phone: true });
advance(1000);
paint({ phone: true });
expect(one("zl-live-notice").textContent).toBe("Ship q2c?");
expect(one("zl-live-notice").className).not.toContain("is-leaving");
advance(NOTICE_MS + 1);
advance(1000);
expect(one("zl-live-notice")).toBeNull();
act(() => render(null, root));

// A request is completed with a note on the phone: its keyboard does not fold
// the panel nor lose the note, and the composer's still folds it.
{
  const phone = { phone: true }, typing = { phone: true, keyboard: true };
  const request = { id: 9, title: "Send the photos", status: "pending", place: "you", requester_session_id: "s1", created_at: 1 };
  const other = { ...request, id: 10, title: "Confirm the hours" };
  let answered;
  const fetched = globalThis.fetch;
  globalThis.fetch = async (url, init) => {
    if (init?.method === "PATCH") await new Promise((resolve) => { answered = resolve; });
    return new Response(JSON.stringify({ ...request, revision: 1, task: { ...request, revision: 1 }, requests: answered ? [other] : [request, other], checklist: [], scheduled: [] }), { status: 200 });
  };
  act(() => setState((s) => ({ tasks: { ...s.tasks, bySession: { s1: { loaded: true, checklist: [], scheduled: [], requests: [request, other] } } } })));
  set({ pendingAsk: null, dockOpen: true }, phone);
  paint(typing);
  expect(one("zl-live-panel")).toBeNull();
  paint(phone);
  tap(one("zl-pin-act"), phone);
  advance(16);
  paint(typing);
  expect(one("msheet").textContent).toContain("Send the photos");
  const field = one("tk-note-field");
  expect(field).toBeTruthy();
  paint(typing);
  expect(one("tk-note-field")).toBe(field);
  expect(one("zl-live-panel")).toBeTruthy();
  tap(one("tk-note-acts").childNodes[0], typing);
  expect(one("zl-live-panel")).toBeTruthy();
  advance(1000);
  paint(phone);
  expect(one("tk-note-field")).toBeNull();
  paint(typing);
  expect(one("zl-live-panel")).toBeNull();
  // Done is answered after the keyboard has gone: nothing is left behind that
  // would keep the panel open over the composer's keyboard.
  paint(phone);
  tap(one("zl-pin-act"), phone);
  advance(16);
  paint(typing);
  const done = one("tk-note-acts").childNodes[1];
  act(() => done.dispatch("click"));
  for (let i = 0; i < 20 && !answered; i++) await Promise.resolve().then(() => Bun.sleep(1));
  expect(answered).toBeTruthy();
  paint(phone);
  answered();
  for (let i = 0; i < 5; i++) await Bun.sleep(1);
  paint(phone);
  advance(1000);
  paint(phone);
  expect(one("tk-note-field")).toBeNull();
  expect(one("zl-live-panel")).toBeTruthy();
  paint(typing);
  expect(one("zl-live-panel")).toBeNull();
  globalThis.fetch = fetched;
  act(() => { setState({ tasks: { ...TASKS_INITIAL } }); updateSession("s1", { dockOpen: false }); });
  act(() => render(null, root));
}

// A note is lost neither when sending it fails nor to another request's slow
// answer.
{
  const phone = { phone: true };
  const requests = [
    { id: 9, title: "Send the photos", status: "pending", place: "you", revision: 1, created_at: 1, requester_session_id: "s1" },
    { id: 10, title: "Confirm the hours", status: "pending", place: "you", revision: 1, created_at: 1, requester_session_id: "s1" },
  ];
  const patches = []; // { id, body, answer(status) }
  let offline = false;
  const fetched = globalThis.fetch;
  globalThis.fetch = async (url, init) => {
    const id = Number(/tasks\/(\d+)$/.exec(String(url))?.[1]);
    if (id && offline) throw new TypeError("Failed to fetch");
    if (init?.method === "PATCH") {
      const status = await new Promise((answer) => patches.push({ id, body: JSON.parse(init.body), answer }));
      if (status !== 200) return new Response("boom", { status });
    }
    const task = requests.find((r) => r.id === id);
    return new Response(JSON.stringify({ ...task, task, requests, checklist: [], scheduled: [] }), { status: 200 });
  };
  const settle = async () => { for (let i = 0; i < 8; i++) await Bun.sleep(1); paint(phone); };
  const write = (text) => {
    const field = one("tk-note-field");
    field.value = text;
    act(() => field.dispatch("input"));
    paint(phone);
  };
  const press = async () => { act(() => one("tk-note-acts").childNodes[1].dispatch("click")); await settle(); };
  const openNote = async (i) => { tap(root.byClass("zl-pin-act")[i], phone); advance(16); await settle(); };
  act(() => setState((s) => ({ tasks: { ...s.tasks, bySession: { s1: { loaded: true, checklist: [], scheduled: [], requests } } } })));
  set({ pendingAsk: null, dockOpen: true }, phone);

  await openNote(0);
  write("One is missing");
  await press();
  patches[0].answer(500);
  await settle();
  advance(1000);
  expect(one("tk-note-field").value).toBe("One is missing");
  expect(one("tk-note-problem").getAttribute("role")).toBe("alert");
  expect(one("tk-note-problem").textContent).toContain("Your note is still here.");
  // Still no connection.
  offline = true;
  await press();
  advance(1000);
  expect(patches).toHaveLength(1);
  expect(one("tk-note-field").value).toBe("One is missing");
  expect(one("tk-note-problem")).toBeTruthy();
  offline = false;
  await press();
  expect(one("tk-note-problem")).toBeNull();
  expect(patches[1].body).toMatchObject({ status: "done", completion_note: "One is missing" });
  patches[1].answer(200);
  await settle();
  advance(1000);
  paint(phone);
  expect(one("tk-note-field")).toBeNull();

  // Closed while it is being sent, and another one opened: each answer, good
  // or bad, is only about its own request.
  for (const status of [200, 500]) {
    const sent = patches.length;
    await openNote(0);
    await press();
    act(() => one("msheet-x").dispatch("click"));
    paint(phone);
    advance(1000);
    await openNote(1);
    write("Second note");
    patches[sent].answer(status);
    await settle();
    advance(1000);
    paint(phone);
    expect(one("msheet-title").textContent).toBe("Confirm the hours");
    expect(one("tk-note-field").value).toBe("Second note");
    expect(one("tk-note-problem")).toBeNull();
    act(() => one("msheet-x").dispatch("click"));
    paint(phone);
    advance(1000);
  }
  expect(getToasts().map((t) => t.title)).toEqual(["Could not complete “Send the photos”"]);
  globalThis.fetch = fetched;
  act(() => { setState({ tasks: { ...TASKS_INITIAL } }); updateSession("s1", { dockOpen: false, pendingAsk: null }); });
  act(() => render(null, root));
}

// With the panel open the row says the question; the screen reader hears it.
{
  const phone = { phone: true };
  set({ dockOpen: true, pendingAsk: null }, phone);
  const agents = [{ id: "c1", kind: "session", name: "Stock", state: "running", action: "Running" }];
  paint({ ...phone, agents });
  expect(one("zl-live-panel")).toBeTruthy();
  set({ pendingAsk: ask("q2f") }, { ...phone, agents });
  paint({ ...phone, agents });
  expect(one("zl-live-notice")).toBeNull();
  expect(one("zl-live-sr").textContent).toBe("New question: Ship q2f?");
  advance(NOTICE_MS + 1);
  paint({ ...phone, agents });
  expect(one("zl-live-sr").textContent).toBe("");
  set({ dockOpen: false, pendingAsk: null }, phone);
  act(() => render(null, root));
}

// The desktop and a pane open it the same way, folded or not.
act(() => setState({ isMobile: false, view: "grid", tileTree: { type: "tile", id: 1, sessionId: "s1" } }));
set({ pendingAsk: ask("q3") });
tap(one("zl-live-notice"));
expect(openedQuestion()).toEqual({ key: "q3", from: "s1" });
expect(one("zl-live-panel")).toBeNull();
expect(one("is-wait")).toBeTruthy();

// Work left unfolded by the user stays unfolded when a question is answered.
const agents = [{ id: "c1", kind: "session", name: "Stock", state: "running", action: "Running" }];
const tasks = {
  loaded: true, checklist: [],
  requests: [{ id: 7, title: "Photos", status: "pending", created_at: 1 }],
  scheduled: [1, 2, 3, 4, 5].map((id) => ({ id: 10 + id, title: `Run ${id}`, status: "pending", when: { kind: "once", at: Date.now() + id * 3600000 }, next: Date.now() + id * 3600000, schedule_state: "scheduled" })),
};
act(() => setState((s) => ({ tasks: { ...s.tasks, bySession: { s1: tasks } } })));
paint({ agents });
tap(one("zl-live-tally"), { agents });
expect(titles()).toEqual(["Asked of you", "Scheduled", "Sessions"]);
expect(one("zl-pin-more").textContent).toBe("3 more");
tap(one("zl-pin-more"), { agents });
expect(one("zl-pin-more")).toBeNull();
expect(root.byClass("zl-pin-when")).toHaveLength(5);
tap(root.byClass("zl-pin-row").find((n) => n.textContent.includes("Run 1")), { agents });
expect(opened).toEqual([11]);
set({ pendingAsk: null }, { agents });
expect(store.get().sessions.s1.dockOpen).toBe(true);
expect(one("zl-live-tally").getAttribute("aria-label")).toMatch(/^1 request, next scheduled run in .*, 1 in the background, collapse$/);

// With a brief or without one, it is the same way in.
set({ pendingAsk: ask("q4", { questions: [{ question: "Which?", case: { facts: [] } }] }) }, { agents });
tap(one("is-ask"), { agents });
expect(openedQuestion()).toEqual({ key: "q4", from: "s1" });
expect(store.get().view).toBe("grid");
// Back from an answer: what else waits is said once in the sentence's place,
// even with nothing else in the bar, and goes by itself.
const waitingItem = (id, session = "s2", extra = {}) => ({ kind: "question", id, async: true, session_id: session, questions: [{ question: `Ship ${id}?` }], ...extra });
const rowOf = (item) => ({ item, session: "Menu", owner: null });
const offer = (items, props) => { act(() => { setState((s) => ({ forYou: { ...s.forYou, items } })); offerNextQuestion("s1", items.map(rowOf)); }); paint(props); };
act(() => { setState({ view: null, isMobile: true, openQuestion: null, tasks: { ...TASKS_INITIAL } }); });
set({ pendingAsk: null, dockOpen: false }, { phone: true });
advance(1000); paint({ phone: true });
expect(one("zl-live")).toBeNull();
offer([waitingItem("n1"), waitingItem("n2")], { phone: true });
expect(one("zl-live-next-n").textContent).toBe("2");
expect(one("zl-live-next-go").textContent).toBe("NextShip n1?Menu");

// A newer one arrives, there or here: the line does not change, and the one of
// this conversation is counted at once but waits its turn to be said.
act(() => setState((s) => ({ forYou: { ...s.forYou, items: [waitingItem("n0"), ...s.forYou.items] } })));
set({ pendingAsk: ask("q9") }, { phone: true });
expect(one("zl-live-next-go").textContent).toBe("NextShip n1?Menu");
expect(one("zl-live-next-n").textContent).toBe("3");
expect(one("zl-live-notice")).toBeNull();
expect(one("is-wait")).toBeTruthy();
expect(store.get().openQuestion).toBeNull();
advance(NOTICE_MS + 1); paint({ phone: true });
advance(1000); paint({ phone: true });
expect(one("zl-live-next")).toBeNull();
expect(one("zl-live-notice").textContent).toBe("Ship q9?");
set({ pendingAsk: null }, { phone: true });

// The keyboard coming up on the way back neither takes it away nor sends it
// anywhere else, and one answered elsewhere only corrects the number.
offer([waitingItem("n1"), waitingItem("n2")], { phone: true });
paint({ phone: true, keyboard: true });
expect(one("zl-live-slot").byClass("zl-live-next-go")).toHaveLength(1);
expect(one("zl-live-panel")).toBeNull();
act(() => setState((s) => ({ forYou: { ...s.forYou, items: [waitingItem("n1")] } })));
paint({ phone: true });
expect([one("zl-live-next-n").textContent, one("zl-live-next-go").textContent]).toEqual(["1", "NextShip n1?Menu"]);

// Next opens it over this same conversation; the count leads to the list.
offer([waitingItem("n1")], { phone: true });
tap(one("zl-live-next-go"), { phone: true });
expect(openedQuestion()).toEqual({ key: "n1", from: "s1" });
expect([store.get().nextQuestion, store.get().view]).toEqual([null, null]);
offer([waitingItem("n1")], { phone: true });
tap(one("zl-live-next-all"), { phone: true });
expect(store.get().view).toBe("foryou");
act(() => setState({ view: null }));

// Replaced by the agent, the line says the question it opens now, never the
// one it was; and it still goes on its own time.
offer([waitingItem("n1"), waitingItem("n2")], { phone: true });
advance(NOTICE_MS - 1000);
act(() => setState((s) => ({ forYou: { ...s.forYou, items: [waitingItem("n3", "s2", { replaces: ["n1"] }), waitingItem("n2")] } })));
paint({ phone: true });
expect([one("zl-live-next-go").textContent, one("zl-live-next-go").getAttribute("aria-label")]).toEqual(["NextShip n3?Menu", "Next: Ship n3? Menu"]);
tap(one("zl-live-next-go"), { phone: true });
expect(openedQuestion()).toEqual({ key: "n3", from: "s1" });
offer([waitingItem("n1")], { phone: true });
advance(NOTICE_MS - 1000);
act(() => setState((s) => ({ forYou: { ...s.forYou, items: [waitingItem("n3", "s2", { replaces: ["n1"] })] } })));
advance(1001);
expect(store.get().nextQuestion).toBeNull();

// It stays while the pointer is on it, and a little after.
offer([waitingItem("n1")], { phone: true });
act(() => one("zl-live-next").dispatch("pointerenter"));
advance(NOTICE_MS * 3);
expect(store.get().nextQuestion).toBeTruthy();
act(() => one("zl-live-next").dispatch("pointerleave"));
advance(AFTER_HOLD_MS - 1);
expect(store.get().nextQuestion).toBeTruthy();
advance(1);
expect(store.get().nextQuestion).toBeNull();

// Gone at rest, its row stays: what is read over it does not move. The next
// run takes it, and it goes with that run; so it does with the conversation.
act(() => setState((s) => ({ sessions: { ...s.sessions, s3: { id: "s3", state: "idle", messages: [], historyHydrated: true } } })));
paint({ phone: true }); advance(1000); paint({ phone: true });
expect(one("zl-live-next")).toBeNull();
expect(one("zl-live-bar").textContent).toBe("");
set({ state: "running" }, { phone: true });
expect(one("zl-live-bar").textContent).not.toBe("");
set({ state: "idle" }, { phone: true });
expect(one("zl-live")).toBeNull();
offer([waitingItem("n1")], { phone: true });
advance(NOTICE_MS); paint({ phone: true }); advance(1000); paint({ phone: true });
expect(one("zl-live-bar")).toBeTruthy();
act(() => render(<SessionLiveBar session={store.get().sessions.s3} agents={[]} phone />, root));
expect(one("zl-live")).toBeNull();
paint({ phone: true });
expect(one("zl-live")).toBeNull();

// It does not outlive its question. A permission waits too, but only For you
// can show it. With nothing left there is no line.
offer([waitingItem("n1"), waitingItem("n2")], { phone: true });
act(() => setState((s) => ({ forYou: { ...s.forYou, items: [waitingItem("n2")] } })));
expect(store.get().nextQuestion).toBeNull();
offer([waitingItem("p1", "s2", { kind: "permission" })], { phone: true });
expect(one("zl-live-next-go")).toBeNull();
expect(one("zl-live-next-all").textContent).toBe("1more waiting");
offer([waitingItem("t1", "s2", { kind: "task_request" })], { phone: true });
expect(store.get().nextQuestion).toBeNull();
act(() => render(null, root));
process.exit(0);
