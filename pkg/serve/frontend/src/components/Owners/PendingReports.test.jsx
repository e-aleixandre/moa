import { expect, test } from "bun:test";
import { selectDesktopChrome } from "../../layout/Sidebar/sessions.js";
import { selectMobileChrome } from "../../layout/mobile/MobileConversationScreen/chrome.js";
import { ownerSignal } from "../../data/owners-model.js";
import { liveBarModel } from "../../layout/LiveBar/LiveBar.jsx";

const owner = { id: "owner", name: "North", session_id: "os" };
const batch = { count: 1, due_at: 60000 };

for (const select of [selectDesktopChrome, selectMobileChrome]) {
  test(`${select.name}: count, rearm and flush invalidate owner rows without other activity`, () => {
    const mobile = select === selectMobileChrome;
    const state = { isMobile: mobile, owners: { list: [{ ...owner, pending_reports: batch }] } };
    for (const pendingReports of [batch, { ...batch, count: 2 }, { count: 2, due_at: 90000 }, null]) {
      const os = { id: "os", kind: "owner", state: "idle", pendingReports };
      const chrome = select({ ...state, sessions: { os } });
      expect(chrome.owners[0].pendingReports).toEqual(pendingReports);
      if (mobile) expect(chrome.recentOwners[0].pendingReports ?? null).toEqual(pendingReports);
    }
  });
}

test("an incoming report keeps working counts, but never displaces a stronger signal", () => {
  const row = { pendingReports: batch, session_state: "idle", children: [{ state: "running" }] };
  expect(ownerSignal(row)).toEqual({ text: "1 working", tone: "blue", reports: batch });
  for (const extra of [{ unseen: true }, { session_state: "running" }, { waitingCount: 1, children: [{ state: "permission" }] }]) {
    expect(ownerSignal({ ...row, ...extra }).reports).toBeUndefined();
  }
});

test("a batch replaces Turn ended, not the foreground or the background tally", () => {
  const session = { kind: "owner", state: "idle", pendingReports: batch };
  const agents = [{ kind: "session", state: "running", id: "child" }];
  expect(liveBarModel(session, agents, 0)).toMatchObject({ sentence: { kind: "reports" }, tally: { count: 1 } });
  for (const state of ["running", "permission"]) {
    expect(liveBarModel({ ...session, state }, agents, 0).sentence.kind).toBe("foreground");
  }
  expect(liveBarModel({ ...session, pendingReports: null }, agents, 0).sentence.kind).toBe("ended");
});

// Other suites mock hooks globally; exercise real effects in a clean runtime.
test("chat, row and mobile home count down, deliver and release their timers", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/PendingReports.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});
