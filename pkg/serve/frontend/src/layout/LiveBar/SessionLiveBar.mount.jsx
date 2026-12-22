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
const { SessionLiveBar } = await import("./SessionLiveBar.jsx");
const { NOTICE_MS } = await import("./useQuestionNotice.js");
const { __resetQuestionNoticesForTests } = await import("../../data/question-notice.js");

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

// The phone: unfold, tap the question, and it is answered in a sheet.
tap(one("zl-live-tally"), { phone: true });
expect(titles()).toEqual(["Asked of you"]);
expect(one("zl-live-panel").textContent).toContain("Only you can answer");
tap(one("is-ask"), { phone: true });
expect(one("zl-pin-sheet")).toBeTruthy();
expect(one("zl-pin-card")).toBeNull();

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
expect(one("zl-pin-sheet")).toBeTruthy();
expect(one("zl-live-panel")).toBeNull();
act(() => render(null, root));

// The desktop answers in the panel, and Later from the notice leaves it as it
// was: folded.
act(() => setState({ isMobile: false, view: "grid", tileTree: { type: "tile", id: 1, sessionId: "s1" } }));
set({ pendingAsk: ask("q3") });
tap(one("zl-live-notice"));
expect(one("zl-pin-card").textContent).toContain("Ship q3?");
tap(one("zl-pin-later"));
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

// A decision case is answered on its page, never in the panel.
set({ pendingAsk: ask("q4", { questions: [{ question: "Which?", case: { facts: [] } }] }) }, { agents });
tap(one("is-ask"), { agents });
expect(one("zl-pin-card")).toBeNull();
expect(store.get().forYouCase).toBe("q4");
act(() => render(null, root));
process.exit(0);
