// Run by CompletionFlow.test.jsx in a clean process: real hooks, and a server
// that keeps one request and refuses a stale revision, like the real one.
import { expect } from "bun:test";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";

installMiniDom();
const { store, setState, TASKS_INITIAL } = await import("../../data/store.js");
const { loadTasks, tasksSlice } = await import("../../data/tasks.js");
const { getToasts, removeToast } = await import("../../data/notifications.js");
const { useStore } = await import("../../hooks/useStore.js");
const { CompletionFlow, TaskGroups, useRowChecks } = await import("./parts.jsx");

let task; // null once deleted
let patches = [];
let fail = null; // what happens to the next PATCH: 500 | "unsent" | "lost"
let offline = false;
const json = (status, body) => new Response(JSON.stringify(body), { status });
globalThis.fetch = async (url, init = {}) => {
  if (offline) throw new TypeError("Failed to fetch");
  if (/\/api\/tasks\?/.test(url)) return json(200, { tasks: task ? [task] : [] });
  if (!/\/api\/tasks\/1$/.test(url)) return json(200, {});
  if (!task) return json(404, { error: "not found" });
  if (init.method !== "PATCH") return json(200, task);
  const body = JSON.parse(init.body);
  patches.push(body);
  const how = fail;
  fail = null;
  if (how === 500) return json(500, { error: "boom" });
  if (how === "unsent") throw new TypeError("Failed to fetch");
  if (body.revision !== task.revision) return json(409, { error: "stale", current: task });
  elsewhere(body);
  if (how === "lost") throw new TypeError("Failed to fetch");
  return json(200, task);
};
function elsewhere({ revision, ...patch }) { task = { ...task, ...patch, revision: task.revision + 1 }; }

const root = document.createElement("div");
const one = (name) => root.byClass(name)[0] || null;
const settle = () => act(async () => { for (let i = 0; i < 10; i++) await Bun.sleep(1); });
const write = async (text) => { act(() => { const f = one("tk-note-field"); f.value = text; f.dispatch("input"); }); await settle(); };
const main = () => one("tk-note-acts").childNodes[1];
const press = async () => { act(() => main().dispatch("click")); await settle(); };
const toasts = () => { const all = getToasts().map((t) => `${t.title} | ${t.detail}`); getToasts().forEach((t) => removeToast(t.id)); return all; };

let ended;
function Host() {
  if (ended) return null;
  return <CompletionFlow task={Host.task} sessions={{}} phone onDone={() => { ended = "done"; draw(); }} onCancel={() => { ended ||= "closed"; }} />;
}
const draw = () => render(<Host />, root);
const start = async (note) => {
  act(() => render(null, root));
  task = { id: 1, title: "Photos", description: "Three", status: "pending", place: "you", requester_session_id: "s1", revision: 5, created_at: 1 };
  patches = []; fail = null; offline = false; ended = null;
  Host.task = { ...task, revision: undefined };
  act(() => setState({ tasks: { ...TASKS_INITIAL } }));
  toasts();
  if (note === undefined) return;
  act(draw);
  await settle();
  await write(note);
};

// Not sent, or a 500: the note stays, and it is sent again at the revision on
// screen, even when the request has moved on since.
for (const how of [500, "unsent"]) {
  await start("mine");
  fail = how;
  await press();
  expect(one("tk-note-field").value).toBe("mine");
  expect(one("tk-note-problem").textContent).toContain("Your note is still here.");
  expect(main().textContent).toBe("Try again");
  elsewhere({ title: "Photos of the dining room" });
  await press();
  expect(patches.map((p) => p.revision)).toEqual([5, 5]);
  expect(task.status).toBe("pending");
  expect(one("tk-note-problem").textContent).toContain("This request changed.");
}

// Changed elsewhere: shown as it is now, and Done has to be pressed again.
await start("mine");
elsewhere({ title: "Photos of the dining room", description: "Five, not three" });
await press();
expect(task.status).toBe("pending");
expect(ended).toBeNull();
expect(tasksSlice(store.get()).details[1].title).toBe("Photos of the dining room");
expect(one("tk-note-problem").textContent).toContain("Five, not three");
expect(one("tk-note-field").value).toBe("mine");
expect(main().textContent).toBe("Done");
await press();
expect(ended).toBe("done");
expect(patches.map((p) => p.revision)).toEqual([5, 6]);
expect(task).toMatchObject({ status: "done", completion_note: "mine" });
expect(toasts()).toEqual([]);

// Changed before its first read, with Done already pressed on the old row.
await start();
elsewhere({ title: "Photos of the dining room" });
act(draw);
await press();
expect(patches).toEqual([]);
expect(one("tk-note-problem").textContent).toContain("This request changed.");

