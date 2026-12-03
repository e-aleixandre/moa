import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

test("← appears only in the reader opened from the list; × is the one close", () => {
  const src = readFileSync(new URL("./ArtifactsDrawer.jsx", import.meta.url), "utf8");
  expect(src).toMatch(/\{fromList && \(\s*<button[\s\S]*?class="af-back"[\s\S]*?aria-label="Back to artifacts"/);
  expect(src).toContain('aria-label="Close artifacts"');
});
