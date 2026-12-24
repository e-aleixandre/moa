import { expect, test } from "bun:test";
import { readFileSync } from "fs";
import {
  bookTree, childGroup, childrenSummary, groupChildren, ownerDotState, ownerLine,
  ownerOfSession, ownerRows, ownerRowState, ownersWaiting, ownerSignal, ownerState,
  waitingChildren, worstOwnerState, splitOwners,
} from "./owners-model.js";

const child = (over) => ({ id: "c", title: "t", state: "idle", ...over });

// The three children the row tests are written against.
const running = child({ id: "r", state: "running" });
const unread = child({ id: "u", state: "idle", unseen: true });
const waiting = child({ id: "w", state: "permission" });

test("a stopped child is waiting even when it also has an unread result", () => {
  // Reading the result does not unblock it, so "waiting" wins.
  expect(childGroup(child({ state: "permission", unseen: true }))).toBe("waiting");
  expect(childGroup(child({ state: "error" }))).toBe("waiting");
});

test("unread, working and idle fall in that order", () => {
  expect(childGroup(child({ state: "idle", unseen: true }))).toBe("unread");
  expect(childGroup(child({ state: "running" }))).toBe("working");
  expect(childGroup(child({ state: "idle" }))).toBe("idle");
  expect(childGroup(child({ state: "saved" }))).toBe("idle");
});

test("groups come back in reading order and empty ones are dropped", () => {
  const groups = groupChildren([
    child({ id: "a", state: "running" }),
    child({ id: "b", state: "permission" }),
    child({ id: "c", state: "idle" }),
  ]);
  expect(groups.map((g) => g.key)).toEqual(["waiting", "working", "idle"]);
  expect(groups[0].children.map((c) => c.id)).toEqual(["b"]);
});

test("the summary counts live children and what has stopped", () => {
  const sum = childrenSummary([
    child({ state: "running" }),
    child({ state: "permission" }),
    child({ state: "saved" }),
  ]);
  expect(sum).toMatchObject({ live: 2, waiting: 1, tone: "yellow" });
});

test("unread wins only when nothing is waiting, and is mauve", () => {
  const sum = childrenSummary([child({ state: "idle", unseen: true }), child({ state: "running" })]);
  expect(sum).toMatchObject({ waiting: 0, unread: 1, tone: "mauve" });
});

test("an owner with no sessions has no child counts", () => {
  expect(childrenSummary([])).toMatchObject({ live: 0, working: 0, waiting: 0, unread: 0 });
});

test("the owner's dot is its conversation's state, and saved is not a state to draw", () => {
  expect(ownerRowState({ session_state: "permission" })).toBe("permission");
  expect(ownerRowState({ session_state: "saved" })).toBe("saved");
  expect(ownerRowState({})).toBe("idle");
});

test("an owner wants you through its own conversation or through a stopped child", () => {
  const owners = [
    { session_state: "idle", children: [child({ state: "permission" })] },
    { session_state: "permission", children: [] },
    { session_state: "running", children: [child({ state: "running" })] },
  ];
  expect(ownersWaiting(owners)).toBe(2);
});

test("the triage rows under an owner are only what has stopped, capped", () => {
  // A running child here would be the session list drawn twice: the Owners
  // mode sits BESIDE Recent, it does not replace it.
  const owner = {
    children: [
      child({ id: "a", state: "permission" }),
      child({ id: "b", state: "running" }),
      child({ id: "c", state: "error" }),
      child({ id: "d", state: "idle", unseen: true }),
      child({ id: "e", state: "error" }),
      child({ id: "f", state: "permission" }),
    ],
  };
  expect(waitingChildren(owner).map((c) => c.id)).toEqual(["a", "c", "e"]);
  expect(waitingChildren({ children: [] })).toEqual([]);
  expect(waitingChildren(null)).toEqual([]);
});

