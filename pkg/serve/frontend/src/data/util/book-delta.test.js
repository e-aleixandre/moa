import { describe, test, expect } from "bun:test";
import { splitBookDelta, parseMarkdown } from "./markdown.js";

describe("splitBookDelta", () => {
  test("splits a trailing ## Book delta section", () => {
    const src = "Listo.\n\n## Book delta\n- `work/a.md`: actualizado.";
    expect(splitBookDelta(src)).toEqual({
      body: "Listo.",
      delta: "- `work/a.md`: actualizado.",
    });
  });

  test("handles ### Book delta and case-insensitive headings", () => {
    const src = "Hecho.\n\n### BOOK DELTA\n- item";
    expect(splitBookDelta(src)).toEqual({
      body: "Hecho.",
      delta: "- item",
    });
  });

  test("ignores ## Book delta inside a fenced code block", () => {
    const src = "Ejemplo:\n\n```markdown\n## Book delta\n- no tocar\n```";
    expect(splitBookDelta(src)).toBeNull();
  });

  test("does not match when another top-level heading follows Book delta", () => {
    const src = "Intro\n\n## Book delta\n- algo\n\n## Siguiente sección\nMás texto";
    expect(splitBookDelta(src)).toBeNull();
  });

  test("returns null when Book delta has no body yet", () => {
    expect(splitBookDelta("Texto\n\n## Book delta\n   ")).toBeNull();
  });

  test("works when the entire message is a Book delta section", () => {
    expect(splitBookDelta("## Book delta\n- solo nota")).toEqual({
      body: "",
      delta: "- solo nota",
    });
  });
});

describe("parseMarkdown Book delta integration", () => {
  test("wraps trailing Book delta in .zl-book-delta and renders markdown inside", () => {
    const html = parseMarkdown("Listo en `main`.\n\n## Book delta\n- `work/a.md`: #179 en `c59a9ae1`.");
    expect(html).toContain('<div class="zl-book-delta">');
    expect(html).toContain('<div class="zl-book-delta-label">Book delta</div>');
    expect(html).toContain("<code>work/a.md</code>");
    expect(html).toContain("c59a9ae1");
    expect(html).not.toContain("<h2>Book delta</h2>");
  });

  test("keeps streaming caret inside .zl-book-delta when streaming its body", () => {
    const html = parseMarkdown("Listo.\n\n## Book delta\n- escribiendo<span class=\"zl-caret\"></span>");
    expect(html).toContain('<div class="zl-book-delta">');
    expect(html).toContain('<span class="zl-caret"></span>');
  });

  test("leaves non-trailing Book delta as normal h2", () => {
    const html = parseMarkdown("Intro\n\n## Book delta\n- item\n\n## Next\nMore");
    expect(html).not.toContain('<div class="zl-book-delta">');
    expect(html).toContain("<h2>Book delta</h2>");
  });
});
