import { expect, mock, test } from "bun:test";

// Rendered as plain functions outside a render, like AskContext.test.jsx.
const realHooks = await import("preact/hooks");
mock.module("preact/hooks", () => ({
  ...realHooks,
  useState(initial) { return [typeof initial === "function" ? initial() : initial, () => {}]; },
  useEffect() {},
  useLayoutEffect() {},
  useRef(initial) { return { current: initial }; },
  useCallback(callback) { return callback; },
  useMemo(factory) { return factory(); },
}));

const { Row } = await import("./ForYou.jsx");
const { QuestionNeeds, WaitingRow } = await import("../../layout/LiveBar/PinRows.jsx");

function descendants(node, result = []) {
  if (node == null || typeof node !== "object") return result;
  if (Array.isArray(node)) {
    node.forEach((child) => descendants(child, result));
    return result;
  }
  result.push(node);
  descendants(node.props?.children, result);
  return result;
}
const text = (tree) => descendants(tree).flatMap((n) => [n.props?.children].flat()).filter((c) => typeof c === "string").join(" ");

const tapItem = {
  kind: "question", id: "q1", session_id: "s1", since: new Date().toISOString(), async: true, requires_tap: true,
  questions: [{ question: "¿Despliego fix/webhook-retries @ 4be1c09 a producción?" }],
};

test("a For you row is the question and whose it is, the same with a brief or without; what else it needs is said where it is answered", () => {
  const item = { ...tapItem, call_state: "pending", call_at: new Date(Date.now() + 8 * 60000).toISOString(), questions: [{ ...tapItem.questions[0], context: "CI is green." }] };
  const withBrief = { ...item, questions: [{ ...item.questions[0], case: { recommended: "Yes" } }] };
  for (const phone of [true, false]) {
    const rows = [item, withBrief].map((it) => Row({ row: { item: it, owner: null, session: "Tienda" }, phone, open: false }));
    expect(text(rows[0])).toBe(text(rows[1]));
    expect(text(rows[0])).not.toContain("CI is green.");
    let opened = 0;
    press(Row({ row: { item, owner: null, session: "Tienda" }, phone, onOpenCase: () => { opened++; } }), () => true);
    expect(opened).toBe(1);
  }
});

test("the live panel's question says Only you can answer in words", () => {
  expect(text(QuestionNeeds({ item: tapItem }).props.children[0].type())).toContain("Only you can answer");
});

test("a question's row says when what was asked about it has an answer to read, or is on its way", async () => {
  const { setState } = await import("../../data/store.js");
  const thread = [{ id: 1, role: "user", text: "?" }, { id: 2, role: "agent", text: "!" }];
  const live = (extra) => text(WaitingRow({ item: { ...tapItem, id: "talked", kind: "question", ...extra }, onAnswer() {} }));
  setState({ askRead: {} });
  expect(live({ thread })).toContain("New answer");
  expect(live({ thread: thread.slice(0, 1), thread_waiting: true })).toContain("Answering you");
  setState({ askRead: { talked: 2 } });
  expect(live({ thread })).not.toContain("New answer");
  setState({ askRead: {} });
});

test("the live panel's question is clamped on a span (WebKit ignores the clamp on a button), and any tap on the row answers", async () => {
  const { readFileSync } = await import("node:fs");
  let answered = 0;
  const row = WaitingRow({ item: tapItem, onAnswer: () => { answered++; } });
  const words = descendants(row).find((n) => /is-wrap/.test(n.props?.class || ""));
  expect(words.type).toBe("span");
  row.props.onClick();
  descendants(row).find((n) => n.type === "button").props.onClick({ stopPropagation() {} });
  expect(answered).toBe(2);
  const css = readFileSync(new URL("../../layout/LiveBar/PinRows.css", import.meta.url), "utf8");
  expect(css).toMatch(/\.zl-pin-t\.is-wrap \{[^}]*-webkit-line-clamp: 4/);
});

test("the meta has no separator elements of its own: each item carries its dot, clipped at a line start", async () => {
  const { readFileSync } = await import("node:fs");
  const item = { ...tapItem, call_state: "missed", questions: [...tapItem.questions, { question: "Second?" }] };
  const tree = Row({ row: { item, owner: null, ownConversation: false, session: "Tienda" }, phone: true, open: false });
  const meta = descendants(tree).find((n) => n.props?.class === "fy-meta");
  const kids = [meta.props.children].flat(Infinity).filter(Boolean);
  expect(kids.every((k) => typeof k === "object" && /\bfy-mi\b/.test(k.props?.class || ""))).toBe(true);
  expect(text(meta)).not.toMatch(/^·|·\s*$/);
  const css = readFileSync(new URL("./ForYou.css", import.meta.url), "utf8");
  expect(css).toMatch(/\.fy-mi::before \{[^}]*content: "·"/);
  expect(css).toMatch(/\.fy-row-head \.fy-meta \{[^}]*margin-left: -14px;[^}]*clip-path: inset\(0 0 0 14px\)/);
});