test("the book reads index first, loose files next, then one section per directory", () => {
  const tree = bookTree([
    { path: "areas/importacion.md" },
    { path: "people.md" },
    { path: "PROJECT.md" },
    { path: "decisions/2026-08-01-vale-basta.md" },
  ]);
  expect(tree.index.map((f) => f.path)).toEqual(["PROJECT.md"]);
  // The loose section is first and unlabelled: a headed section followed by
  // headless rows makes those rows read as its tail.
  expect(tree.sections.map((s) => s.dir)).toEqual(["", "areas", "decisions"]);
  expect(tree.sections[0].label).toBe("");
});

/* ── The roster join: an owner's children come from the sessions we hold ── */

test("ownerRows attaches each owner's children out of the roster", () => {
  const sessions = {
    a: { id: "a", title: "imports", state: "permission", cwd: "/p", ownerId: "own_1", updated: 200 },
    b: { id: "b", title: "stock", state: "running", cwd: "/p", ownerId: "own_1", updated: 300 },
    c: { id: "c", title: "elsewhere", state: "idle", cwd: "/q", ownerId: "own_2", updated: 100 },
    d: { id: "d", title: "ownerless", state: "idle", cwd: "/r", updated: 50 },
    // The owner's OWN conversation carries no ownerId, but guard it anyway:
    // an owner listed under itself would be one of its own rows.
    o: { id: "o", title: "Winerim", state: "idle", kind: "owner", ownerId: "own_1", updated: 400 },
  };
  const rows = ownerRows([{ id: "own_1", name: "Winerim" }, { id: "own_2", name: "moa" }], sessions);
  expect(rows[0].children.map((c) => c.id)).toEqual(["b", "a"]); // newest first
  expect(rows[1].children.map((c) => c.id)).toEqual(["c"]);
  // And the groups the dossier draws come from the same rows.
  expect(groupChildren(rows[0].children).map((g) => g.key)).toEqual(["waiting", "working"]);
});

test("the working count includes running children with an unread result", () => {
  // Two running children, one of them unseen: its dot is mauve, but it is still
  // running, and the owner's conversation tray counts it among the sessions.
  const sessions = {
    a: { id: "a", title: "incident", state: "running", unseen: true, ownerId: "own_1", updated: 300 },
    b: { id: "b", title: "feature", state: "running", ownerId: "own_1", updated: 200 },
    c: { id: "c", title: "review", state: "idle", unseen: true, ownerId: "own_1", updated: 100 },
    d: { id: "d", title: "iread", state: "running", unseen: true, ownerId: "own_2", updated: 100 },
  };
  const [winerim, iread] = ownerRows([{ id: "own_1", name: "Winerim" }, { id: "own_2", name: "iRead" }], sessions);
  expect(childrenSummary(winerim.children).working).toBe(2);
  expect(ownerLine(winerim).lead).toEqual({ tone: "blue", text: "2 working" });
  expect(ownerLine(iread).lead).toEqual({ tone: "blue", text: "1 working" });
});

test("a working child with an unread result stays under working, with its unread dot", () => {
  const [row] = ownerRows([{ id: "own_1", name: "W" }], {
    a: { id: "a", title: "busy", state: "running", unseen: true, ownerId: "own_1", updated: 300 },
    b: { id: "b", title: "done", state: "idle", unseen: true, ownerId: "own_1", updated: 200 },
  });
  const busy = row.children.find((c) => c.id === "a");
  expect(busy.state).toBe("unseen");
  expect(childGroup(busy)).toBe("working");
  expect(childGroup(row.children.find((c) => c.id === "b"))).toBe("unread");
  expect(groupChildren(row.children).map((g) => [g.key, g.children.map((c) => c.id)]))
    .toEqual([["unread", ["b"]], ["working", ["a"]]]);
});

test("a running child that waits on you is counted as waiting, not working", () => {
  const [row] = ownerRows([{ id: "own_1", name: "W" }], {
    a: { id: "a", title: "asks", state: "running", pendingAsk: { id: "q" }, ownerId: "own_1", updated: 1 },
  });
  expect(childrenSummary(row.children)).toMatchObject({ working: 0, waiting: 1 });
});

