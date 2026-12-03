import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

const read = (rel) => readFileSync(new URL(rel, import.meta.url), "utf8");

test("a headed sheet closes from a 44px ✕ like the bare ones, with the scope under the title", () => {
  const jsx = read("./MobileSheet.jsx");
  const head = jsx.slice(jsx.indexOf('class={`msheet-head'), jsx.indexOf('class="msheet-body"'));
  expect(head).toContain('class="msheet-x"');
  expect(head).toContain('aria-label="Close"');
  expect(head).toMatch(/msheet-heading[\s\S]*msheet-title[\s\S]*msheet-scope/);
  const css = read("./MobileSheet.css");
  expect(css).toMatch(/\.msheet-x\s*\{[^}]*width: var\(--control-touch, 44px\)/);
});

test("Mark all read keeps a 44px target without growing the text", () => {
  const css = read("../../../components/ForYou/ForYou.css");
  expect(css).toMatch(/\.fy-sec-act::before\s*\{[^}]*inset: -9px -8px/);
});
