// events.test.js — wake-on-event: what the inbox surface is built from.
//
// The routing sheet can only offer sessions that exist and can act on the
// event, and an arrival can only be announced when it is really news, so both
// are decided here — in the projection, not in a component — and pinned.
import { afterEach, expect, test } from "bun:test";
import { __resetEventAnnouncementsForTests, announceArrivals, dismissSource, eventCreateActionLabel, eventCreateSpec, inboxCards, inboxGroups, inboxHealth, inboxHealthSig, inboxPendingCount, inboxSig, inboxStatus, isOpenEventCandidate, loadEvents, loadEventDetail, openEventSession, pendingReasonLabel, retryEvents, routeEvent, routeEventToOwner } from "./events.js";
import { getToasts, removeToast } from "./notifications.js";
import { setState, store } from "./store.js";
import { allSessionIds, createTile, initIds } from "./tileTree.js";

const sessions = {
  a: { id: "a", title: "checkout bug", cwd: "/home/u/tienda", state: "idle", updated: 1000 },
  b: { id: "b", title: "invoice pdf", cwd: "/home/u/tienda", state: "running", updated: 3000 },
  old: { id: "old", title: "last week", cwd: "/home/u/tienda", state: "saved", updated: 10 },
  other: { id: "other", title: "moa serve", cwd: "/home/u/moa", state: "idle", updated: 5000 },
  broken: { id: "broken", title: "provider 429", cwd: "/home/u/tienda", state: "error", updated: 4000 },
  ask: { id: "ask", title: "needs a secret", cwd: "/home/u/tienda", state: "permission", updated: 3500 },
};

const event = (extra = {}) => ({
  id: "ev_1", source: "sentry-tienda", project: "/home/u/tienda",
  title: "Checkout 500s", state: "new", created: Date.now(), ...extra,
});

const owner = (extra = {}) => ({
  id: "own_1", name: "Tienda", root: "/home/u/tienda", codebase_key: "tienda",
  session_id: "own-sess", session_state: "idle", ...extra,
});

afterEach(() => {
  __resetEventAnnouncementsForTests();
  for (const toast of getToasts()) removeToast(toast.id);
});

test("the routing sheet offers the open sessions of the event's project, newest first", () => {
  const [card] = inboxCards(sessions, [event()]);
  expect(card.sessions.map((s) => s.id)).toEqual(["b", "a"]);
  expect(card.sessions[0]).toMatchObject({ id: "b", title: "invoice pdf" });
});

test("the routing sheet offers SessionRow card fields for its open sessions", () => {
  const withCardFields = {
    ...sessions,
    b: {
      ...sessions.b,
      last: "Running checks",
      origin: "sentry-tienda",
      needsLabel: "Needs you",
    },
  };
  const [card] = inboxCards(withCardFields, [event()]);
  expect(card.sessions[0]).toMatchObject({
    id: "b",
    title: "invoice pdf",
    state: "running",
    brief: "Running checks",
    path: "/home/u/tienda",
    origin: "sentry-tienda",
  });
});

// A saved session runs nothing; delivering there would file the event where no
// turn can pick it up. Error and permission match the backend: they are not
// open candidates either.
test("saved sessions and other projects are not offered", () => {
  const [card] = inboxCards(sessions, [event()]);
  expect(card.sessions.map((s) => s.id)).not.toContain("old");
  expect(card.sessions.map((s) => s.id)).not.toContain("other");
});

test("error and permission sessions are not offered, matching the backend", () => {
  const [card] = inboxCards(sessions, [event()]);
  expect(card.sessions.map((s) => s.id)).toEqual(["b", "a"]);
  expect(isOpenEventCandidate(sessions.broken)).toBe(false);
  expect(isOpenEventCandidate(sessions.ask)).toBe(false);
});

test("a project-less event offers every open session, newest first, still excluding error/permission/saved", () => {
  const [card] = inboxCards(sessions, [event({ project: "" })]);
  expect(card.sessions.map((s) => s.id)).toEqual(["other", "b", "a"]);
  expect(card.sessions[0].path).toBe("/home/u/moa");
});

test("a project with nothing open yields no targets, so the sheet falls back to New session", () => {
  const [card] = inboxCards(sessions, [event({ project: "/home/u/empty" })]);
  expect(card.sessions).toEqual([]);
});

test("the project's owner is offered as a destination once it has its own conversation", () => {
  const [card] = inboxCards(sessions, [event()], [owner()]);
  expect(card.owner).toMatchObject({ id: "own_1", name: "Tienda" });
});