test("a session detached from its owner is not in its row nor its tally", () => {
  const sessions = {
    a: { id: "a", title: "kept", state: "running", ownerId: "own_1", updated: 200 },
    // The server sends the detached fields INSTEAD of ownerId.
    d: { id: "d", title: "private", state: "permission", detachedOwnerId: "own_1", detachedOwnerName: "Winerim", updated: 300 },
  };
  const [row] = ownerRows([{ id: "own_1", name: "Winerim" }], sessions);
  expect(row.children.map((c) => c.id)).toEqual(["a"]);
  expect(childrenSummary(row.children).waiting).toBe(0);
  expect(ownersWaiting([row])).toBe(0);
  expect(ownerOfSession([row], sessions.d)).toBeNull();
});

test("a child row speaks the session list's own vocabulary", () => {
  const rows = ownerRows([{ id: "own_1", name: "W" }], {
    a: { id: "a", title: "imports", state: "permission", ownerId: "own_1", updated: Date.now() },
  });
  const child = rows[0].children[0];
  // Same dot and same reason line the sidebar paints, so the two surfaces
  // cannot disagree about which session is waiting.
  expect(child.state).toBe("permission");
  expect(child.brief).toBe("Needs your answer");
  expect(child.briefTone).toBe("yellow");
});

test("ownerOfSession finds the owner a child names, and nothing for an orphan", () => {
  const owners = [{ id: "own_1", name: "Winerim", session_id: "s-own" }];
  expect(ownerOfSession(owners, { id: "a", ownerId: "own_1" })?.name).toBe("Winerim");
  expect(ownerOfSession(owners, { id: "b" })).toBeNull();
  expect(ownerOfSession(owners, { id: "c", ownerId: "own_gone" })).toBeNull();
});

/* ── The owner's row (iteration 3) ───────────────────────────────────────
   An owner's state is painted where it lives, so these are the sentences the
   row can say — and the rule that its own state and its children's are TWO
   clauses, because they are two different conversations. */

// The state language (decisions/lenguaje-de-estado.md): an idle owner's count
// says what its children are doing, in words and colour, and the owner's dot
// keeps speaking only about the owner.
const idleChild = child({ id: "i", state: "idle" });

test("an idle owner whose children are all stopped says nothing but its name", () => {
  const owner = { session_state: "idle", children: [idleChild, unread, child({ id: "s", state: "saved" })] };
  const line = ownerLine(owner);
  expect(line.lead).toBe(null);
  expect(line.tail).toBe("");
  expect(line.stated).toBe(false);
  expect(ownerDotState(owner)).toBe("idle");
});

test("an idle owner with children running says how many work, in blue", () => {
  const owner = { session_state: "idle", children: [running, child({ id: "r2", state: "running", unseen: true }), idleChild] };
  const line = ownerLine(owner);
  expect(line.lead).toEqual({ tone: "blue", text: "2 working" });
  expect(line.tail).toBe("");
  // The children's work never borrows the owner's dot.
  expect(ownerDotState(owner)).toBe("idle");
});

test("a waiting child adds the amber clause beside the count, on the same line", () => {
  const owner = { session_state: "idle", children: [running, running, waiting, child({ id: "e", state: "error" }), idleChild] };
  const line = ownerLine(owner);
  expect(line.lead).toEqual({ tone: "blue", text: "2 working" });
  expect(line.tail).toBe("2 waiting on you");
  expect(line.stated).toBe(false);
  expect(ownerDotState(owner)).toBe("idle");
  // Nothing running: no count, the amber clause speaks alone.
  expect(ownerLine({ session_state: "idle", children: [waiting, idleChild] })).toEqual({
    lead: null, tail: "1 waiting on you", stated: false,
  });
});

