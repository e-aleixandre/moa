import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

const src = readFileSync(new URL("./MobileConversationScreen.jsx", import.meta.url), "utf8");

test("the drawer's door opens it and closes the drawer", () => {
  expect(src).toMatch(/onQuickFromDrawer = \(\) => \{\s*openQuickShell\(\);\s*closeDrawer\(\);/);
  expect(src).toContain("onQuick={onQuickFromDrawer}");
});
