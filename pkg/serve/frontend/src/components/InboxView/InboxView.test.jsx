import { test, expect, mock } from "bun:test";

// The sheet is walked as a plain vnode tree (no DOM), so its hooks are stubbed:
// `pick` decides what each useState returns, in call order, which is how a test
// can render the routing step and the model step of the same decision. Only the
// hooks this component uses are replaced — the rest of preact/hooks is kept, so
// anything else importing the module still gets a complete one.
const realHooks = await import("preact/hooks");
let pick = () => undefined;
let calls = 0;
const setters = [];
mock.module("preact/hooks", () => ({
  ...realHooks,
  useState(initial) {
    const index = calls++;
    const chosen = pick(index, initial);
    const setter = mock(() => {});
    setters.push(setter);
    return [chosen === undefined ? (typeof initial === "function" ? initial() : initial) : chosen, setter];
  },
  useEffect() {},
  useLayoutEffect() {},
  useRef(initial) { return { current: initial }; },
  useCallback(callback) { return callback; },
  useMemo(factory) { return factory(); },
}));

const SPECS = [
  { id: "openai/terra", catalogId: "terra", codename: "Terra", provider: "openai", accent: "green" },
  { id: "anthropic/opus", catalogId: "opus", codename: "Opus", provider: "anthropic", accent: "peach" },
];

const { InboxView } = await import("./InboxView.jsx");

const EVENT = {
  id: "ev_1",
  source: "sentry-tienda",
  project: "/home/x/dev/moa/main",
  title: "TypeError in OrderSummary",
  state: "new",
  pending_reason: "many_sessions",
  create_model: "openai/terra",
  create_thinking: "low",
  body: '{"level":"error"}',
};

const CARD = {
  event: EVENT,
  age: "6m",
  pending: true,
  sessions: [{ id: "s1", title: "ws race fix", state: "idle", when: "1m", path: "/home/x/dev/moa/main" }],
  owner: null,
  project: "moa/main",
  projectLabel: "moa/main",
  projectName: "main",
  routedToTitle: "",
};

function descendants(node, nodes = []) {
  if (node == null || typeof node !== "object") return nodes;
  if (Array.isArray(node)) {
    for (const child of node) descendants(child, nodes);
    return nodes;
  }
  nodes.push(node);
  descendants(node.props?.children, nodes);
  return nodes;
}

const mounted = [];
function expand(node, depth = 0) {
  if (node == null || typeof node !== "object" || depth > 10) return node;
  if (Array.isArray(node)) return node.map((child) => expand(child, depth));
  if (typeof node.type === "function") {
    mounted.push(node);
    return expand(node.type(node.props), depth + 1);
  }
  return { ...node, props: { ...node.props, children: expand(node.props?.children, depth) } };
}

function text(node) {
  if (node == null || node === false) return "";
  if (typeof node === "string") return node;
  if (Array.isArray(node)) return node.map(text).join("");
  if (typeof node !== "object") return String(node);
  return text(node.props?.children);
}

function classesOf(node) {
  return typeof node.props?.class === "string" ? node.props.class.split(" ") : [];
}

function byClass(nodes, className) {
  return nodes.filter((node) => classesOf(node).includes(className));
}

function byClasses(nodes, ...need) {
  return nodes.filter((node) => need.every((c) => classesOf(node).includes(c)));
}

// useState call order under the vnode walk:
//   0 selected · 1 step · 2 override · 3 models · 4 defaultModel · 5 source · 6 dragging · 7 detail
function render(states, props = {}) {
  calls = 0;
  setters.length = 0;
  mounted.length = 0;
  pick = (index) => states[index];
  return descendants(expand(InboxView({ cards: [CARD], ...props })));
}

const OPEN = { 0: EVENT.id, 3: SPECS, 4: "openai/terra" };
const MODEL_STEP = { ...OPEN, 1: "model" };

