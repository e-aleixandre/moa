import { expect, test } from "bun:test";
import { bookGroups, bookPages, livePageCount, pageBody, pageLink, pageTitle } from "./book-model.js";
import { bookPagePanelPage, isPanelPage, panelPageParent, panelPageTitle, parsePanelPage } from "./session-panel.js";

const f = (path, day, title) => ({ path, title, modified: `2026-12-${day}T10:00:00Z` });
const files = [
  f("PROJECT.md", "28"), f("people.md", "02", "Who is who"), f("areas/stock.md", "05", "Stock"), f("decisions/b.md", "20", "B"),
  f("decisions/a.md", "20", "A"), f("work/w.md", "27", "W"), f("archivo/decisions/old.md", "28", "Old"), f("historico/h.md", "01"),
];

test("the groups have ordinary names, in reading order, with the archive last", () => {
  expect(bookGroups(files).map((g) => [g.name, g.n])).toEqual([
    ["In progress", 1], ["Decisions", 2], ["Areas", 1], ["Historico", 1], ["General", 1], ["Archive", 1],
  ]);
  expect(bookGroups([])).toEqual([]);
});

test("the last changed goes first, and the archive only shows when asked for", () => {
  expect(bookPages(files).map((p) => p.path)).toEqual(["work/w.md", "decisions/a.md", "decisions/b.md", "areas/stock.md", "people.md", "historico/h.md"]);
  expect(bookPages(files, "archivo").map((p) => p.path)).toEqual(["archivo/decisions/old.md"]);
  expect(bookPages(files, "decisions").length).toBe(2);
  expect(livePageCount(files)).toBe(7);
});

test("a book of hundreds of pages loses none", () => {
  const many = Array.from({ length: 700 }, (_, i) => f(`decisions/d-${i}.md`, "10", `D${i}`));
  expect(bookPages(many).length).toBe(700);
});

test("a page is called by its title, or by its file name as words", () => {
  expect(pageTitle({ path: "decisions/x.md", title: "The `book` is **ours**" })).toBe("The book is ours");
  expect(pageTitle({ path: "decisions/2026-12-24-cierre-por-navidad.md" })).toBe("Cierre por navidad");
  expect(pageTitle({ path: "decisions/README.md" })).toBe("Decisions");
  expect(pageTitle({ path: "PROJECT.md", title: "moa" })).toBe("Project summary");
});

test("a page's text leaves out the frontmatter and the title already shown", () => {
  expect(pageBody("---\ntitle: A\naliases: b\n---\n# A\n\nText", "A").trim()).toBe("Text");
  expect(pageBody("# A `b`\n\nText", "A b").trim()).toBe("Text");
  expect(pageBody("# Other\n\nText", "A")).toContain("# Other");
  expect(pageBody("Text\n\n---\n\nmore\n\n---\n", "A")).toBe("Text\n\n---\n\nmore\n\n---\n");
  expect(pageBody("", "A")).toBe("");
});

test("a link is read from its page or from the book's root, and a broken one leads nowhere", () => {
  expect(pageLink("decisions/a.md", "b.md", files)).toBe("decisions/b.md");
  expect(pageLink("decisions/a.md", "../work/w.md#why", files)).toBe("work/w.md");
  expect(pageLink("decisions/a.md", "decisions/b.md", files)).toBe("decisions/b.md");
  expect(pageLink("decisions/a.md", "gone.md", files)).toBe("");
  expect(pageLink("decisions/a.md", "../../../etc/passwd", files)).toBe("");
  expect(pageLink("decisions/a.md", "%E0%A4%A", files)).toBe("");
  expect(pageLink("decisions/a.md", "#top", files)).toBe("");
});

test("a page is a page of the panel: back walks its links, then the list", () => {
  const two = bookPagePanelPage(["decisions/a>b.md", "work/w.md"]);
  expect(isPanelPage(two)).toBe(true);
  expect(parsePanelPage(two)).toMatchObject({ kind: "bookPage", id: "work/w.md" });
  expect(panelPageTitle(two)).toBe("In progress");
  expect(panelPageTitle(bookPagePanelPage(["PROJECT.md"]))).toBe("Book");
  const one = panelPageParent(two);
  expect(parsePanelPage(one).id).toBe("decisions/a>b.md");
  expect(panelPageParent(one)).toBe("book");
});

test("a page that opens with a separator keeps all its text; only real frontmatter goes", () => {
  const page = "---\n\nFirst part: read me.\n\n---\n\nSecond part";
  expect(pageBody(page, "A")).toBe(page);
  expect(pageBody("---\nNote: not a field\n---\nText", "A")).toContain("not a field");
  expect(pageBody("---\ntitle: A\n\nA paragraph of the page\n---\nText", "A")).toContain("A paragraph");
  expect(pageBody("---\naliases:\n  - one\n  - two\nverified_at: 2026-12-01\n---\nText", "A")).toBe("Text");
  expect(pageBody("---\r\ntitle: A\r\n---\r\nText", "A")).toBe("Text");
});
