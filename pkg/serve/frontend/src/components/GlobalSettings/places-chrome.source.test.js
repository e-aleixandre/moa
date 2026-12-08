import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";

// Facts of the Settings redesign that a DOM test would need the whole shell to say.
const read = (p) => readFileSync(new URL(p, import.meta.url), "utf8");

describe("Settings place chrome", () => {
  test("closing Settings returns focus to the gear unless focus is already somewhere real", () => {
    const screen = read("../../layout/DesktopShell/SettingsScreen.jsx");
    expect(screen).toMatch(/ref=\{mainRef\}/);
    expect(screen).toMatch(/!active \|\| active === document\.body \|\| mainRef\.current\?\.contains\(active\)/);
  });

  test("the drawer's edge swipe does not start over an open sheet or overlay", () => {
    const hook = read("../../hooks/useEdgeSwipeDrawer.js");
    const start = hook.slice(hook.indexOf("const onTouchStart"), hook.indexOf("const onTouchMove"));
    expect(start).toMatch(/if \(hasOpenLayer\(\) \|\| hasBlockingOverlay\(\)\) return;/);
  });

  test("the four places share one head: 52px, a hairline, the title 24px in", () => {
    expect(read("../../layout/ChatHead/ChatHead.css")).toMatch(/\.zl-desk-head\.is-place \{[^}]*min-height: 52px;[^}]*padding: 0 24px;[^}]*border-bottom: 1px solid var\(--zl-line\)/);
    expect(read("../ForYou/ForYou.jsx")).toContain('class="zl-desk-head is-place fy-head"');
    expect(read("../Tasks/TasksScreen.jsx")).toContain('class="zl-desk-head is-place tk-head"');
    expect(read("../InboxView/EventsScreen.css")).toMatch(/\.ev-main \.zi-head \{[^}]*min-height: 52px;[^}]*padding: 0 24px;[^}]*border-bottom/);
    expect(read("./GlobalSettings.css")).toMatch(/\.zl-set\.is-desk \{ --zl-set-gutter: 24px; \}/);
  });
});
