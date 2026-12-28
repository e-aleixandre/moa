// Real-Chromium test of an owner's book: reading, links, coming back, search
// and editing, over the real panel with the API answered here. What a page
// says is the owner's, written from anything it reads: none of it may run.
//
//   cd pkg/serve/frontend && node --test scripts/owner-book.test.mjs
//
// Playwright and Chromium come from where markdown-security.test.mjs says.
import { test, before, after, beforeEach } from "node:test";
import assert from "node:assert/strict";
import http from "node:http";
import { createRequire } from "node:module";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { build } from "esbuild";

const frontend = resolve(dirname(fileURLToPath(import.meta.url)), "..");
// `bun test` globs *.test.mjs too, and this needs a browser.
const skip = typeof Bun !== "undefined";
const run = skip ? () => {} : test;

async function loadChromium() {
  const at = process.env.MOA_PLAYWRIGHT_CORE;
  const target = at ? pathToFileURL(createRequire(join(at, "noop.cjs")).resolve(at)).href : "playwright-core";
  const mod = await import(target);
  return mod.chromium ?? mod.default.chromium;
}

const DAY = 86400000;
const at = (days) => new Date(Date.now() - days * DAY).toISOString();
const EVIL = [
  "# Evil page", "", "before", "",
  "<script>window.pwned = 'script'</script>",
  "<img src=x onerror=\"window.pwned = 'onerror'\">",
  "<svg onload=\"window.pwned = 'svg'\"></svg>",
  "<iframe srcdoc=\"<script>parent.pwned = 'iframe'</script>\"></iframe>",
  "<a href=\"javascript:window.pwned='href'\" id=js>raw link</a>",
  "[md link](javascript:window.pwned='md')", "", "after",
].join("\n");

let server, browser, page, book, puts, bundle, origin, failSearch, failSave, holdSearch;

const files = () => Object.entries(book).map(([path, p]) => ({ path, title: p.title, bytes: p.text.length, modified: p.modified }));
function api(req, res, body) {
  const url = new URL(req.url, "http://x");
  const send = (code, data) => { res.writeHead(code, { "content-type": "application/json" }); res.end(typeof data === "string" ? data : JSON.stringify(data)); };
  const m = /^\/api\/owners\/own\/(book-search|book)(?:\/(.*))?$/.exec(url.pathname);
  if (!m) return send(200, []);
  if (m[1] === "book-search") {
    if (failSearch) return send(500, "boom");
    const q = url.searchParams.get("q").toLowerCase();
    const hits = q ? files().filter((f) => `${f.title} ${book[f.path].text}`.toLowerCase().includes(q) && (url.searchParams.get("archive") === "1" || !f.path.startsWith("archivo/"))) : [];
    const answer = () => send(200, { hits: hits.map((f) => ({ path: f.path, title: f.title, snippet: book[f.path].text })), total: hits.length });
    if (holdSearch && q === holdSearch.q) { holdSearch.answer = answer; return undefined; }
    return answer();
  }
  if (!m[2]) return send(200, { owner_id: "own", files: files() });
  const path = decodeURIComponent(m[2]);
  const p = book[path];
  if (!p) return send(404, "not found");
  if (req.method === "PUT") {
    const b = JSON.parse(body);
    puts.push(b);
    if (failSave) return send(503, "offline");
    if (b.revision && b.revision !== `r:${p.text}`) return send(409, "changed");
    p.text = b.content;
  }
  return send(200, { path, content: p.text, editable: path === "PROJECT.md", revision: `r:${p.text}` });
}

