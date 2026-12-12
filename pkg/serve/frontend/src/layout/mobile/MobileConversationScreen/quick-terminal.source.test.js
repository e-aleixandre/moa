import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

const src = readFileSync(new URL("./MobileConversationScreen.jsx", import.meta.url), "utf8");

test("both empty states of the phone offer Quick terminal, so no session is needed first", () => {
  const buttons = src.match(/onClick=\{openQuickShell\}/g) || [];
  expect(buttons).toHaveLength(2);
  const firstRun = src.slice(src.indexOf("No sessions yet"), src.indexOf("No open sessions"));
  expect(firstRun).toContain("onClick={openQuickShell}");
});

test("the drawer's door opens it and closes the drawer", () => {
  expect(src).toMatch(/onQuickFromDrawer = \(\) => \{\s*openQuickShell\(\);\s*closeDrawer\(\);/);
  expect(src).toContain("onQuick={onQuickFromDrawer}");
});