// Done elsewhere: closed, the other note kept, and a word only if one is lost.
for (const [mine, theirs, said] of [["mine", "theirs", ["Your note was not sent | “Photos” was already done."]], ["same", "same", []], ["", "theirs", []]]) {
  await start(mine);
  elsewhere({ status: "done", completion_note: theirs });
  await press();
  expect(ended).toBe("done");
  expect(task.completion_note).toBe(theirs);
  expect(toasts()).toEqual(said);
}
// The same when it was already done as it was opened.
await start();
elsewhere({ status: "done", completion_note: "theirs" });
act(draw);
await settle();
await write("mine");
await press();
expect(patches).toEqual([]);
expect(task.completion_note).toBe("theirs");
toasts();

// No longer a request, or deleted: closed and said, with nothing to retry.
await start("mine");
elsewhere({ place: "agent", assignee_session_id: "s2", requester_session_id: "" });
await press();
expect(task.status).toBe("pending");
expect(ended).toBe("done");
expect(toasts()).toEqual(["This is no longer a request | “Photos” · Your note was not sent."]);
await start("mine");
task = null;
await press();
expect(ended).toBe("done");
expect(toasts()).toEqual(["This request was deleted | “Photos” · Your note was not sent."]);

// Completed, and only the answer lost: no failure is claimed.
await start("mine");
fail = "lost";
await press();
expect(ended).toBe("done");
expect(patches).toHaveLength(1);
expect(toasts()).toEqual([]);

// Two presses before the button is drawn disabled are one completion.
await start("mine");
act(() => { main().dispatch("click"); main().dispatch("click"); });
await settle();
expect(patches).toHaveLength(1);
expect(ended).toBe("done");

// Handed to an agent under the open form (a task's own page follows it live):
// it stays a request's form, and nothing is completed on its own.
await start("mine");
elsewhere({ place: "agent", assignee_session_id: "s2", requester_session_id: "" });
Host.task = task;
act(draw);
await settle();
expect(patches).toEqual([]);
expect(one("tk-note-field").value).toBe("mine");
await press();
expect(task.status).toBe("pending");
expect(toasts()).toEqual(["This is no longer a request | “Photos” · Your note was not sent."]);

// ── In the Tasks list the row changes group, and takes its form with it ──
let checks;
function List() {
  const rows = useStore((s) => tasksSlice(s).list);
  checks = useRowChecks();
  const is = { done: (t) => t.status === "done", agent: (t) => t.place === "agent" };
  const groups = [
    { id: "requests", title: "Requests", rows: rows.filter((t) => !is.done(t) && !is.agent(t)) },
    { id: "agent", title: "Agent", rows: rows.filter((t) => !is.done(t) && is.agent(t)) },
    { id: "done", title: "Done", rows: rows.filter(is.done) },
  ];
  return <TaskGroups groups={groups} phone sessions={{}} lookup={() => null} onSelect={() => {}} {...checks} />;
}
const startList = async (note) => {
  await start();
  await act(() => loadTasks());
  act(() => render(<List />, root));
  act(() => checks.onCheck(task));
  await settle();
  await write(note);
};
const refresh = async () => { await act(() => loadTasks()); await settle(); };

await startList("mine");
fail = "lost";
await press();
await refresh();
expect(one("tk-note")).toBeNull();
expect(checks.completingId).toBeNull();
expect(toasts()).toEqual([]);

await startList("mine");
elsewhere({ status: "done", completion_note: "theirs" });
await refresh();
expect(one("tk-note")).toBeNull();
expect(checks.completingId).toBeNull();
expect(toasts()).toEqual(["Your note was not sent | “Photos” was already done."]);

// Handed to an agent with its form open: it is not completed on its own.
await startList("mine");
elsewhere({ place: "agent", assignee_session_id: "s2", requester_session_id: "" });
await refresh();
await settle();
expect(patches).toEqual([]);
expect(task.status).toBe("pending");
expect(one("tk-note")).toBeNull();
expect(toasts()).toEqual(["This is no longer a request | “Photos” · Your note was not sent."]);

// The answer and the connection lost: the form goes once the list is back.
await startList("mine");
const real = globalThis.fetch;
globalThis.fetch = async (url, init) => { const cut = init?.method === "PATCH"; try { return await real(url, init); } finally { if (cut) offline = true; } };
fail = "lost";
await press();
expect(one("tk-note-problem")).toBeTruthy();
offline = false;
globalThis.fetch = real;
await refresh();
expect(one("tk-note")).toBeNull();
expect(toasts()).toEqual([]);
process.exit(0);