test("the routing step names the model its create action would use", () => {
  const nodes = render(OPEN);
  const [action] = byClasses(nodes, "zi-dest", "is-new");
  expect(text(action)).toContain("New session");
  expect(text(action)).toContain("Terra · low");
});

test("choosing a model returns to the routing step instead of creating the session", () => {
  const onNewSession = mock(() => {});
  const nodes = render(MODEL_STEP, { onNewSession });
  expect(nodes.length).toBeGreaterThan(0);
  const pickers = byClasses(nodes, "zi-dest", "is-pick");
  const opus = pickers.find((node) => text(node).includes("Opus"));
  expect(opus).toBeTruthy();

  opus.props.onClick();
  expect(onNewSession).not.toHaveBeenCalled();
  expect(setters[2].mock.calls).toHaveLength(1);
  expect(setters[1]).toHaveBeenCalledWith("route");
});

test("an overridden model is what the create action names and sends", () => {
  const onNewSession = mock(() => {});
  const nodes = render({ ...OPEN, 2: { model: "anthropic/opus", thinking: "high" } }, { onNewSession });
  const [action] = byClasses(nodes, "zi-dest", "is-new");
  expect(text(action)).toContain("Opus · high");

  action.props.onClick();
  expect(onNewSession).toHaveBeenCalledWith(EVENT.id, { model: "anthropic/opus", thinking: "high" });
});

test("the decision offers open sessions as destinations and sends the event to one", () => {
  const onSend = mock(() => {});
  const nodes = render(OPEN, { onSend });
  const dests = byClass(nodes, "zi-dest").filter((node) => !classesOf(node).includes("is-new") && !classesOf(node).includes("is-change") && !classesOf(node).includes("is-pick"));
  expect(dests.length).toBe(1);
  expect(text(dests[0])).toContain("ws race fix");
  dests[0].props.onClick();
  expect(onSend).toHaveBeenCalledWith(EVENT.id, "s1");
});

const OWNER = { id: "own_1", name: "Tienda", codebase_key: "tienda", session_state: "idle" };
const CARD_WITH_OWNER = { ...CARD, owner: OWNER };

test("the project's owner is offered as a destination, shown by name and face", () => {
  const nodes = render(OPEN, { cards: [CARD_WITH_OWNER] });
  const [owner] = byClasses(nodes, "zi-dest", "is-owner");
  expect(owner).toBeTruthy();
  expect(text(owner)).toContain("Tienda");
  // OwnerAvatarFor renders through to an svg mark identifying the owner's face.
  expect(nodes.some((node) => node.type === "svg")).toBe(true);
});

test("an owner destination replaces the no-session hint with an action", () => {
  const card = { ...CARD_WITH_OWNER, sessions: [], event: { ...EVENT, pending_reason: "no_session" } };
  const nodes = render(OPEN, { cards: [card] });
  expect(text(nodes)).toContain("Choose where to send it");
  expect(text(nodes)).not.toContain("Nothing open in");
  expect(text(nodes)).not.toContain("No session is open");
});

test("sending an event to the owner posts owner_id, not a session_id", () => {
  const onSendOwner = mock(() => {});
  const nodes = render(OPEN, { cards: [CARD_WITH_OWNER], onSendOwner });
  const [owner] = byClasses(nodes, "zi-dest", "is-owner");
  owner.props.onClick();
  expect(onSendOwner).toHaveBeenCalledWith(EVENT.id, "own_1");
});

const TABLERIM = { id: "own_2", name: "Tablerim", codebase_key: "tablerim", session_state: "idle" };

test("an unroutable event (no project, owner_unavailable) offers every owner and posts owner_id", () => {
  const onSendOwner = mock(() => {});
  const card = {
    ...CARD, sessions: [], project: "", projectLabel: "", projectName: "",
    owner: null, owners: [OWNER, TABLERIM],
    event: { ...EVENT, project: "", pending_reason: "owner_unavailable" },
  };
  const nodes = render(OPEN, { cards: [card], onSendOwner });
  const owners = byClasses(nodes, "zi-dest", "is-owner");
  expect(owners).toHaveLength(2);
  expect(text(owners[1])).toContain("Tablerim");
  owners[1].props.onClick();
  expect(onSendOwner).toHaveBeenCalledWith(EVENT.id, "own_2");
});

