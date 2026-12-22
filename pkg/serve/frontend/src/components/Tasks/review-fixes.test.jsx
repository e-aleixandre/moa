import { test, expect, mock, beforeEach, afterEach } from "bun:test";

// Review fixes for tasks between owners (R6–R10). Components are walked as
// vnode trees with the shared hook stand-in.
const { hooks, runtime } = await import("./hook-runtime.js");
mock.module("preact/hooks", () => hooks);
let setters = [];
beforeEach(() => {
  setters = [];
  runtime.useState = (initial) => {
    const i = setters.length;
    setters.push([]);
    return [typeof initial === "function" ? initial() : initial, (v) => setters[i].push(v)];
  };
  runtime.useRef = (initial) => ({ current: initial });
  runtime.useEffect = () => {};
});

const { RequestRow } = await import("../../layout/LiveBar/PinRows.jsx");
const { sessionPins } = await import("../../data/session-pins.js");
const { TaskDetail } = await import("./TaskDetail.jsx");
const { TaskRow } = await import("./parts.jsx");
const { ThreadComposer } = await import("./Thread.jsx");
const { handoffOrphan } = await import("../../data/tasks-model.js");
const LIVE = [{ id: "own_moa", name: "moa" }];
const tasksData = await import("../../data/tasks.js");
const { store, setState, TASKS_INITIAL } = await import("../../data/store.js");

function expand(node, depth = 0) {
  if (node == null || typeof node !== "object" || depth > 12) return node;
  if (Array.isArray(node)) return node.map((c) => expand(c, depth));
  if (typeof node.type === "function") return expand(node.type(node.props), depth + 1);
  return { ...node, props: { ...node.props, children: expand(node.props?.children, depth) } };
}
function flat(node, out = []) {
  if (node == null || typeof node !== "object") return out;
  if (Array.isArray(node)) { node.forEach((n) => flat(n, out)); return out; }
  out.push(node);
  flat(node.props?.children, out);
  return out;
}
function text(node) {
  if (node == null || node === false || node === true) return "";
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(text).join("");
  return text(node.props?.children);
}
const labels = (tree) => flat(tree).filter((n) => n.type === "button").map((n) => text(n).trim());

let previous;
let previousFetch;
beforeEach(() => { previous = store.get(); previousFetch = globalThis.fetch; });
afterEach(() => { setState(previous); globalThis.fetch = previousFetch; });

// What GET /api/sessions/{id}/tasks answers for a request still waiting on
// the owner's permission (pkg/tasks TaskHandoff: names and state, no ids).
const PROJECTION = {
  checklist: [
    { id: 2, title: "Sent one", status: "done", comment_count: 1, handoff: { state: "sent", outcome: "cant_do", from_owner_name: "moa", to_owner_name: "Infra" } },
  ],
  requests: [
    { id: 1, title: "LXC for the demo", status: "pending", created_at: 1,
      handoff: { state: "awaiting_permission", from_owner_name: "moa", to_owner_name: "Infra" } },
  ],
  scheduled: [],
};

// ── R6 ────────────────────────────────────────────────────────────────────

test("R6: the real session projection makes the live panel offer Answer, not Done", async () => {
  globalThis.fetch = async () => new Response(JSON.stringify(PROJECTION), { status: 200 });
  setState({ tasks: { ...TASKS_INITIAL } });
  await tasksData.loadSessionTasks("s-moa");
  const pins = sessionPins({ tasks: store.get().tasks.bySession["s-moa"], sessionId: "s-moa" });
  const tree = expand(RequestRow({ task: pins.requests[0], onOpenTask() {} }));
  expect(labels(tree)).toContain("Answer");
  expect(labels(tree)).not.toContain("Done");
});

test("R6: a projected row of a closed handoff reads Can't do and from the sender", async () => {
  globalThis.fetch = async () => new Response(JSON.stringify(PROJECTION), { status: 200 });
  setState({ tasks: { ...TASKS_INITIAL } });
  await tasksData.loadSessionTasks("s-moa");
  const row = store.get().tasks.bySession["s-moa"].checklist[0];
  const tree = expand(TaskRow({ task: row, owners: [], lookup: () => null, onSelect() {}, onCheck() {}, context: "session" }));
  expect(text(tree)).toContain("from moa");
  expect(flat(tree).some((n) => n.type === "button" && /Reopen/.test(n.props["aria-label"] || "") && /is-cant/.test(n.props.class || ""))).toBe(true);
});

test("R6: a projected handoff names owners without ids and is not taken for an orphan", () => {
  const projected = PROJECTION.checklist[0];
  expect(handoffOrphan({ ...projected, status: "pending" }, LIVE, true)).toBe(false);
});

// ── R7 / R8 ───────────────────────────────────────────────────────────────

const HANDOFF = { id: 7, title: "t", place: "you", status: "pending", revision: 1, requester_session_id: "s-moa",
  handoff: { state: "sent", from_owner_id: "own_moa", from_owner_name: "moa", to_owner_id: "own_infra", to_owner_name: "Infra" } };
const field = (tree) => flat(tree).find((n) => n.type === "textarea");

test("R7: an unsent reply is still there when the composer mounts again", () => {
  setState({ tasks: { ...TASKS_INITIAL } });
  const props = { task: HANDOFF, owners: [], sessions: {}, phone: false };
  // preact/compat, loaded by other suites, lowercases the handler name
  const { props: p } = field(expand(ThreadComposer(props)));
  (p.onInput || p.oninput)({ currentTarget: { value: "Keep this", scrollHeight: 10, style: {} } });
  expect(field(expand(ThreadComposer(props))).props.value).toBe("Keep this");
  expect(field(expand(ThreadComposer({ ...props, task: { ...HANDOFF, id: 8 } }))).props.value).toBe("");
});

