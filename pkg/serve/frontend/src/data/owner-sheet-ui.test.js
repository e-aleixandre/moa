import { test, expect } from "bun:test";
import {
  closeSessionPanel,
  openSessionPanel,
  ownerBookVerdict,
  ownerOverviewVerdict,
  ownerTelemetryStrip,
  panelPageParent,
  setSessionPanelPage,
} from "./session-panel.js";
import { filterOverviewChildren, overviewFilterCounts, resolveOverviewFilter } from "./owners-model.js";

test("ownerTelemetryStrip formats real metrics and omits missing or zero values", () => {
  expect(ownerTelemetryStrip({})).toEqual([]);
  expect(ownerTelemetryStrip({ runTokensUp: 0, runTokensDown: 0, costUSD: 0, contextPercent: 0 })).toEqual([]);

  const strip = ownerTelemetryStrip({
    runTokensUp: 100_000,
    runTokensDown: 42_000,
    costUSD: 1.84,
    contextPercent: 87.6,
  });
  expect(strip.map((i) => i.id)).toEqual(["tokens", "spend", "context"]);
  expect(strip[0].value).toBe("142k");
  expect(strip[1].value).toBe("$1.84");
  expect(strip[2]).toMatchObject({ value: "88%", warn: true });
});

test("ownerOverviewVerdict summarises waiting, running, and unread children", () => {
  expect(ownerOverviewVerdict({ children: [] }).text).toBe("");
  expect(ownerOverviewVerdict({
    children: [
      { id: "1", state: "permission" },
      { id: "2", state: "running", running: true },
      { id: "3", state: "running", running: true },
    ],
  })).toEqual({ text: "1 waiting · 2 running", warn: true, tone: "warn", dot: "yellow" });

  expect(ownerOverviewVerdict({
    children: [{ id: "1", state: "running", running: true }],
  })).toEqual({ text: "1 running", warn: false, tone: "", dot: "blue" });

  expect(ownerOverviewVerdict({
    children: [{ id: "1", state: "idle", unseen: true }],
  })).toEqual({ text: "1 unread", warn: false, tone: "", dot: "mauve" });
});

test("ownerBookVerdict is silent before load and counts pages, not the archive, once loaded", () => {
  expect(ownerBookVerdict([], false)).toBe("");
  expect(ownerBookVerdict([{ path: "PROJECT.md" }], false)).toBe("");
  expect(ownerBookVerdict([{ path: "PROJECT.md" }], true)).toBe("1 page");
  expect(ownerBookVerdict([{ path: "PROJECT.md" }, { path: "decisions/a.md" }, { path: "archivo/b.md" }], true)).toBe("2 pages");
});

test("overviewFilterCounts and filterOverviewChildren partition active and idle sessions", () => {
  const children = [
    { id: "w1", state: "permission" },
    { id: "r1", state: "running", running: true },
    { id: "r2", state: "running", running: true },
    { id: "u1", state: "idle", unseen: true },
    { id: "i1", state: "idle" },
  ];
  expect(overviewFilterCounts(children)).toEqual({
    all: 5,
    waiting: 1,
    working: 2,
    unread: 1,
    idle: 2,
  });

  const all = filterOverviewChildren(children, "all");
  expect(all.waiting.children).toHaveLength(1);
  expect(all.working.children).toHaveLength(2);
  expect(all.idleChildren).toHaveLength(2);
  expect(all.unreadCount).toBe(1);
  expect(all.hasActive).toBe(true);

  const onlyWaiting = filterOverviewChildren(children, "waiting");
  expect(onlyWaiting.waiting.children).toHaveLength(1);
  expect(onlyWaiting.working).toBeNull();
  expect(onlyWaiting.idleChildren).toHaveLength(0);

  const onlyIdle = filterOverviewChildren(children, "idle");
  expect(onlyIdle.waiting).toBeNull();
  expect(onlyIdle.working).toBeNull();
  expect(onlyIdle.idleChildren).toHaveLength(2);
});

test("resolveOverviewFilter falls back to all when the active bucket empties live", () => {
  expect(resolveOverviewFilter("waiting", { all: 3, waiting: 1, working: 2, idle: 0 })).toBe("waiting");
  expect(resolveOverviewFilter("waiting", { all: 2, waiting: 0, working: 2, idle: 0 })).toBe("all");
  expect(resolveOverviewFilter("working", { all: 1, waiting: 0, working: 0, idle: 1 })).toBe("all");
  expect(resolveOverviewFilter("idle", { all: 1, waiting: 1, working: 0, idle: 0 })).toBe("all");
  expect(resolveOverviewFilter("all", { all: 0, waiting: 0, working: 0, idle: 0 })).toBe("all");
});

test("Edit owner remembers whether it was opened from root pencil or Overview", () => {
  openSessionPanel("s-own", "root");
  setSessionPanelPage("ownerEdit");
  expect(panelPageParent("ownerEdit")).toBe("root");

  openSessionPanel("s-own", "overview");
  setSessionPanelPage("ownerEdit");
  expect(panelPageParent("ownerEdit")).toBe("overview");

  closeSessionPanel();
  expect(panelPageParent("ownerEdit")).toBe("overview");
});
