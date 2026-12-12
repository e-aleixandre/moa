import { test, expect } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

// Asserted on the SOURCE, not by rendering. Sidebar imports preact/hooks for
// real; CommandPalette's tests install a process-wide mock.module of those
// hooks, so loading this module into the same test process would break three
// palette tests that have nothing to do with the list. See
// PermissionControl.test.jsx and tmp/redesign/fidelity/ESTADO.md.

const source = readFileSync(
  join(dirname(fileURLToPath(import.meta.url)), "Sidebar.jsx"),
  "utf8",
);

test("the head holds a door to the palette, not a filter of its own", () => {
  // The inversion of an older rule: this used to be a field that filtered the
  // list, beside a keycap that opened the palette. One search now, and it is
  // the one that can also reach projects and actions.
  expect(source).toMatch(/onClick=\{onSearch\}/);
  expect(source).not.toMatch(/setQuery/);
  expect(source).not.toContain('aria-label="Search sessions"');
});

test("the search door is an icon, and says so where an icon must", () => {
  // The door used to be a labelled box with a ⌘K cap inside it. In a 272px
  // head that box was handed 73px while wanting 119, so the cap overlapped
  // the word and the head read "S⌘Kch". There is no keycap to guard by
  // density any more -- the door is a square in both -- so the name and the
  // shortcut have to live where an icon-only control can carry them.
  expect(source).toMatch(/class="zl-search is-door"[\s\S]{0,200}aria-label=\{`Search /);
  expect(source).toMatch(/class="zl-search is-door"[\s\S]{0,200}title=\{`Search /);

  // No label inside the door, and no keycap anywhere in the sidebar.
  expect(source).not.toContain('zl-search-txt');
  expect(source).not.toContain('zl-kbd');
});

test("New session is an action the caller routes, and keeps its name", () => {
  // The button does not pick the destination: the caller routes it. Both
  // densities open the palette's create step now.
  //
  // It is an icon in the head rather than a bar at the foot, so the name is
  // asserted where an icon-only control must carry it -- the accessible name
  // and the tooltip -- not as rendered text.
  expect(source).toMatch(/class="zl-side-add"[^>]*onClick=\{onNewSession\}/);
  expect(source).toMatch(/class="zl-side-add"[^>]*aria-label="New session"/);
  expect(source).not.toContain("openPalette");
});

test("the two orders are Recent and By project, switched from a menu, not the head", () => {
  // The segmented left the head: the switch is a text button on the Active
  // heading that opens two radio items. The labels and the aria hints stay.
  expect(source).toContain('["recent", "Recent"');
  expect(source).toContain('["project", "By project"');
  expect(source).toMatch(/title=\{label\}/);
  expect(source).toMatch(/aria-label=\{hint\}/);
  expect(source).toMatch(/role="menuitemradio"/);
  expect(source).not.toContain("zl-view");
  expect(source).not.toContain('aria-label="Session order"\n                aria-label');
  expect(source).toMatch(/action=\{<OrderSwitch mode=\{mode\} onMode=\{onMode\} \/>\}/);
  // By project has no Active heading: the switch is a thin first row instead.
  expect(source).toMatch(/\{groupByProject && \(\s*<div class="zl-order-row">/);
  // In Recent with nothing loose active there is no switch and no empty band.
  expect(source).not.toMatch(/restActive\.length === 0\) && \(\s*<div class="zl-order-row">/);
});

test("For you, Events and Tasks are one strip of doors under the head", () => {
  expect(source).toContain("<SidebarDoors");
  // Not at the top of the list and not in the foot any more.
  expect(source).not.toMatch(/<div class="zl-list"[^>]*>\s*<ForYouDoor/);
  expect(source).not.toContain("tasksCount={tasksCount}\n        tasksOpen={tasksOpen}\n        onTasks={onTasks}\n        version");
  // The strip sits right under the head.
  expect(source).toMatch(/<\/div>\s*<SidebarDoors/);
});

test("the 256px desktop strip keeps all three icons and sizes doors by content", () => {
  const css = readFileSync(new URL("./Sidebar.css", import.meta.url), "utf8");
  // Hiding every SVG also empties the remembered-key badge on For you.
  expect(css).not.toMatch(/\.zl-doors[^{]*> button svg\s*\{[^}]*display:\s*none/);
  // Equal thirds can truncate For you while Events still has room to spare.
  expect(css).toMatch(/\.zl-doors > button\s*\{[^}]*flex:\s*1 1 auto/);
});

test("Owners has a + in its heading and no + New owner row", () => {
  expect(source).toMatch(/class="ow-sec-add" aria-label="New owner"/);
  expect(source).not.toContain("ow-newowner");
});

test("owner and session menus escape their row after the FLIP entrance", () => {
  const css = readFileSync(new URL("./Sidebar.css", import.meta.url), "utf8");
  const entrance = css.match(/\.zl-list \.is-flip-enter\s*\{([^}]*)\}/)?.[1];
  expect(entrance).toContain("zl-row-enter");
  // Retaining the transform traps even a z-overlay menu under the next row.
  expect(entrance).not.toMatch(/\b(both|forwards)\b/);
});

test("the phone has no ⋯ and opens a row's actions from a long press", () => {
  expect(source).toMatch(/hasMenu && !phone && \(\s*<SessionCardMenu/);
  expect(source).toMatch(/onCloseOwner && !phone/);
  expect(source).toContain("useLongPress");
  expect(source).toContain("cardMenuActions");
  expect(source).toContain('class="rs-sheet"');
});

test("phone session and owner rows suppress selection on the actual long-press target", () => {
  const css = readFileSync(new URL("./Sidebar.css", import.meta.url), "utf8");
  // Both row types wrap a button with nested text inside .zl-session.
  const rule = css.match(/\.zl-side-body\.is-phone \.zl-session \*\s*\{([^}]*)\}/)?.[1];
  expect(rule).toContain("-webkit-touch-callout: none;");
  expect(rule).toContain("-webkit-user-select: none;");
  expect(rule).toMatch(/\suser-select: none;/);
  expect(rule).not.toContain("touch-action: none");
});

test("the search door names the chord as a chip on desktop and not on the phone", () => {
  expect(source).toMatch(/\{!phone && <kbd class="zl-search-kbd"[^>]*>\{paletteShortcut\}<\/kbd>\}/);
  expect(source).toMatch(/title=\{`Search \$\{paletteShortcut\}`\}/);
});
