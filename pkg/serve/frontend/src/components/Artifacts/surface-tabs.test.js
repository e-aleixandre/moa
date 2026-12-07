import { test, expect } from "bun:test";
import { surfaceTabsVisible } from "./SurfaceTabs.jsx";

test("tabs exist only on desktop with both surfaces open", () => {
  expect(surfaceTabsVisible({ isMobile: false, previewOpen: true, artifactsOpen: true })).toBe(true);
  expect(surfaceTabsVisible({ isMobile: true, previewOpen: true, artifactsOpen: true })).toBe(false);
  expect(surfaceTabsVisible({ isMobile: false, previewOpen: true, artifactsOpen: false })).toBe(false);
  expect(surfaceTabsVisible({ isMobile: false, previewOpen: false, artifactsOpen: true })).toBe(false);
});

import { activeSurface } from "./SurfaceTabs.jsx";

test("switching tabs only changes which surface is in front", () => {
  expect(activeSurface("artifacts", true)).toBe("artifacts");
  expect(activeSurface("preview", true)).toBe("preview");
  expect(activeSurface(undefined, true)).toBe("preview");
  expect(activeSurface("artifacts", false)).toBe(null);
});

test("neither tab unmounts the other: no code path closes a surface on tab click", async () => {
  const { readFileSync } = await import("node:fs");
  const src = readFileSync(new URL("./SurfaceTabs.jsx", import.meta.url), "utf8");
  expect(src).not.toMatch(/closeArtifacts|previewOpen:\s*false|deactivatePreview/);
});

import { drawerIsModal } from "./SurfaceTabs.jsx";
test("an expanded drawer hidden behind the other tab is not modal", () => {
  expect(drawerIsModal({ isMobile: false, expanded: true, surfaceHidden: false })).toBe(true);
  expect(drawerIsModal({ isMobile: false, expanded: true, surfaceHidden: true })).toBe(false);
  expect(drawerIsModal({ isMobile: true, expanded: false, surfaceHidden: false })).toBe(true);
  expect(drawerIsModal({ isMobile: false, expanded: false, surfaceHidden: false })).toBe(false);
});
