import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

// Other suites mock hooks globally; exercise the real ones in a clean runtime.
test("a question is said once and counted, unfolds first, and opens over the conversation", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/SessionLiveBar.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});

test("the notice lies over the sentence, so the bar keeps its height, and reduced motion stills it", () => {
  const css = readFileSync(new URL("./LiveBar.css", import.meta.url), "utf8");
  expect(css).toMatch(/\.zl-live-notice \{\s*position: absolute; inset: 0;/);
  expect(css).toMatch(/\.zl-live-notice-t \{[^}]*-webkit-line-clamp: 1/);
  expect(css).toMatch(/prefers-reduced-motion: reduce\) \{\s*\.zl-live-notice, \.zl-live-notice\.is-leaving \{ animation: none; \}/);
});

test("nothing is pinned over the composer at any density: each host mounts the one bar", () => {
  for (const host of ["../ConversationScreen/ConversationScreen.jsx", "../PaneGrid/PaneGrid.jsx", "../mobile/MobileConversationScreen/MobileConversationScreen.jsx"]) {
    const src = readFileSync(new URL(host, import.meta.url), "utf8");
    expect(src.match(/<SessionLiveBar/g)).toHaveLength(1);
    expect(src).toContain("onOpenTask=");
  }
});

test("the next question's session is cut by the bar's width, not by its own", () => {
  const css = readFileSync(new URL("./LiveBar.css", import.meta.url), "utf8");
  // A percentage here is of a box as wide as its words: it cuts any name.
  expect(css).toMatch(/\n\.zl-live-next-who \{ flex: 1 0 30cqi; max-width: max-content;/);
});