test("every owner with a conversation is offered, the project's first then alphabetical", () => {
  const owners = [
    owner({ id: "own_z", name: "Zeta", root: "/home/u/zeta" }),
    owner({ id: "own_t", name: "Tablerim", root: "/home/u/tablerim" }),
    owner({ id: "own_x", name: "NoConv", root: "/home/u/x", session_id: "" }),
    owner(),
  ];
  const [card] = inboxCards(sessions, [event()], owners);
  expect(card.owners.map((o) => o.name)).toEqual(["Tienda", "Tablerim", "Zeta"]);
  const [orphan] = inboxCards(sessions, [event({ project: "", pending_reason: "owner_unavailable" })], owners);
  expect(orphan.owner).toBeNull();
  expect(orphan.owners.map((o) => o.name)).toEqual(["Tablerim", "Tienda", "Zeta"]);
});

test("an owner with no conversation yet is not offered", () => {
  const [card] = inboxCards(sessions, [event()], [owner({ session_id: "" })]);
  expect(card.owner).toBeNull();
});

test("an owner of a different project is not offered", () => {
  const [card] = inboxCards(sessions, [event()], [owner({ root: "/home/u/moa" })]);
  expect(card.owner).toBeNull();
});

test("a project-less event offers no owner destination", () => {
  const [card] = inboxCards(sessions, [event({ project: "" })], [owner()]);
  expect(card.owner).toBeNull();
});

test("a delivered event names the session it went to", () => {
  const [card] = inboxCards(sessions, [event({ state: "routed", routed_to: "b" })]);
  expect(card.routedToTitle).toBe("invoice pdf");
  expect(card.pending).toBe(false);
});

// The row still has to say something once the session it named is gone, so an
// unknown target degrades to an empty title the component phrases generically.
test("a delivered event whose session has disappeared keeps its row", () => {
  const [card] = inboxCards(sessions, [event({ state: "routed", routed_to: "vanished" })]);
  expect(card.routedToTitle).toBe("");
});

test("the badge counts only what still holds a decision", () => {
  const cards = inboxCards(sessions, [event(), event({ id: "ev_2", state: "routed", routed_to: "b" }), event({ id: "ev_3", state: "dismissed" })]);
  expect(inboxPendingCount(cards)).toBe(1);
});

// ── grouping ────────────────────────────────────────────────────────────────
// Waiting / Settled, not Pending / All: the badge is the length of Waiting,
// always, and settled rows stay as the receipt. Project is a datum on the
// row (projectName), not a third grouping level.

test("waiting and settled are two sections of one list", () => {
  const cards = inboxCards(sessions, [event(), event({ id: "ev_2", state: "routed", routed_to: "b" })]);
  const groups = inboxGroups(cards);
  expect(groups.map((g) => g.label)).toEqual(["Waiting", "Settled"]);
  expect(groups[0].cards.map((c) => c.event.id)).toEqual(["ev_1"]);
  expect(groups[1].cards.map((c) => c.event.id)).toEqual(["ev_2"]);
});

test("settled is omitted when nothing has been filed yet", () => {
  const groups = inboxGroups(inboxCards(sessions, [event()]));
  expect(groups.map((g) => g.label)).toEqual(["Waiting"]);
});

test("an empty inbox has no sections", () => {
  expect(inboxGroups([])).toEqual([]);
});

test("several projects still share Waiting / Settled, not a project header", () => {
  const groups = inboxGroups(inboxCards(sessions, [event(), event({ id: "ev_2", project: "/home/u/moa" })]));
  expect(groups).toHaveLength(1);
  expect(groups[0].label).toBe("Waiting");
  expect(groups[0].cards.map((c) => c.event.id).sort()).toEqual(["ev_1", "ev_2"]);
});

test("the row names the project by its last segment", () => {
  const [card] = inboxCards(sessions, [event()]);
  expect(card.projectName).toBe("tienda");
  expect(card.projectLabel).toBe("u/tienda");
});

test("rows are newest first", () => {
  const now = Date.now();
  const cards = inboxCards(sessions, [
    event({ id: "old", created: now - 3600000 }),
    event({ id: "new", created: now }),
  ]);
  expect(inboxGroups(cards)[0].cards.map((c) => c.event.id)).toEqual(["new", "old"]);
});

test("server ISO creation times sort newest first", () => {
  const cards = inboxCards(sessions, [
    event({ id: "old", created: "2026-09-03T09:00:00Z" }),
    event({ id: "new", created: "2026-09-03T10:00:00Z" }),
  ]);
  expect(inboxGroups(cards)[0].cards.map((c) => c.event.id)).toEqual(["new", "old"]);
});

