import { test, expect } from "bun:test";
import { surfaceTabsVisible } from "./SurfaceTabs.jsx";

test("tabs exist only on desktop with both surfaces open", () => {
  expect(surfaceTabsVisible({ isMobile: false, previewOpen: true, artifactsOpen: true })).toBe(true);
  expect(surfaceTabsVisible({ isMobile: true, previewOpen: true, artifactsOpen: true })).toBe(false);
  expect(surfaceTabsVisible({ isMobile: false, previewOpen: true, artifactsOpen: false })).toBe(false);
  expect(surfaceTabsVisible({ isMobile: false, previewOpen: false, artifactsOpen: true })).toBe(false);
});