test("the project owner leads and another owner can still be chosen", () => {
  const onSendOwner = mock(() => {});
  const card = { ...CARD, owner: OWNER, owners: [OWNER, TABLERIM] };
  const owners = byClasses(render(OPEN, { cards: [card], onSendOwner }), "zi-dest", "is-owner");
  expect(text(owners[0])).toContain("Project owner");
  expect(text(owners[1])).not.toContain("Project owner");
  owners[1].props.onClick();
  expect(onSendOwner).toHaveBeenCalledWith(EVENT.id, "own_2");
});

test("an event with no owner offers no owner destination", () => {
  const nodes = render(OPEN);
  expect(byClasses(nodes, "zi-dest", "is-owner")).toHaveLength(0);
});

test("candidates of a project event drop the path the decision already states", () => {
  const nodes = render(OPEN);
  const dests = byClass(nodes, "zi-dest").filter((node) => !classesOf(node).includes("is-new") && !classesOf(node).includes("is-change"));
  expect(text(dests[0])).not.toContain("moa/main");

  const projectless = { ...CARD, event: { ...EVENT, project: "" } };
  calls = 0;
  mounted.length = 0;
  pick = (index) => OPEN[index];
  const spanning = descendants(expand(InboxView({ cards: [projectless] })));
  const spanningDests = byClass(spanning, "zi-dest").filter((node) => !classesOf(node).includes("is-new") && !classesOf(node).includes("is-change"));
  expect(text(spanningDests[0])).toContain("moa/main");
});

const SETTLED_CARD = {
  ...CARD,
  pending: false,
  sessions: [],
  routedToAvailable: false,
};

function settledCard(state) {
  return {
    ...SETTLED_CARD,
    event: { ...EVENT, state, routed_to: state === "routed" ? "missing-session" : "" },
  };
}

test("a routed event whose destination is gone opens a read-only detail", () => {
  const card = settledCard("routed");
  const closed = render({}, { cards: [card] });
  const [row] = byClass(closed, "zi-row");
  row.props.onClick();
  expect(setters[0]).toHaveBeenCalledWith(EVENT.id);

  const open = render({ 0: EVENT.id }, { cards: [card] });
  expect(text(open)).toContain("It no longer exists");
  expect(text(open)).toContain("Arrived 6m ago");
  expect(text(open)).toContain(EVENT.body);
});

test("an ignored event opens an ignored read-only detail", () => {
  const card = settledCard("dismissed");
  const open = render({ 0: EVENT.id }, { cards: [card] });
  expect(text(open)).toContain("Ignored");
  expect(text(open)).toContain("This event was ignored");
});

test("a delivering event says delivering in its row and detail", () => {
  const card = settledCard("routing");
  const closed = render({}, { cards: [card] });
  expect(text(closed)).toContain("Delivering");
  expect(text(closed)).not.toContain("Ignored");

  const open = render({ 0: EVENT.id }, { cards: [card] });
  expect(text(open)).toContain("Delivering");
  expect(text(open)).toContain("Delivery is in progress");
});

test("waiting and settled share one list; there is no pending/all filter", () => {
  const nodes = render({}, { cards: [CARD, settledCard("dismissed")] });
  const body = text(nodes);
  expect(body).toContain("Waiting");
  expect(body).toContain("Settled");
  expect(body).toContain("Ignored");
  expect(body).toContain(EVENT.title);
  expect(body).not.toContain("Pending");
  expect(byClass(nodes, "zi-row")).toHaveLength(2);
});

test("a failed first load says so, and never claims the inbox is empty", () => {
  const nodes = render({}, {
    cards: [],
    health: { status: "error", error: "GET /api/events · 502: upstream is down" },
  });
  const body = text(nodes);
  expect(body).toContain("Can't reach Events");
  expect(body).toContain("GET /api/events · 502: upstream is down");
  expect(body).not.toContain("Nothing waiting.");
  expect(body).not.toContain("Nothing has arrived yet.");
});