// ── the change signal ───────────────────────────────────────────────────────
test("the signature changes when an event settles, so the chrome repaints", () => {
  const pending = inboxSig(inboxCards(sessions, [event()]));
  const routed = inboxSig(inboxCards(sessions, [event({ state: "routed", routed_to: "b" })]));
  expect(routed).not.toBe(pending);
});

test("the signature changes when the sessions the sheet would offer change", () => {
  const before = inboxSig(inboxCards(sessions, [event()]));
  const { b, ...closed } = sessions;
  const after = inboxSig(inboxCards(closed, [event()]));
  expect(after).not.toBe(before);
});

test("an unchanged inbox keeps its signature, so the roster poll does not repaint", () => {
  const ev = event();
  expect(inboxSig(inboxCards(sessions, [ev]))).toBe(inboxSig(inboxCards(sessions, [ev])));
});

test("the signature changes when the owner destination appears", () => {
  const ev = event();
  const before = inboxSig(inboxCards(sessions, [ev]));
  const after = inboxSig(inboxCards(sessions, [ev], [owner()]));
  expect(after).not.toBe(before);
});

// ── arrival announcements ───────────────────────────────────────────────────

test("a pending arrival is announced as waiting in the inbox, and opens it", () => {
  announceArrivals([event()]);
  const [toast] = getToasts();
  expect(toast.title).toBe("sentry-tienda · Checkout 500s");
  expect(toast.detail).toBe("waiting in Events");
  expect(typeof toast.onOpen).toBe("function");
  expect(toast.sessionId).toBeUndefined();
});

test("a delivered arrival names its session and opens it", () => {
  announceArrivals([event({ state: "routed", routed_to: "b" })]);
  const [toast] = getToasts();
  expect(toast.detail).toBe("→ session");
  expect(toast.sessionId).toBe("b");
});

// The block for this event is already on screen; a toast would announce
// something the user is looking at.
test("the conversation currently on screen is never toasted about", () => {
  expect(announceArrivals([event({ state: "routed", routed_to: "b" })], { visible: ["b"] })).toBeNull();
  expect(getToasts()).toHaveLength(0);
});

test("a burst inside the window collapses into one count", () => {
  const now = Date.now();
  announceArrivals([event({ id: "ev_1" })], { now });
  announceArrivals([event({ id: "ev_2" })], { now: now + 5000 });
  announceArrivals([event({ id: "ev_3" })], { now: now + 9000 });
  const toasts = getToasts();
  expect(toasts).toHaveLength(1);
  expect(toasts[0].title).toBe("3 new events");
});

// Past the window an arrival is news again on its own terms: an event an hour
// later must not be swallowed into the count of a burst nobody remembers. The
// earlier toast is left alone — it expires on its own 5 s timer.
test("an arrival past the window starts its own toast", () => {
  const now = Date.now();
  announceArrivals([event({ id: "ev_1" })], { now });
  announceArrivals([event({ id: "ev_2", title: "Later" })], { now: now + 61000 });
  const toasts = getToasts();
  expect(toasts.map((t) => t.title)).toEqual([
    "sentry-tienda · Checkout 500s",
    "sentry-tienda · Later",
  ]);
});

test("nothing new says nothing", () => {
  expect(announceArrivals([])).toBeNull();
  expect(getToasts()).toHaveLength(0);
});

test("bulk dismissal uses the server source endpoint and settles local pending rows", async () => {
  const requests = [];
  globalThis.fetch = async (path, options) => {
    requests.push({ path, options });
    return new Response(JSON.stringify({ dismissed: 2 }), { status: 200 });
  };
  setState({ events: [event(), event({ id: "ev_2" }), event({ id: "ev_3", source: "mail" })] });

  await dismissSource("sentry-tienda");

  expect(requests).toHaveLength(1);
  expect(requests[0].path).toBe("/api/events/dismiss");
  expect(JSON.parse(requests[0].options.body)).toEqual({ source: "sentry-tienda" });
  expect(store.get().events.map((item) => item.state)).toEqual(["dismissed", "dismissed", "new"]);
});

test("pending reason tokens map to a short muted phrase, unknowns stay hidden", () => {
  expect(pendingReasonLabel("many_sessions")).toBe("Several sessions are open. Choose one.");
  expect(pendingReasonLabel("inbox")).toBe("Its hook keeps events here. Choose where to send it.");
  expect(pendingReasonLabel("nope")).toBe("");
});

test("new session action names the snapshot model and omits thinking when unknown", () => {
  expect(eventCreateActionLabel({ create_model: "terra", create_thinking: "low" })).toBe("New session · Terra low");
  expect(eventCreateActionLabel({}, { defaultModel: "anthropic/claude-opus-4-8" })).toBe("New session · Opus");
  expect(eventCreateSpec({ create_model: "terra", create_thinking: "low" })).toEqual({ model: "terra", thinking: "low" });
  expect(eventCreateSpec({})).toEqual({});
});