// With every child stopped the row is the name: no empty second line, no
// orphan separator, and an accessible name that does not say "live" either.
test("the owner row drops its second line when there is nothing to say", () => {
  const src = readFileSync(new URL("../components/Owners/OwnerRow.jsx", import.meta.url), "utf8");
  expect(src).toMatch(/\{signal && \(\s*<span class="zl-row-l2">/);
  expect(src).not.toMatch(/ live`/);
  const all = ownerLine({ session_state: "idle", children: [idleChild, child({ id: "i2", state: "idle" })] });
  expect(all).toEqual({ lead: null, tail: "", stated: false });
  expect(ownerLine({ session_state: "idle", children: [] }).lead).toBe(null);
  expect(ownerSignal({ session_state: "idle", children: [idleChild] })).toBe(null);
});

test("the owner detail reuses the row clauses and omits its stopped summary", () => {
  const src = readFileSync(new URL("../components/Owners/Owners.jsx", import.meta.url), "utf8");
  expect(src).toMatch(/const \{ lead, tail \} = ownerLine\(owner\)/);
  expect(src).toMatch(/if \(!lead && !tail\) return null/);
  expect(src).toMatch(/lead && tail && <span class="ow-sum-sep"/);
  expect(ownerLine({ session_state: "idle", children: [running, waiting] })).toEqual({
    lead: { tone: "blue", text: "1 working" }, tail: "1 waiting on you", stated: false,
  });
  expect(ownerLine({ session_state: "idle", children: [idleChild] })).toEqual({
    lead: null, tail: "", stated: false,
  });
});

test("the owner row wears no mark per session and colours its one clause", () => {
  const src = readFileSync(new URL("../components/Owners/OwnerRow.jsx", import.meta.url), "utf8");
  expect(src).toMatch(/tone-\$\{signal\.tone\}/);
  expect(src).toMatch(/<Dot state=\{SIGNAL_DOT\[signal\.tone\]\} \/>/);
  expect(src).not.toMatch(/children\.map/);
  // One clause, two lines at most: no address line, no waiting tail.
  expect(src).not.toMatch(/zl-row-l3|ow-orow-path|ow-orow-wait/);
  const css = readFileSync(new URL("../components/Owners/OwnerRow.css", import.meta.url), "utf8");
  expect(css).toMatch(/\.zl-row-brief\.tone-blue\s*\{\s*color:\s*var\(--blue\)/);
});

test("a working owner reads blue, and its blocked children stay amber beside it", () => {
  const owner = { session_state: "running", ownReason: "Running · 3m", children: [waiting, running] };
  const line = ownerLine(owner);
  expect(ownerState(owner)).toBe("working");
  expect(line.lead).toEqual({ tone: "blue", text: "Running · 3m" });
  // The two facts never merge: the owner is working, one of its sessions is
  // stopped, and a single badge would lose which one to go and unblock.
  expect(line.tail).toBe("1 waiting on you");
  expect(line.stated).toBe(true);
});

test("an owner that asked you takes amber and says what it asked", () => {
  const owner = { session_state: "permission", ownReason: "Needs your answer", children: [] };
  expect(ownerState(owner)).toBe("asks");
  expect(ownerDotState(owner)).toBe("permission");
  expect(ownerLine(owner).lead).toEqual({ tone: "yellow", text: "Needs your answer" });
});

test("an unread owner is mauve, which is what mauve already means here", () => {
  const owner = { session_state: "idle", unseen: true, children: [] };
  expect(ownerState(owner)).toBe("unread");
  expect(ownerDotState(owner)).toBe("unseen");
  expect(ownerLine(owner).lead.tone).toBe("mauve");
});

test("a parked owner neither counts sessions it is not watching nor says Saved", () => {
  const owner = { session_state: "saved", children: [running, running] };
  expect(ownerState(owner)).toBe("saved");
  expect(ownerLine(owner).lead).toBeNull();
});

test("a collapsed Owners heading shows the most urgent thing it hides, and only that", () => {
  const idle = { id: "a", session_state: "idle", children: [] };
  const working = { id: "b", session_state: "running", children: [] };
  const asking = { id: "c", session_state: "permission", children: [] };
  expect(worstOwnerState([idle])).toBe(null); // nothing to say
  expect(worstOwnerState([idle, working])).toBe("running");
  expect(worstOwnerState([idle, working, asking])).toBe("permission");
  // A child that has stopped is the owner's business too: it is what you have
  // to act on, so a folded heading must not hide it behind an idle owner.
  expect(worstOwnerState([{ id: "d", session_state: "idle", children: [waiting] }])).toBe("permission");
});

test("ownerRows picks the owner's own conversation out of the roster when it is there", () => {
  const owners = [{ id: "o1", name: "moa", session_id: "s-own", session_state: "idle" }];
  const sessions = {
    "s-own": { id: "s-own", kind: "owner", state: "permission", unseen: true, updated: 10 },
    c1: { id: "c1", ownerId: "o1", state: "running", updated: 20 },
  };
  const [row] = ownerRows(owners, sessions, 30);
  expect(ownerState(row)).toBe("asks");
  expect(row.unseen).toBe(true);
  expect(row.ownReason).toBe("Needs your answer");
  // The owner's own session is never one of its children.
  expect(row.children.map((c) => c.id)).toEqual(["c1"]);
  // Its conversation may simply not be loaded: the row claims nothing then.
  const [bare] = ownerRows(owners, { c1: sessions.c1 }, 30);
  expect(bare.unseen).toBe(false);
  expect(bare.ownReason).toBe("");
});

test("ownerRows uses its loaded conversation's live state over the owner snapshot", () => {
  const [row] = ownerRows(
    [{ id: "o1", name: "Alpha", session_id: "s-own", session_state: "idle" }],
    { "s-own": { id: "s-own", state: "running", updated: 10 } },
    30,
  );
  expect(ownerState(row)).toBe("working");
});

/* ── Closed owners ───────────────────────────────────────────────────────── */

const own = (over) => ({ id: "o", name: "O", session_state: "saved", children: [], ...over });

test("an owner whose session is not loaded is closed; a loaded one stays in the column", () => {
  const { top, closed } = splitOwners([
    own({ id: "a", session_state: "idle" }),
    own({ id: "b", session_state: "saved" }),
    own({ id: "c", session_state: "running" }),
  ]);
  expect(top.map((o) => o.id)).toEqual(["a", "c"]);
  expect(closed.map((o) => o.id)).toEqual(["b"]);
});

test("a woken owner leaves the closed group", () => {
  const rows = ownerRows(
    [{ id: "o1", name: "A", session_id: "s", session_state: "saved" }],
    { s: { id: "s", state: "idle", updated: 5 } },
  );
  expect(splitOwners(rows).closed).toEqual([]);
});

// The sidebar count and the LiveBar tally must say the same number: both read
// idleWithBackgroundJobs, so an idle child with live jobs is "working" in both.
import { liveTrayAgents } from "./stream-model.js";

const bgSession = (id, over) => ({
  id, title: id, state: "idle", ownerId: "own_1", updated: 1, jobsFrom: "roster", backgroundJobs: 0, ...over,
});
const trayOwner = { id: "own_1", name: "Winerim", session_id: "os" };

function summaryAndTray(sessions) {
  const [row] = ownerRows([trayOwner], sessions);
  const tray = liveTrayAgents({ id: "os", messages: [], subagents: {} }, sessions, [trayOwner]);
  return { row, summary: childrenSummary(row.children), tray };
}

test("idle children with live background jobs count as working, as the tally lists them", () => {
  const { row, summary, tray } = summaryAndTray({
    a: bgSession("a", { state: "running" }),
    b: bgSession("b", { state: "running" }),
    c: bgSession("c", { state: "running" }),
    d: bgSession("d", { backgroundJobs: 2 }),
    e: bgSession("e", { backgroundJobs: 1, unseen: true }),
  });
  expect(summary.working).toBe(5);
  expect(ownerLine(row).lead).toEqual({ tone: "blue", text: "5 working" });
  expect(tray.length).toBe(5);
  // Their own state in the list does not change: still idle.
  expect(tray.find((c) => c.id === "d").state).toBe("idle");
});

test("an errored child with live jobs is waiting, never also working", () => {
  const { summary, tray } = summaryAndTray({
    a: bgSession("a", { state: "error", backgroundJobs: 2 }),
  });
  expect(summary).toMatchObject({ waiting: 1, working: 0 });
  expect(tray.length).toBe(1);
});

test("idle children without jobs say nothing", () => {
  const { row, summary, tray } = summaryAndTray({
    a: bgSession("a"), b: bgSession("b", { backgroundJobs: 0 }),
  });
  expect(summary.working).toBe(0);
  expect(ownerLine(row).lead).toBeFalsy();
  expect(tray.length).toBe(0);
});

/* ── Dormant owners ──────────────────────────────────────────────────────── */

const DAY = 24 * 60 * 60 * 1000;
const T = 100 * DAY;
const dormantRows = (sessions, ownerOver = {}) => ownerRows(
  [{ id: "o1", name: "A", session_id: "os", session_state: "idle", ...ownerOver }],
  { os: { id: "os", kind: "owner", state: "idle", updated: T - 8 * DAY }, ...sessions },
  T,
);

test("an idle owner untouched for over a week is dormant, not closed", () => {
  const { top, closed, dormant } = splitOwners(dormantRows({}), T);
  expect(dormant.map((o) => o.id)).toEqual(["o1"]);
  expect(top).toEqual([]);
  expect(closed).toEqual([]);
});

test("a recent child keeps its owner out of dormant", () => {
  const rows = dormantRows({ c: { id: "c", state: "idle", ownerId: "o1", updated: T - DAY } });
  expect(splitOwners(rows, T).dormant).toEqual([]);
});

test("an owner with nothing known about its age is never dormant", () => {
  const rows = ownerRows([{ id: "o1", name: "A", session_id: "os", session_state: "idle" }], { os: { id: "os", kind: "owner", state: "idle" } }, T);
  expect(splitOwners(rows, T).dormant).toEqual([]);
});

test.each([
  ["a child waiting on you", { c: { id: "c", state: "permission", ownerId: "o1", updated: 1 } }, {}],
  ["a child working", { c: { id: "c", state: "running", ownerId: "o1", updated: 1 } }, {}],
  ["a child with an unread result", { c: { id: "c", state: "idle", unseen: true, ownerId: "o1", updated: 1 } }, {}],
  ["its own conversation unread", { os: { id: "os", kind: "owner", state: "idle", unseen: true, updated: T - 9 * DAY } }, {}],
  ["its own conversation running", { os: { id: "os", kind: "owner", state: "running", updated: T - 9 * DAY } }, {}],
  ["its own conversation asking", { os: { id: "os", kind: "owner", state: "permission", updated: T - 9 * DAY } }, {}],
])("%s brings an old owner back to the active list", (_name, sessions) => {
  const { top, dormant } = splitOwners(dormantRows(sessions), T);
  expect(dormant).toEqual([]);
  expect(top.map((o) => o.id)).toEqual(["o1"]);
});

test("a request to talk brings a dormant owner back", () => {
  const rows = ownerRows(
    [{ id: "o1", name: "A", session_id: "os", session_state: "idle" }],
    { os: { id: "os", kind: "owner", state: "idle", updated: T - 9 * DAY } },
    T, new Set(["o1"]),
  );
  expect(splitOwners(rows, T).dormant).toEqual([]);
});

// ownerSignal: waiting > unread > working > nothing.
test("ownerSignal says an owner's own question first, in amber", () => {
  const owner = { session_state: "permission", ownReason: "Needs your answer", unseen: true, children: [running] };
  expect(ownerSignal(owner)).toEqual({ text: "Needs your answer", tone: "yellow" });
  expect(ownerSignal({ session_state: "permission", children: [] })).toEqual({ text: "Asks you", tone: "yellow" });
});

test("ownerSignal: wants to talk and blocked children are waiting on you", () => {
  expect(ownerSignal({ session_state: "idle", wantsToTalk: true, children: [] }))
    .toEqual({ text: "wants to talk", tone: "yellow" });
  expect(ownerSignal({ session_state: "idle", waitingCount: 1, children: [waiting] }))
    .toEqual({ text: "1 needs you", tone: "yellow" });
  expect(ownerSignal({ session_state: "idle", waitingCount: 1, children: [waiting, child({ id: "w2", state: "error" })] }))
    .toEqual({ text: "1 needs you · 1 stopped", tone: "yellow" });
  expect(ownerSignal({ session_state: "idle", children: [child({ id: "w2", state: "error" })] }))
    .toEqual({ text: "1 stopped", tone: "yellow" });
  const locked = child({ id: "l", state: "permission", lock: true });
  expect(ownerSignal({ session_state: "idle", waitingCount: 1, children: [locked] }))
    .toEqual({ text: "1 needs a password", tone: "yellow" });
  expect(ownerSignal({ session_state: "idle", waitingCount: 2, children: [locked, { ...locked, id: "l2" }] }))
    .toEqual({ text: "2 need a password", tone: "yellow" });
});

test("ownerSignal: waiting beats unread and working", () => {
  expect(ownerSignal({ session_state: "idle", unseen: true, waitingCount: 1, children: [waiting, running] }).tone).toBe("yellow");
});

test("ownerSignal: an unread owner is mauve and beats working", () => {
  expect(ownerSignal({ session_state: "idle", unseen: true, children: [running] }))
    .toEqual({ text: "Finished · unread", tone: "mauve" });
});

test("ownerSignal: working counts running and background children, else says Working", () => {
  expect(ownerSignal({ session_state: "idle", children: [running, child({ id: "b", background: true })] }))
    .toEqual({ text: "2 working", tone: "blue" });
  expect(ownerSignal({ session_state: "running", children: [] })).toEqual({ text: "Working", tone: "blue" });
});

test("ownerSignal is null when everything is stopped, parked owners included", () => {
  expect(ownerSignal({ session_state: "idle", children: [idleChild] })).toBe(null);
  expect(ownerSignal({ session_state: "idle", children: [] })).toBe(null);
  expect(ownerSignal({ session_state: "saved", children: [running] })).toBe(null);
});

test("an error face has matching words before the owner's session loads", () => {
  const [row] = ownerRows([{ session_id: "o", session_state: "error" }], {});
  expect(ownerState(row)).toBe("asks");
  expect(ownerSignal(row)).toEqual({ text: "Stopped with an error", tone: "yellow" });
  expect(ownerLine(row).lead.text).toBe("Stopped with an error");
});

for (const [label, session, ids, expected] of [
  ["loaded async question", { questionIds: ["q"] }, [], "Needs your answer"],
  ["unloaded async question", null, ["q"], "Asks you"],
  ["roster ahead of loaded conversation", {}, ["q"], "Asks you"],
  ["permission", { pendingPerm: { id: "p" } }, [], "Needs your answer"],
  ["blocking question", { pendingAsk: { id: "a" } }, [], "Needs your answer"],
  ["no question", {}, [], "Stopped with an error"],
]) {
  test(`an owner's error with ${label}: words, face and urgency`, () => {
    const owner = { session_id: "o", session_state: "error", open_question_ids: ids };
    const sessions = session ? { o: { id: "o", state: "error", kind: "owner", origin: "owner", ...session } } : {};
    const [row] = ownerRows([owner], sessions);
    expect(ownerSignal(row)).toEqual({ text: expected, tone: "yellow" });
    expect(ownerLine(row).lead.text).toBe(expected);
    expect(row.session_state).toBe(expected === "Stopped with an error" ? "error" : "permission");
    expect(ownerState(row)).toBe("asks");
    expect(ownersWaiting([row])).toBe(1);
    expect(owner.session_state).toBe("error");
  });
}