test("R8: a POST that succeeds clears the reply only if it is still what was sent", async () => {
  setState({ tasks: { ...TASKS_INITIAL } });
  let release;
  globalThis.fetch = (path, opts) => {
    if (opts.method === "POST") return new Promise((r) => { release = () => r(new Response(JSON.stringify({ id: 1, body: "first" }), { status: 201 })); });
    return Promise.resolve(new Response(JSON.stringify({ comments: [] }), { status: 200 }));
  };
  tasksData.setThreadDraft(7, "first");
  const sent = tasksData.sendThreadDraft(7);
  tasksData.setThreadDraft(7, "second, typed while sending");
  release();
  await sent;
  expect(tasksData.threadDraftOf(store.get().tasks, 7)).toBe("second, typed while sending");

  tasksData.setThreadDraft(7, "third");
  const again = tasksData.sendThreadDraft(7);
  release();
  await again;
  expect(tasksData.threadDraftOf(store.get().tasks, 7)).toBe("");
});

// ── R9 ────────────────────────────────────────────────────────────────────

test("R9: an older thread read cannot erase a comment already confirmed", async () => {
  setState({ tasks: { ...TASKS_INITIAL } });
  const gets = [];
  globalThis.fetch = (path, opts) => {
    if (opts.method === "POST") return Promise.resolve(new Response(JSON.stringify({ id: 5, body: "posted" }), { status: 201 }));
    return new Promise((resolve) => gets.push((comments) => resolve(new Response(JSON.stringify({ comments }), { status: 200 }))));
  };
  const first = tasksData.loadThread(9); // asked before the comment existed
  await tasksData.postComment(9, "posted");
  const second = tasksData.loadThread(9);
  gets[1]([{ id: 5, body: "posted" }]);
  await second;
  gets[0]([]); // the old answer arrives last
  await first;
  expect(store.get().tasks.threads[9].comments.map((c) => c.id)).toEqual([5]);
});

test("R9: a read in flight when the POST confirms does not drop the comment", async () => {
  setState({ tasks: { ...TASKS_INITIAL } });
  let answer;
  globalThis.fetch = (path, opts) => {
    if (opts.method === "POST") return Promise.resolve(new Response(JSON.stringify({ id: 5, body: "posted" }), { status: 201 }));
    return new Promise((resolve) => { answer = (c) => resolve(new Response(JSON.stringify({ comments: c }), { status: 200 })); });
  };
  const read = tasksData.loadThread(9);
  await tasksData.postComment(9, "posted");
  answer([]);
  await read;
  expect(store.get().tasks.threads[9].comments.map((c) => c.id)).toEqual([5]);
});

// ── R10 ───────────────────────────────────────────────────────────────────

const ORPHAN = { ...HANDOFF, handoff: { ...HANDOFF.handoff, to_owner_id: "own_gone", to_owner_name: "Gone" } };
const LIVE_OWNERS = [{ id: "own_moa", name: "moa", session_id: "s-moa" }];
// §2.4: an owner's open task row shows what its thread last said; other rows
// keep only the count.
test("an owner's task row shows its latest comment in one line", () => {
  const owners = [{ id: "own_moa", name: "moa", session_id: "owner-s" }];
  const task = { id: 9, title: "Export CSV", status: "pending", place: "agent", assignee_session_id: "owner-s", comment_count: 2, last_comment: "waits for\nthe API key" };
  const row = (t) => flat(expand(TaskRow({ task: t, owners, lookup: () => null, onSelect() {}, onCheck() {} })));
  const comment = row(task).find((n) => n.props?.class === "tk-row-comment");
  expect(comment && text(comment)).toBe("waits for the API key");
  const other = { ...task, assignee_session_id: "child-s" };
  expect(row(other).some((n) => n.props?.class === "tk-row-comment")).toBe(false);
  expect(row({ ...task, status: "done" }).some((n) => n.props?.class === "tk-row-comment")).toBe(false);
});


test("R10: the ring of an orphaned handoff is disabled", () => {
  const ring = (owners) => flat(expand(TaskRow({ task: ORPHAN, owners, ownersLoaded: true, lookup: () => null, onSelect() {}, onCheck() {} })))
    .find((n) => n.type === "button" && /^Complete/.test(n.props["aria-label"] || ""));
  expect(ring(LIVE_OWNERS).props.disabled).toBe(true);
  const live = [...LIVE_OWNERS, { id: "own_gone", name: "Gone", session_id: "s-gone" }];
  expect(ring(live).props.disabled).toBeFalsy();
});

test("R10: Alt+Enter on an orphaned handoff does not start a Done", () => {
  setState({
    tasks: { ...TASKS_INITIAL, details: { [ORPHAN.id]: ORPHAN } },
    owners: { ...store.get().owners, list: LIVE_OWNERS, loaded: true },
  });
  const effects = [];
  runtime.useEffect = (f) => effects.push(f);
  const handlers = [];
  const doc = globalThis.document;
  globalThis.document = { addEventListener: (t, fn) => t === "keydown" && handlers.push(fn), removeEventListener() {}, querySelector: () => null, body: {} };
  try {
    TaskDetail({ taskId: ORPHAN.id, keys: true });
    effects.forEach((f) => f());
    expect(handlers.length).toBeGreaterThan(0);
    const before = setters.flat().length;
    handlers.forEach((h) => h({ key: "Enter", altKey: true, target: null, preventDefault() {}, defaultPrevented: false }));
    expect(setters.flat().filter((v) => v === "done" || v === "completing")).toEqual([]);
    expect(setters.flat().length).toBe(before);
  } finally {
    globalThis.document = doc;
  }
});