test("routing an event opens its destination in the focused desktop tile", async () => {
  const tile = createTile();
  initIds(tile);
  const roster = [
    { id: "a", title: "Current", cwd: "/home/u/tienda", state: "idle" },
    { id: "b", title: "Destination", cwd: "/home/u/tienda", state: "idle" },
  ];
  setState({
    sessions: Object.fromEntries(roster.map((session) => [session.id, { ...session, messages: [], subagents: {} }])),
    tileTree: { ...tile, sessionId: "a" },
    focusedTile: tile.id,
    isMobile: false,
    inboxOpen: true,
    events: [event()],
  });
  globalThis.fetch = async (path) => {
    if (path === "/api/sessions") return new Response(JSON.stringify(roster), { status: 200 });
    return new Response(JSON.stringify(event({ state: "routed", routed_to: "b" })), { status: 200 });
  };

  await routeEvent("ev_1", "b");

  expect(allSessionIds(store.get().tileTree)).toEqual(["b"]);
  expect(store.get().inboxOpen).toBe(false);
});

test("routing an event to the owner posts owner_id on the existing route endpoint and opens its conversation", async () => {
  const tile = createTile();
  initIds(tile);
  const roster = [{ id: "a", title: "Current", cwd: "/home/u/tienda", state: "idle" }];
  setState({
    sessions: Object.fromEntries(roster.map((session) => [session.id, { ...session, messages: [], subagents: {} }])),
    tileTree: { ...tile, sessionId: "a" },
    focusedTile: tile.id,
    isMobile: false,
    inboxOpen: true,
    events: [event()],
  });
  const requests = [];
  globalThis.fetch = async (path, opts) => {
    requests.push({ path, opts });
    if (path === "/api/sessions") return new Response(JSON.stringify(roster), { status: 200 });
    return new Response(JSON.stringify(event({ state: "routed", routed_to: "own-sess" })), { status: 200 });
  };

  await routeEventToOwner("ev_1", "own_1");

  const routeRequest = requests.find((r) => r.path === "/api/events/ev_1/route");
  expect(routeRequest.opts.method).toBe("POST");
  expect(JSON.parse(routeRequest.opts.body)).toEqual({ owner_id: "own_1" });
  expect(store.get().inboxOpen).toBe(false);
});

test("a failed route keeps the row pending, the inbox open, and toasts the error", async () => {
  setState({ events: [event()], inboxOpen: true });
  globalThis.fetch = async () => new Response("session gone", { status: 404 });

  await expect(routeEvent("ev_1", "a")).rejects.toThrow();

  expect(store.get().events[0].state).toBe("new");
  expect(store.get().events[0].routed_to).toBeUndefined();
  expect(store.get().inboxOpen).toBe(true);
  const [toast] = getToasts();
  expect(toast.type).toBe("error");
  expect(toast.title).toBe("Could not send event");
});

// ── the failed load ─────────────────────────────────────────────────────────
// The bug these pin: loadEvents caught its failure into console.error and left
// `events` at []. The inbox then rendered "Nothing waiting." — the app telling
// the user the server had nothing for them when it had not managed to ask.
// Invert any of these (drop the error record, or default eventsLoaded to true)
// and they fail.

const OK_EVENTS = () => new Response(JSON.stringify([event()]), { status: 200 });
const FAIL = () => new Response("upstream is down", { status: 502 });

async function withFetch(handler, fn) {
  const real = globalThis.fetch;
  globalThis.fetch = handler;
  try { return await fn(); } finally { globalThis.fetch = real; }
}

function resetInboxHealth() {
  setState({ events: [], eventsLoaded: false, eventsError: null, eventsCheckedAt: null, eventsRetrying: false });
  __resetEventAnnouncementsForTests();
}

test("a first load that fails is recorded as an error, never as an empty inbox", async () => {
  resetInboxHealth();
  await withFetch(FAIL, () => loadEvents());

  const state = store.get();
  expect(state.eventsLoaded).toBe(false);
  expect(state.eventsError).toContain("/api/events");
  expect(state.eventsError).toContain("502");
  // The status is what the surface branches on: it must NOT be able to reach
  // the empty state ('ready' with no rows) from here.
  expect(inboxStatus(state)).toBe("error");
  expect(inboxStatus(state)).not.toBe("ready");
});

