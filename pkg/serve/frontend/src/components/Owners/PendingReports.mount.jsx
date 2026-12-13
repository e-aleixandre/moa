import { expect } from "bun:test";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";
import { LiveBar } from "../../layout/LiveBar/LiveBar.jsx";
import { MobileEmptyState } from "../../layout/mobile/MobileConversationScreen/MobileEmptyState.jsx";
import { OwnerRow } from "./OwnerRow.jsx";

installMiniDom();
const root = document.createElement("div");
let now = 22001;
Date.now = () => now;
const timers = new Map();
globalThis.setTimeout = (fn, delay) => {
  timers.set(fn, now + delay);
  return fn;
};
globalThis.clearTimeout = id => timers.delete(id);
function advance(to) {
  now = to;
  act(() => {
    for (const [fn, time] of timers) {
      if (time > now) continue;
      timers.delete(fn);
      fn();
    }
  });
}
function show(count) {
  const pendingReports = count == null ? null : { count, due_at: 60000 };
  const owner = { id: "o", state: "idle", name: "North", session_id: "os", pendingReports };
  const chrome = { recentOwners: [owner], recentSaved: [], activeCount: 0, savedCount: 0 };
  act(() => render(<>
    <LiveBar session={{ ...owner, kind: "owner" }} />
    <OwnerRow owner={owner} />
    <MobileEmptyState chrome={chrome} />
  </>, root));
}
const labels = () => root.byClass("ow-pending-reports").map(n => n.textContent);
const summarizing = {
  state: "idle", kind: "owner", backgroundCompaction: { active: true, jobId: 1 },
  pendingReports: { count: 1, due_at: 60000 },
};
act(() => render(<LiveBar session={summarizing} onStop={() => {}} nowMs={now} />, root));
expect(labels()).toEqual(["1 report arriving · 38s"]);
expect(root.byClass("zl-live-stop")[0].getAttribute("aria-label")).toBe("Stop summarizing");
act(() => render(null, root));
show(1);
expect(labels()).toEqual(["1 report arriving · 38s", "1 report · 38s", "1 report · 38s"]);
advance(23000);
expect(labels()[0]).toBe("1 report arriving · 37s");
show(2);
expect(labels()).toEqual(["2 reports arriving · 37s", "2 reports · 37s", "2 reports · 37s"]);
advance(60001);
expect(labels()).toEqual(["Delivering reports…", "Delivering…", "Delivering…"]);
expect(timers.size).toBe(0);
show(null);
expect(labels()).toEqual([]);
expect(root.byClass("zl-live")).toHaveLength(0);
now = 30000;
show(1);
expect(timers.size).toBe(3);
show(0);
expect(labels()).toEqual([]);
expect(timers.size).toBe(0);
show(1);
act(() => render(null, root));
expect(timers.size).toBe(0);