test("the failed state offers a retry that calls back", () => {
  const onRetry = mock(() => {});
  const nodes = render({}, { cards: [], health: { status: "error", error: "x" }, onRetry });
  const retry = byClass(nodes, "zi-btn").find((node) => text(node) === "Retry");
  expect(retry).toBeTruthy();
  retry.props.onClick();
  expect(onRetry).toHaveBeenCalled();
});

test("a retry in flight says it is retrying instead of offering the same tap twice", () => {
  const nodes = render({}, { cards: [], health: { status: "error", error: "x", retrying: true }, onRetry: () => {} });
  const retry = byClass(nodes, "zi-btn").find((node) => text(node).includes("Retry"));
  expect(retry.props.disabled).toBe(true);
  expect(text(retry)).toBe("Retrying…");
});

test("a first load in flight shows ghosts, not an empty inbox", () => {
  const nodes = render({}, { cards: [], health: { status: "loading" } });
  expect(byClass(nodes, "zi-ghost")).toHaveLength(3);
  const body = text(nodes);
  expect(body).toContain("Loading events");
  expect(body).not.toContain("Nothing waiting.");
});

test("a stale inbox keeps its rows and says since when they stopped being current", () => {
  const nodes = render({}, {
    cards: [CARD],
    health: { status: "stale", error: "GET /api/events · 502", checkedAt: Date.now() - 4 * 60000 },
  });
  const body = text(nodes);
  expect(body).toContain("Not updating");
  expect(body).toContain("last checked 4m ago");
  expect(byClass(nodes, "zi-row")).toHaveLength(1);
  expect(body).toContain(EVENT.title);
});

test("a healthy empty inbox still says nothing has arrived", () => {
  const nodes = render({}, { cards: [], health: { status: "ready" } });
  expect(text(nodes)).toContain("Nothing has arrived yet.");
});

test("the source filter covers waiting and settled, without hiding new sources after refresh", () => {
  const routed = { ...CARD, pending: false, event: { ...EVENT, id: "ev_2", state: "routed" } };
  const other = { ...CARD, event: { ...EVENT, id: "ev_3", source: "ci", title: "Build failed" } };
  const cards = [CARD, routed, other];
  const all = render({}, { cards });
  const [reset, ci] = byClass(all, "zi-source");
  expect(reset.props["aria-pressed"]).toBe(true);
  ci.props.onClick();
  expect(setters[5]).toHaveBeenCalledWith("ci");
  const filtered = render({ 5: EVENT.source }, { cards });
  expect(byClass(filtered, "zi-row")).toHaveLength(2);
  expect(text(filtered)).not.toContain("Build failed");
  byClass(filtered, "zi-source")[0].props.onClick();
  expect(setters[5]).toHaveBeenCalledWith(null);
  const refreshed = render({ 5: EVENT.source }, { cards: [other] });
  expect(byClass(refreshed, "zi-source")).toHaveLength(0);
  expect(text(refreshed)).toContain("Build failed");
});