test("an inbox that loaded and then failed is stale, not empty and not broken", async () => {
  resetInboxHealth();
  await withFetch(OK_EVENTS, () => loadEvents());
  expect(inboxStatus(store.get())).toBe("ready");
  const loadedAt = store.get().eventsCheckedAt;
  expect(loadedAt).toBeGreaterThan(0);

  await withFetch(FAIL, () => loadEvents());
  const state = store.get();
  expect(inboxStatus(state)).toBe("stale");
  // The rows survive the failure: they are still the best thing known.
  expect(state.events).toHaveLength(1);
  // And the clock does not move: "last checked" must name the last SUCCESS.
  expect(state.eventsCheckedAt).toBe(loadedAt);
});

test("nothing known and nothing failed is loading, not empty", () => {
  resetInboxHealth();
  expect(inboxStatus(store.get())).toBe("loading");
});

test("an empty list is only claimed after a load actually succeeded", async () => {
  resetInboxHealth();
  await withFetch(() => new Response("[]", { status: 200 }), () => loadEvents());
  const state = store.get();
  expect(inboxStatus(state)).toBe("ready");
  expect(state.events).toHaveLength(0);
  expect(state.eventsError).toBeNull();
});

test("a success after a failure clears the error and the inbox is trusted again", async () => {
  resetInboxHealth();
  await withFetch(FAIL, () => loadEvents());
  expect(inboxStatus(store.get())).toBe("error");

  await withFetch(OK_EVENTS, () => retryEvents());
  const state = store.get();
  expect(inboxStatus(state)).toBe("ready");
  expect(state.eventsError).toBeNull();
  expect(state.eventsRetrying).toBe(false);
});

test("a retry keeps the failure visible while it is in flight", async () => {
  resetInboxHealth();
  await withFetch(FAIL, () => loadEvents());

  let seenDuringFlight = null;
  await withFetch(async () => {
    // What the surface would render at this instant: still the error, plus a
    // retry in progress. Clearing the error first would blink the state.
    seenDuringFlight = inboxHealth(store.get());
    return OK_EVENTS();
  }, () => retryEvents());

  expect(seenDuringFlight.status).toBe("error");
  expect(seenDuringFlight.retrying).toBe(true);
  expect(inboxStatus(store.get())).toBe("ready");
});

test("inboxHealth carries what a failed inbox has to state", async () => {
  resetInboxHealth();
  await withFetch(FAIL, () => loadEvents());
  const health = inboxHealth(store.get());
  expect(health.status).toBe("error");
  expect(health.error).toContain("502");
  expect(inboxHealthSig(health)).not.toBe(inboxHealthSig({ status: "ready", error: "", checkedAt: null }));
});

test("event details load the full stored body and opaque payload on demand", async () => {
  const previous = globalThis.fetch;
  const full = event({ body: "x".repeat(20000), payload: { id: 123 } });
  try {
    globalThis.fetch = async (path, opts) => {
      expect(path).toBe("/api/events/ev_1");
      expect(opts.method).toBe("GET");
      return Response.json(full);
    };
    expect(await loadEventDetail(full.id)).toEqual(full);
  } finally {
    globalThis.fetch = previous;
  }
});

test("a routed owner's event uses the actual owner destination, not a suggested project session", () => {
  const [card] = inboxCards({ ...sessions, "own-sess": { id: "own-sess", kind: "owner" } }, [
    event({ state: "routed", routed_to: "own-sess", suggested: "a" }),
  ], [owner()]);
  expect(card).toMatchObject({ routedToTitle: "Tienda", routedToOwner: true, routedToAvailable: true });
});

for (const isMobile of [true, false]) {
  test(`openEventSession uses the search jump only for a known message (mobile: ${isMobile})`, async () => {
    const prev = store.get();
    const tile = createTile();
    initIds(tile);
    try {
      setState({ sessions, tileTree: tile, focusedTile: tile.id, isMobile, inboxOpen: true, messageJump: null });
      await openEventSession("a");
      expect(store.get().messageJump).toBeNull();
      expect(store.get().inboxOpen).toBe(false);
      setState({ inboxOpen: true });
      await openEventSession("b", "m1");
      expect(store.get().inboxOpen).toBe(false);
      expect(isMobile ? store.get().activeSession : allSessionIds(store.get().tileTree)[0]).toBe("b");
      expect(store.get().messageJump).toMatchObject({ sessionId: "b", msgId: "m1" });
    } finally {
      setState(prev);
    }
  });
}

test("editing only a destination owner's tone repaints its face", () => {
  const sig = (tone) => inboxSig(inboxCards(sessions, [event()], [owner({ avatar: { shape: "drop", color: "sky", tone } })]));
  expect(sig("pale")).not.toBe(sig("dark"));
});
