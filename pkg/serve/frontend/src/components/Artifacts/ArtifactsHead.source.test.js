import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

const src = readFileSync(new URL("./ArtifactsDrawer.jsx", import.meta.url), "utf8");

test("the reader always has ← (list → list, chat card → closes); × stays for desktop and the list", () => {
  expect(src).toMatch(/\{!list && \(\s*<button[\s\S]*?class="af-back"[\s\S]*?fromList \? 'Back to artifacts' : 'Close artifacts'/);
  expect(src).toMatch(/\{\(list \|\| !isMobile\) && \([\s\S]*?aria-label="Close artifacts"/);
});

test("the head no longer carries prev/next or the position; the dock does", () => {
  const head = src.slice(src.indexOf("<header"), src.indexOf("</header>"));
  expect(head).not.toContain("moveArtifact");
  expect(head).not.toContain("af-head-position");
  expect(src).toContain("{position.index + 1} / {position.total}");
});

test("search is always visible: no toggle button", () => {
  expect(src).not.toContain('aria-label="Search artifacts"\n              aria-expanded');
  expect(src).not.toContain("setSearching");
});

test("the ⋯ menu carries Download, Copy file name, External resources, Expand and Close", () => {
  for (const label of ["'Download'", "'Copy file name'", "'External resources'", "'Close'", "'Exit full screen'"]) {
    expect(src).toContain(label);
  }
  expect(src).toContain("File name copied");
  // Download saves; only Share may open the share sheet.
  expect(src).toMatch(/id: 'download'[\s\S]*?saveFile\(artifact\)/);
});

test("empty, error, moved and no-match states each carry their action", () => {
  for (const text of ["Ask for a file", "Couldn’t load artifacts", "Retry", "This file moved", "Ask the agent to send it again", "Show all"]) {
    expect(src).toContain(text);
  }
});
