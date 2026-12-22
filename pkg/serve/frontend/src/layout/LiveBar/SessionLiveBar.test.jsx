import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

// Other suites mock hooks globally; exercise the real ones in a clean runtime.
test("a question is said once and counted, unfolds first, and is answered in a sheet or in place", () => {
  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/SessionLiveBar.mount.jsx`]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});

test("the notice lies over the sentence, so the bar keeps its height, and reduced motion stills it", () => {
  const css = readFileSync(new URL("./LiveBar.css", import.meta.url), "utf8");
  expect(css).toMatch(/\.zl-live-notice \{\s*position: absolute; inset: 0;/);
  expect(css).toMatch(/\.zl-live-notice-t \{[^}]*-webkit-line-clamp: 1/);
  expect(css).toMatch(/prefers-reduced-motion: reduce\) \{\s*\.zl-live-notice, \.zl-live-notice\.is-leaving \{ animation: none; \}/);
});

test("a question scrolls under its foot and its field stops clear of it, whichever way the keyboard shrinks the screen", () => {
  const css = readFileSync(new URL("../../components/AskUserCard/AskUserPrompt.css", import.meta.url), "utf8");
  // The same hosts for both: a pinned foot without the margin covers the field.
  const hosts = (rule) => [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].filter(([, , body]) => rule.test(body))
    .flatMap(([, sel]) => sel.replace(/\/\*[\s\S]*?\*\//g, "").split(",").map((x) => x.trim().replace(/ \.ask-(user-prompt-foot|free \.field-input)$/, "")));
  expect(hosts(/position: sticky;\s*bottom: 0/)).toEqual([".msheet .zl-pin-sheet", ".fy-phone"]);
  expect(hosts(/scroll-margin-block: 24px 122px/)).toEqual([".msheet .zl-pin-sheet", ".fy-phone"]);
  const forYou = (f) => readFileSync(new URL(`../../components/ForYou/${f}`, import.meta.url), "utf8");
  expect(forYou("SessionForYou.jsx")).toMatch(/<MobileSheet [^>]*aboveKeyboard/);
  expect(forYou("ForYou.jsx")).toContain("useKeyboardBox(page)");
});

test("nothing is pinned over the composer at any density: each host mounts the one bar", () => {
  for (const host of ["../ConversationScreen/ConversationScreen.jsx", "../PaneGrid/PaneGrid.jsx", "../mobile/MobileConversationScreen/MobileConversationScreen.jsx"]) {
    const src = readFileSync(new URL(host, import.meta.url), "utf8");
    expect(src.match(/<SessionLiveBar/g)).toHaveLength(1);
    expect(src).toContain("onOpenTask=");
  }
});