for (const variant of ["column", "sheet"]) {
  test(`${variant}: a routed row opens the full event before an explicit message jump`, () => {
    const onOpenSession = mock(() => {});
    const event = {
      ...EVENT, state: "routed", session_id: "s1", message_id: "m1",
      created: "2026-10-17T09:08:07Z", has_more: true, body: "preview",
    };
    const card = { ...SETTLED_CARD, event, routedToTitle: "Checkout", routedToAvailable: true };
    const props = { cards: [card], variant, onOpenSession };
    byClass(render({}, props), "zi-row")[0].props.onClick();
    expect(setters[0]).toHaveBeenCalledWith(event.id);
    expect(onOpenSession).not.toHaveBeenCalled();

    const full = { body: "line\n".repeat(4100) + "last line", payload: { path: "<script>" } };
    const detail = render({ ...OPEN, 7: full }, props);
    expect(byClass(detail, "zi-payload").map(text)).toEqual([full.body, JSON.stringify(full.payload, null, 2)]);
    expect(detail.find((n) => n.type === "time").props.dateTime).toBe("2026-10-17T09:08:07.000Z");
    expect(text(byClass(detail, "zi-delivery"))).toContain("Checkout");
    const jump = byClass(detail, "zi-btn").find((n) => text(n).trim() === "Go to message");
    jump.props.onClick();
    expect(onOpenSession).toHaveBeenCalledWith("s1", "m1");
  });

  test(`${variant}: old deliveries offer Open session without inventing a message`, () => {
    const onOpenSession = mock(() => {});
    const card = { ...settledCard("routed"), routedToAvailable: true, routedToTitle: "Recovered" };
    const detail = render(OPEN, { cards: [card], variant, onOpenSession });
    expect(text(detail)).not.toContain("Go to message");
    byClass(detail, "zi-btn").find((n) => text(n).trim() === "Open session").props.onClick();
    expect(onOpenSession).toHaveBeenCalledWith(card.event.routed_to, undefined);
  });
}

test("a queued event cannot jump until its message reaches history", () => {
  const card = { ...settledCard("routed"), routedToAvailable: true };
  card.event = { ...card.event, queued: true, message_id: "m1" };
  const detail = render(OPEN, { cards: [card] });
  expect(text(detail)).toContain("Queued");
  expect(byClass(detail, "zi-btn")[0].props.disabled).toBe(true);
});

test("ignoring a failed delivery takes precedence over a stale pending reason", () => {
  const card = settledCard("dismissed");
  card.event.pending_reason = "delivery_failed";
  const detail = render(OPEN, { cards: [card] });
  expect(text(detail)).toContain("Ignored");
  expect(text(detail)).not.toContain("Failed");
});

const HOOK = { name: "sentry-tienda", revision: "r1", problem: "owner_missing", target: { kind: "owner", name: "Old" } };

test("choosing an owner for an event of a broken hook asks about the next ones", () => {
  const onSendOwner = mock(() => {});
  const card = { ...CARD_WITH_OWNER, event: { ...EVENT, pending_reason: "owner_unavailable" } };
  const props = { cards: [card], onSendOwner, hooks: { loaded: true, hooks: [HOOK] } };
  let nodes = render(OPEN, props);
  byClasses(nodes, "zi-dest", "is-owner")[0].props.onClick();
  expect(onSendOwner).not.toHaveBeenCalled();

  // Decide's `picked` state, on that owner.
  const at = setters.findIndex((_, i) => { if (i < 7) return false; nodes = render({ ...OPEN, [i]: "own_1" }, props); return byClass(nodes, "zi-scope").length > 0; });
  expect(at).toBeGreaterThan(-1);
  const [once, always] = byClass(descendants(byClass(nodes, "zi-scope")[0]), "zi-btn");
  once.props.onClick();
  expect(onSendOwner).toHaveBeenLastCalledWith(EVENT.id, "own_1");
  always.props.onClick();
  expect(onSendOwner).toHaveBeenLastCalledWith(EVENT.id, "own_1", HOOK);
});

test("an event without a hook to change sends it at the first tap", () => {
  expect(byClass(render(OPEN, { cards: [CARD_WITH_OWNER] }), "zi-scope")).toHaveLength(0);
});

test("the list names the broken hook and opens where it is fixed", () => {
  const onHooks = mock(() => {});
  const nodes = render({}, { hooks: { loaded: true, hooks: [HOOK] }, onHooks });
  const [notice] = byClass(nodes, "zi-broken");
  expect(text(notice)).toContain("There is no owner called Old");
  descendants(notice).find((n) => n.type === "button").props.onClick();
  expect(onHooks).toHaveBeenCalledWith({ page: "target", name: "sentry-tienda" });
});