if (!skip) before(async () => {
  const out = await build({
    stdin: {
      contents: `
        import "./src/util/sanitize.js";
        import { h, render } from "preact";
        import { setState } from "./src/data/store.js";
        import { useStore } from "./src/hooks/useStore.js";
        import { ownersSlice } from "./src/data/owners.js";
        import { openSessionPanel, sessionPanelView } from "./src/data/session-panel.js";
        import { SessionPanel } from "./src/components/SessionPanel/SessionPanel.jsx";
        const session = { id: "s", kind: "owner", title: "Bistró", cwd: "/p", state: "idle", messages: [] };
        setState((s) => ({ sessions: { s: session }, owners: { ...ownersSlice(s), loaded: true, list: [{ id: "own", name: "Bistró", session_id: "s", root: "/p" }] } }));
        function App() { const v = useStore((s) => sessionPanelView(s, "s")); return h(SessionPanel, { session, open: v.open, page: v.page }); }
        openSessionPanel("s", "book");
        render(h(App), document.getElementById("root"));
      `,
      resolveDir: frontend, loader: "jsx",
    },
    bundle: true, write: false, format: "iife", platform: "browser", logLevel: "silent",
    jsx: "automatic", jsxImportSource: "preact", loader: { ".css": "empty" },
  });
  bundle = out.outputFiles[0].text;
  server = http.createServer((req, res) => {
    if (req.url === "/bundle.js") { res.setHeader("content-type", "text/javascript"); return res.end(bundle); }
    if (req.url.startsWith("/api/")) {
      let body = "";
      req.on("data", (c) => { body += c; });
      req.on("end", () => api(req, res, body));
      return undefined;
    }
    res.setHeader("content-type", "text/html");
    return res.end("<!doctype html><style>.zl-panel-body{height:420px;overflow-y:auto}.bk-row{display:block}</style><div id=root></div><script src=/bundle.js></script>");
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  origin = `http://127.0.0.1:${server.address().port}`;
  browser = await (await loadChromium()).launch({ executablePath: process.env.MOA_CHROMIUM_PATH || undefined });
});

if (!skip) after(async () => { await browser?.close(); server?.close(); });

if (!skip) beforeEach(async () => {
  await page?.close();
  puts = [];
  failSearch = false;
  failSave = false;
  holdSearch = null;
  book = {
    "PROJECT.md": { title: "Bistró", text: "# Bistró\n\nRules", modified: at(1) },
    "decisions/evil.md": { title: "Evil page", text: EVIL, modified: at(0) },
    "decisions/links.md": { title: "Links page", text: "# Links page\n\n[other](other.md) and [gone](gone.md)", modified: at(0) },
    "decisions/other.md": { title: "Other page", text: "# Other page\n\nMenú de Navidad", modified: at(2) },
    "work/untitled-note.md": { text: "no heading", modified: at(3) },
    "archivo/old.md": { title: "Old awning", text: "# Old awning", modified: at(0) },
  };
  for (let i = 0; i < 260; i++) book[`decisions/d-${i}.md`] = { title: `Decision number ${i}`, text: `# Decision number ${i}\n\nWhy ${i}`, modified: at(10 + i) };
  page = await browser.newPage();
  await page.goto(origin);
  await page.waitForSelector(".bk-row");
});

const row = (title) => page.locator(".bk-row", { hasText: title }).first();
const scroller = () => page.locator(".zl-panel-body");
const top = () => scroller().evaluate((e) => e.scrollTop);
const back = async () => { await page.locator(".zl-back").click(); };

run("nothing a page says can run", async () => {
  await row("Evil page").click();
  await page.waitForSelector("text=after");
  for (const a of await page.locator(".bk-prose a").all()) await a.click();
  await page.waitForTimeout(400);
  assert.equal(await page.evaluate(() => window.pwned), undefined);
  assert.equal(await page.locator(".bk-prose").locator("script, iframe, [onerror], [onload], a[href^=javascript]").count(), 0);
  assert.equal(page.url(), `${origin}/`);
});

run("a title cannot carry markup into the list or the page", async () => {
  book["decisions/other.md"].title = "<img src=x onerror=\"window.pwned=1\">";
  await page.reload();
  await row("onerror").click();
  await page.waitForSelector(".bk-prose");
  assert.equal(await page.evaluate(() => window.pwned), undefined);
  assert.equal(await page.locator("img").count(), 0);
});

run("a link opens its page and back returns to the one it was in; a broken one stays put", async () => {
  await row("Links page").click();
  await page.locator(".bk-prose a", { hasText: "gone" }).click();
  assert.equal(await page.locator(".bk-page-t").innerText(), "Links page");
  assert.equal(page.url(), `${origin}/`);
  await page.locator(".bk-prose a", { hasText: "other" }).click();
  await page.waitForSelector("text=Menú de Navidad");
  await back();
  await page.waitForSelector(".bk-page-t:has-text('Links page')");
  await back();
  await page.waitForSelector(".bk-row");
});

run("every page can be reached, the archive only from its group, and back keeps the place", async () => {
  assert.equal(await row("Old awning").count(), 0);
  assert.match(await row("Untitled note").innerText(), /In progress/);
  await page.locator(".bk-group", { hasText: "Decisions" }).click();
  while (await page.locator(".bk-more").count()) await scroller().evaluate((e) => { e.scrollTop = e.scrollHeight; });
  assert.equal(await page.locator(".bk-row").count(), 263);
  await scroller().evaluate((e) => { e.scrollTop = Math.round(e.scrollHeight * 0.8); });
  const before = await top();
  const box = await scroller().boundingBox();
  await page.mouse.click(box.x + 60, box.y + 260);
  await page.waitForSelector(".bk-prose");
  assert.equal(await top(), 0);
  await back();
  await page.waitForSelector(".bk-row");
  assert.equal(await top(), before);
  await page.locator(".bk-group", { hasText: "Archive" }).click();
  assert.equal(await row("Old awning").count(), 1);
});

run("search: found, kept on the way back, the archive on request, nothing, and an error", async () => {
  const field = page.locator(".bk-search input");
  await field.fill("navidad");
  await row("Other page").waitFor();
  assert.equal(await page.locator(".bk-row").count(), 1);
  await row("Other page").click();
  await page.waitForSelector(".bk-prose");
  await back();
  assert.equal(await field.inputValue(), "navidad");
  assert.equal(await page.locator(".bk-row").count(), 1);
  await field.fill("awning");
  await page.waitForSelector("text=Nothing matches “awning”");
  await page.getByRole("button", { name: "Search the archive too" }).click();
  await row("Old awning").waitFor();
  failSearch = true;
  await field.fill("terrace");
  await page.waitForSelector("text=The search didn't work");
});

run("the summary keeps what is typed and never replaces what the owner wrote meanwhile", async () => {
  const mine = page.getByRole("textbox", { name: "Project summary", exact: true });
  const edit = async () => { await row("Project summary").click(); };
  await edit();
  await page.getByRole("button", { name: "Edit" }).click();
  await back();
  assert.match(await row("Project summary").innerText(), /What every session here knows/);
  await edit();
  await page.getByRole("button", { name: "Edit" }).click();
  await mine.fill("my text");
  await back();
  assert.match(await row("Project summary").innerText(), /Your changes are not saved/);
  // Reopening reads the page again: the owner writes only after that answer.
  const read = page.waitForResponse((r) => r.url().endsWith("/book/PROJECT.md"));
  await edit();
  await (await read).finished();
  assert.equal(await mine.inputValue(), "my text");
  book["PROJECT.md"].text = "the owner's text";
  await page.getByRole("button", { name: "Save" }).click();
  await page.waitForSelector("text=The owner changed this page");
  assert.equal(book["PROJECT.md"].text, "the owner's text");
  assert.equal(await mine.inputValue(), "my text");
  await page.getByRole("tab", { name: "The owner's" }).click();
  assert.equal(await page.getByRole("textbox", { name: /owner's version/ }).inputValue(), "the owner's text");
  await page.getByRole("button", { name: "Replace with yours" }).click();
  await page.waitForSelector(".bk-prose:has-text('my text')");
  assert.equal(book["PROJECT.md"].text, "my text");
  assert.equal(puts.length, 2);
});

run("a second conflict in a row is told apart from the first", async () => {
  await row("Project summary").click();
  await page.getByRole("button", { name: "Edit" }).click();
  await page.locator(".bk-edit textarea").fill("mine");
  book["PROJECT.md"].text = "second";
  await page.getByRole("button", { name: "Save" }).click();
  await page.waitForSelector("text=The owner changed this page");
  book["PROJECT.md"].text = "third";
  await page.getByRole("button", { name: "Replace with yours" }).click();
  await page.waitForSelector("text=The owner changed it again");
  assert.equal(await page.locator(".bk-edit textarea").inputValue(), "third");
  assert.equal(book["PROJECT.md"].text, "third");
  await page.getByRole("tab", { name: "Your text" }).click();
  assert.equal(await page.locator(".bk-edit textarea").inputValue(), "mine");
});

run("a text that could not be saved is still there after a reload", async () => {
  await row("Project summary").click();
  await page.getByRole("button", { name: "Edit" }).click();
  await page.locator(".bk-edit textarea").fill("typed offline");
  failSave = true;
  await page.getByRole("button", { name: "Save" }).click();
  await page.waitForFunction(() => !document.querySelector(".bk-edit-foot button:last-child").disabled);
  await page.reload();
  assert.match(await row("Project summary").innerText(), /Your changes are not saved/);
  await row("Project summary").click();
  await page.waitForSelector(".bk-edit");
  assert.equal(await page.locator(".bk-edit textarea").inputValue(), "typed offline");
  failSave = false;
  await page.getByRole("button", { name: "Save" }).click();
  await page.waitForSelector(".bk-prose:has-text('typed offline')");
  await page.reload();
  assert.match(await row("Project summary").innerText(), /What every session here knows/);
});

run("a slow answer to an earlier search never replaces the latest", async () => {
  holdSearch = { q: "links" };
  const field = page.locator(".bk-search input");
  await field.fill("links");
  while (!holdSearch.answer) await page.waitForTimeout(20);
  await field.fill("navidad");
  await row("Other page").waitFor();
  const late = page.waitForResponse((r) => r.url().includes("q=links"));
  holdSearch.answer();
  await (await late).finished();
  await page.waitForTimeout(100);
  assert.deepEqual(await page.locator(".bk-t").allInnerTexts(), ["Other page"]);
});

run("the archive can be opened even when nothing else is left", async () => {
  book = { "archivo/old.md": { title: "Old awning", text: "# Old awning", modified: at(0) } };
  await page.reload();
  await page.locator(".bk-group", { hasText: "Archive" }).click();
  await row("Old awning").waitFor();
});