test("an idle owner's question call can be stopped from the live panel; the question stays", async () => {
  const { StopQuestionCall } = await import("./QuestionCall.jsx");
  const { setState } = await import("../../data/store.js");
  const calling = { ...tapItem, call_state: "pending", call_at: new Date(Date.now() + 8 * 60000).toISOString() };
  const inPin = descendants(QuestionNeeds({ item: calling })).find((n) => n.type === StopQuestionCall);
  expect(inPin?.props.item).toMatchObject({ id: "q1", session_id: "s1", call_state: "pending" });

  setState({ sessions: { s1: { id: "s1", state: "idle" } } });
  const posts = [];
  const original = globalThis.fetch;
  globalThis.fetch = (path, opts = {}) => {
    if (opts.method === "POST") posts.push(path);
    return Promise.resolve(new Response(opts.method === "POST" ? null : JSON.stringify({ items: [], news: [] }), { status: opts.method === "POST" ? 204 : 200 }));
  };
  try {
    const button = StopQuestionCall({ item: calling });
    expect(text(button)).toContain("Don't call");
    button.props.onClick({ stopPropagation() {} });
    await new Promise((r) => setTimeout(r, 0));
    expect(posts).toEqual(["/api/sessions/s1/cancel"]);
    setState({ sessions: { s1: { id: "s1", state: "running" } } });
    expect(StopQuestionCall({ item: calling })).toBeNull();
    setState({ sessions: { s1: { id: "s1", state: "idle" } } });
    expect(StopQuestionCall({ item: { ...calling, call_state: "missed" } })).toBeNull();
  } finally {
    globalThis.fetch = original;
    setState({ sessions: {} });
  }
});

// The header's sheet must close when an action takes the user to a
// conversation, also the one already open (the P2 of the review): the row's
// buttons are pressed here, not read from the source.
// The buttons really navigate; the global store is put back so no other test
// sees the session they open.
async function untouched(run) {
  const { store, setState } = await import("../../data/store.js");
  const before = store.get();
  try { run(); } finally { setState(before); }
}
function press(tree, match) {
  const b = descendants(tree).find((n) => n.type === "button" && match(n));
  expect(b).toBeTruthy();
  b.props.onClick();
}
const rendered = (node) => (typeof node.type === "function" ? node.type(node.props) : node);

test("Open conversation and Enter password close the sheet through onLeave", () => untouched(() => {
  const secret = { kind: "secret", id: "s1", session_id: "s1", since: new Date().toISOString(), blocking: true, label: "token" };
  const row = { item: secret, owner: null, ownConversation: false, session: "Tienda" };
  let left = 0;
  const tree = Row({ row, open: true, phone: true, onLeave: () => { left++; } });
  press(tree, (n) => n.props.class === "fy-open");
  expect(left).toBe(1);
  const answer = descendants(tree).find((n) => typeof n.type === "function" && n.props.row);
  press(rendered(answer), (n) => String(n.props.class).includes("is-primary"));
  expect(left).toBe(2);
}));

test("a task request's Open in Tasks closes the sheet too", async () => {
  const { RequestRow } = await import("./Requests.jsx");
  await untouched(() => {
    const item = { kind: "task_request", id: "task:1", task_id: 1, task_revision: 1, session_id: "s1", since: new Date().toISOString(), title: "Review" };
    let left = 0;
    const tree = RequestRow({ row: { item, owner: null, ownConversation: false, session: "Tienda" }, open: true, phone: true, onLeave: () => { left++; } });
    press(tree, (n) => n.props["data-act"] === "tasks");
    expect(left).toBe(1);
  });
});

test("moa's own news (no session) says it is from moa and offers no conversation to open", async () => {
  const { NewsRow } = await import("./ForYou.jsx");
  const n = { id: "n1", revision: 1, session_id: "", kind: "info", title: "moa restarted and cut 2 sessions", updated: new Date().toISOString() };
  const tree = NewsRow({ n, open: true, phone: true });
  expect(text(tree)).toContain("moa");
  expect(text(tree)).not.toContain("A session");
  expect(descendants(tree).some((node) => node.props?.class === "fy-open")).toBe(false);
  const bound = NewsRow({ n: { ...n, session_id: "s1" }, open: true, phone: true });
  expect(descendants(bound).some((node) => node.props?.class === "fy-open")).toBe(true);
});

test("a row shows only a session still working; that it is stopped is there to be heard", () => {
  const draw = (state) => Row({ row: { item: tapItem, owner: null, session: "Tienda", ...state }, phone: true, open: false });
  const metaOf = (tree) => descendants(tree).find((n) => n.props?.class === "fy-meta");
  const stopped = metaOf(draw({ stopped: true, working: false }));
  expect(descendants(stopped).filter((n) => n.props?.class === "fy-sr").map(text)).toEqual([", stopped until you answer"]);
  expect(text(stopped)).not.toContain("Still working");
  const working = metaOf(draw({ stopped: false, working: true }));
  expect(text(working)).toContain("Still working");
  expect(descendants(working).some((n) => n.props?.class === "fy-sr" || /fy-block/.test(n.props?.class || ""))).toBe(false);
});
