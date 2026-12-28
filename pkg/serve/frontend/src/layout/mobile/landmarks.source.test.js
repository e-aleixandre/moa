import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

const read = (rel) => readFileSync(new URL(rel, import.meta.url), "utf8");

test("the phone conversation has a header and a main landmark, and the desktop keeps its own main", () => {
  expect(read("./MobileChrome/MobileChrome.jsx")).toContain('<header class="zl-chrome"');
  expect(read("./MobileConversationScreen/MobileStream.jsx")).toContain("landmark");
  expect(read("../Stream/ConversationStream.jsx")).toContain('role={landmark ? "main" : undefined}');
});

test("Escape on the phone's Tasks root is left to whatever sits above it", () => {
  const src = read("../../components/Tasks/MobileTasksView.jsx");
  expect(src).toContain("useEscape(!!top, pop)");
  expect(src).not.toContain("useEscape(true");
});

test("Settings spells summarize one way and names the warn row for what it does", () => {
  const src = read("../../components/GlobalSettings/GlobalSettings.jsx");
  expect(src).not.toContain("summarises");
  expect(src).toContain('label="Before compacting"');
  expect(src).not.toContain("On the way there");
});
