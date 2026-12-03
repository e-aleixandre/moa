import { describe, test, expect } from "bun:test";
import { splitBookDeltaTokens, parseMarkdown, parseAssistantMarkdown } from "./markdown.js";

describe("splitBookDeltaTokens (lexer-based)", () => {
  test("splits a trailing ## Book delta section", () => {
    const src = "Listo.\n\n## Book delta\n- `work/a.md`: actualizado.";
    const split = splitBookDeltaTokens(src);
    expect(split).not.toBeNull();
    expect(split.bodyTokens.length).toBeGreaterThan(0);
    expect(split.deltaTokens.length).toBeGreaterThan(0);
  });

  test("handles ### Book delta and case-insensitive headings", () => {
    const src = "Hecho.\n\n### BOOK DELTA\n- item";
    expect(splitBookDeltaTokens(src)).not.toBeNull();
  });

  test("ignores ## Book delta inside a fenced code block", () => {
    const src = "Ejemplo:\n\n```markdown\n## Book delta\n- no tocar\n```";
    expect(splitBookDeltaTokens(src)).toBeNull();
  });

  test("ignores ## Book delta inside a 4-space indented code block", () => {
    const src = "Ejemplo:\n\n    ## Book delta\n    - no tocar";
    expect(splitBookDeltaTokens(src)).toBeNull();
  });

  test("ignores ## Book delta inside an indented list item", () => {
    const src = "- Punto:\n\n  ## Book delta\n  - detalle";
    expect(splitBookDeltaTokens(src)).toBeNull();
  });

  test("ignores ## Book delta inside an HTML <details> block", () => {
    const src = "<details>\n<summary>Más</summary>\n\n## Book delta\n- interno\n</details>";
    expect(splitBookDeltaTokens(src)).toBeNull();
  });

  test("does not match when another top-level heading follows Book delta", () => {
    const src = "Intro\n\n## Book delta\n- algo\n\n## Siguiente sección\nMás texto";
    expect(splitBookDeltaTokens(src)).toBeNull();
  });

  test("returns null when Book delta has no body yet", () => {
    expect(splitBookDeltaTokens("Texto\n\n## Book delta\n   ")).toBeNull();
  });

  test("works when the entire message is a Book delta section", () => {
    const split = splitBookDeltaTokens("## Book delta\n- solo nota");
    expect(split).not.toBeNull();
    expect(split.bodyTokens).toHaveLength(0);
  });
});

describe("parseAssistantMarkdown vs parseMarkdown scope", () => {
  test("parseAssistantMarkdown wraps trailing Book delta with accessible h2 label", () => {
    const html = parseAssistantMarkdown("Listo en `main`.\n\n## Book delta\n- `work/a.md`: #179 en `c59a9ae1`.");
    expect(html).toContain('<div class="zl-book-delta">');
    expect(html).toContain('<h2 class="zl-book-delta-label">Book delta</h2>');
    expect(html).toContain("<code>work/a.md</code>");
    expect(html).toContain("c59a9ae1");
    expect(html).not.toContain("<h2>Book delta</h2>");
  });

  test("parseMarkdown (FileViewer, Artifacts, LivePreview) leaves ## Book delta untouched", () => {
    const html = parseMarkdown("Informe.\n\n## Book delta\n- `work/a.md`: nota.");
    expect(html).not.toContain("zl-book-delta");
    expect(html).toContain("<h2>Book delta</h2>");
  });

  test("keeps streaming caret inside .zl-book-delta when streaming its body", () => {
    const html = parseAssistantMarkdown('Listo.\n\n## Book delta\n- escribiendo<span class="zl-caret"></span>');
    expect(html).toContain('<div class="zl-book-delta">');
    expect(html).toContain('<span class="zl-caret"></span>');
  });

  test("leaves non-trailing Book delta as normal h2", () => {
    const html = parseAssistantMarkdown("Intro\n\n## Book delta\n- item\n\n## Next\nMore");
    expect(html).not.toContain('<div class="zl-book-delta">');
    expect(html).toContain("<h2>Book delta</h2>");
  });

  test("preserves reference-style links across the split", () => {
    const html = parseAssistantMarkdown("Ver [guía][g].\n\n## Book delta\n- actualizado [guía][g]\n\n[g]: https://example.com");
    expect(html).toContain('<div class="zl-book-delta">');
    expect(html).toContain('href="https://example.com"');
  });
});
