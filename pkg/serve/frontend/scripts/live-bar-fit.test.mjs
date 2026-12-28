// Real-Chromium layout test of the line over the composer: whatever it says and
// however much the tally counts, nothing in the row is drawn over anything else.
//
//   cd pkg/serve/frontend && node --test scripts/live-bar-fit.test.mjs
//
// Playwright and Chromium come from where markdown-security.test.mjs says.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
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

let browser, page;

if (!skip) before(async () => {
  const out = await build({
    stdin: {
      contents: `
        import "./src/index.css";
        import { h, render } from "preact";
        import { setState } from "./src/data/store.js";
        import { forYouSlice } from "./src/data/for-you.js";
        import { LiveBar } from "./src/layout/LiveBar/LiveBar.jsx";
        import "./src/components/Owners/OwnerRow.css";
        import "./src/layout/Composer/Composer.css";
        import "./src/layout/mobile/MobileComposer/MobileComposer.css";
        const NOW = 1800000000000;
        const many = (n, of) => Array.from({ length: n }, (_, i) => of(i));
        const HOSTS = { phone: ["mconv", "mcomposer zl-dock"], desk: ["conversation-main", "zl-dock"], pane: ["", "zl-dock is-pane"] };
        const SAYS = {
          ended: {},
          waiting: { state: "permission" },
          running: { state: "running", runStartedAtMs: NOW - 754000, liveLabel: "Running a command that takes long…" },
          reports: { pendingReports: { count: 12, due_at: Date.now() + 38000 } },
        };
        const el = document.getElementById("root");
        let shown = 0;
        window.show = async ({ host, says, held, live = "running", zoom = 1, ...n }) => {
          render(null, el);
          const session = { id: "s", state: "idle", historyHydrated: true, messages: [{ role: "user" }], ...SAYS[says] };
          // A question is announced once, so each one has its own id.
          const ask = { id: "ask" + shown++, kind: "question", async: true, session_id: "s", questions: [{ question: "Shall we ship the new release tonight?" }] };
          setState((s) => ({
            isMobile: true, sessionsLoaded: true, activeSession: "s", sessions: { s: session },
            forYou: { ...forYouSlice(s), items: says === "next" ? [ask] : [] },
            nextQuestion: says === "next" ? { from: "s", key: ask.id, who: "Another session" } : null,
          }));
          const pins = {
            ask: says === "notice" ? ask : null,
            waiting: many(n.questions, (i) => ({ id: "q" + i, kind: "question", session_id: "s", questions: [{ question: "Ship it?" }] })),
            held: held ? { id: "h", with_owner: held, questions: [{ question: "Which one?" }] } : null,
            late: many(n.late, (id) => ({ id })),
            requests: many(n.requests, (id) => ({ id })),
            upcoming: n.next ? [{ id: "u", next: NOW + n.next * 60000 }] : [],
          };
          const link = says.startsWith("link") ? { phase: says.slice(5), since: NOW } : null;
          const agents = [
            ...many(n.stopped, (i) => ({ id: "e" + i, kind: "session", state: "error", name: "e" })),
            ...many(n.background, (i) => ({ id: "l" + i, kind: "session", state: live, name: "l" })),
          ];
          const [outer, dock] = HOSTS[host];
          render(h("div", { class: outer }, h("div", { class: dock },
            h(LiveBar, { session, agents, pins, link, nowMs: NOW, phone: host === "phone", dense: host === "pane", onStop() {} }))), el);
          // The announcements come in from an effect, some frames later.
          const announces = says === "notice" || says === "next";
          for (let i = 0; i < 60 && announces && !el.querySelector(".zl-live-notice, .zl-live-next"); i++) await new Promise(requestAnimationFrame);
          // Larger text, as a device's font size setting makes it: letters
          // grow and boxes in px do not.
          if (zoom !== 1) {
            const all = [...el.querySelectorAll(".zl-live, .zl-live *")];
            const sizes = all.map((e) => parseFloat(getComputedStyle(e).fontSize));
            all.forEach((e, i) => { e.style.fontSize = sizes[i] * zoom + "px"; });
          }
        };
        // What is really painted of an element: its box cut by its clippers.
        const seen = (e) => {
          let { left, right, top, bottom } = e.getBoundingClientRect();
          for (let p = e.parentElement; p && !p.classList.contains("zl-live"); p = p.parentElement) {
            if (getComputedStyle(p).overflowX === "visible") continue;
            const c = p.getBoundingClientRect();
            left = Math.max(left, c.left); right = Math.min(right, c.right);
            top = Math.max(top, c.top); bottom = Math.min(bottom, c.bottom);
          }
          return right - left > 0.5 && bottom - top > 0.5 ? { left, right, top, bottom } : null;
        };
        window.measure = () => {
          const bar = el.querySelector(".zl-live-bar");
          const row = bar.getBoundingClientRect();
          const parts = [...bar.querySelectorAll(".zl-live-dot, .zl-live-ended-mark, .zl-live-ended-title, .zl-live-ended-summary, .zl-live-txt, .zl-live-el, .ow-pending-reports, .zl-live-seg > *, .zl-live-n, .zl-live-chev, .zl-live-stop > *, .zl-link > *, .zl-live-notice > *, .zl-live-next button > *")]
            .filter((e) => !e.closest(".is-noticing > .zl-live-now")) // faded out under the announcement
            .filter((e) => e.getClientRects().length)
            .map((e) => ({ name: e.getAttribute("class") + ":" + e.textContent, box: seen(e), full: e.getBoundingClientRect() }));
          const drawn = parts.filter((p) => p.box);
          const problems = [];
          drawn.forEach((a, i) => {
            if (a.box.right > row.right + 0.5 || a.box.left < row.left - 0.5) problems.push(a.name + " leaves the row");
            for (const b of drawn.slice(i + 1)) {
              if (Math.min(a.box.right, b.box.right) - Math.max(a.box.left, b.box.left) > 0.5
                && Math.min(a.box.bottom, b.box.bottom) - Math.max(a.box.top, b.box.top) > 0.5) problems.push(a.name + " over " + b.name);
            }
          });
          const whole = (e) => { const b = seen(e), f = e.getBoundingClientRect(); return !!b && Math.abs(b.right - b.left - f.width) < 0.5 && Math.abs(b.bottom - b.top - f.height) < 0.5; };
          for (const e of bar.querySelectorAll(".zl-live-seg, .zl-live-n")) {
            const amber = e.matches(".is-wait, .zl-live-n:not(.is-quiet)");
            if (e.getClientRects().length && !whole(e) && (amber || seen(e))) problems.push("cut: " + e.textContent);
            if (amber && !e.getClientRects().length) problems.push("gone: " + e.textContent);
          }
          const chev = bar.querySelector(".zl-live-chev");
          if (!chev || !whole(chev)) problems.push("cut: chevron");
          return {
            problems,
            announcing: !!bar.querySelector(".zl-live-notice, .zl-live-next"),
            words: [...bar.querySelectorAll(".zl-live-seg .zl-live-word")].filter((e) => seen(e)).map((e) => e.textContent),
            // The words of the sentence that are painted, and any painted in part.
            since: (() => { const e = bar.querySelector(".zl-link-since"); return !e || !e.getClientRects().length || e.scrollWidth <= e.clientWidth; })(),
            retry: (() => { const e = bar.querySelector(".zl-link-retry"); return !!e && whole(e); })(),
            link: (() => { const e = bar.querySelector(".zl-link-t"); return !!e && e.scrollWidth <= e.clientWidth + 1; })(),
            said: (() => {
              const line = bar.querySelector(".live-sentence-line, .zl-live-ended-title, .ow-pending-reports");
              if (!line) return null;
              const text = line.firstChild, box = seen(line), out = { whole: [], cut: [] };
              // A cut line paints "…" over the letters it has no room for.
              const style = getComputedStyle(line), pen = document.createElement("canvas").getContext("2d");
              pen.font = style.font;
              if (box && style.whiteSpace === "nowrap" && line.scrollWidth > line.clientWidth) box.right -= pen.measureText("…").width;
              for (const m of text.data.matchAll(/\\S+/g)) {
                const range = document.createRange();
                range.setStart(text, m.index); range.setEnd(text, m.index + m[0].length);
                const w = range.getBoundingClientRect(), mid = (w.top + w.bottom) / 2;
                if (!box || mid < box.top || mid > box.bottom || w.left > box.right - 0.5) continue;
                (w.right <= box.right + 0.5 ? out.whole : out.cut).push(m[0]);
              }
              return out;
            })(),
            title: (() => { const e = bar.querySelector(".zl-live-ended-title"); return e && e.scrollWidth <= e.clientWidth + 1; })(),
          };
        };
      `,
      resolveDir: frontend, loader: "jsx",
    },
    bundle: true, write: false, outdir: "out", format: "iife", platform: "browser", logLevel: "silent",
    jsx: "automatic", jsxImportSource: "preact", loader: { ".woff2": "dataurl", ".svg": "dataurl" },
  });
  const file = (ext) => out.outputFiles.find((f) => f.path.endsWith(ext)).text;
  browser = await (await loadChromium()).launch({ executablePath: process.env.MOA_CHROMIUM_PATH || undefined });
  page = await browser.newPage({ reducedMotion: "reduce" });
  page.on("pageerror", (e) => console.error(e));
  // An origin of its own: the app reads localStorage.
  await page.route("**", (r) => r.fulfill({ contentType: "text/html", body: "<!doctype html><meta charset=utf-8><body><div id=root></div>" }));
  await page.goto("http://moa.test/");
  await page.addStyleTag({ content: file(".css") });
  await page.addScriptTag({ content: file(".js"), type: "module" });
  await page.evaluate(() => document.fonts.ready);
});

if (!skip) after(() => browser?.close());

const NONE = { questions: 0, late: 0, stopped: 0, requests: 0, next: 0, background: 0 };
const REPORTED = { ...NONE, questions: 1, stopped: 1, requests: 3, next: 11, background: 7 };
const WORST = { questions: 128, late: 117, stopped: 104, requests: 126, next: 600, background: 135, held: "a-team-with-a-long-name" };
// A session waits that For you has not told of yet: the last count is amber.
const PARKED = { ...REPORTED, late: 2, requests: 126, live: "permission" };
const TWO = { ...NONE, questions: 2, requests: 1 };

async function at(width, props) {
  await page.setViewportSize({ width, height: 400 });
  return page.evaluate(async (p) => { await window.show(p); return window.measure(); }, props);
}

run("nothing in the row is drawn over anything else", async () => {
  const failed = [];
  for (const [host, widths] of Object.entries({ phone: [320, 360, 393, 430], pane: [320, 400, 480, 580, 700], desk: [600, 900, 1440] })) {
    for (const width of widths) for (const zoom of [1, 1.35]) for (const says of ["ended", "waiting", "running", "reports", "notice", "next"]) {
      for (const [name, counts] of Object.entries({ REPORTED, WORST, PARKED, TWO })) {
        const { problems, announcing } = await at(width, { host, says, zoom, ...counts });
        assert.equal(announcing, says === "notice" || says === "next");
        if (problems.length) failed.push(`${host} ${width} x${zoom} ${says} ${name}: ${problems.join("; ")}`);
      }
    }
  }
  assert.equal(failed.length, 0, failed.join("\n"));
});

run("the count's words go before the sentence is touched", async () => {
  const reported = await at(393, { host: "phone", says: "ended", ...REPORTED });
  assert.deepEqual(reported.words, []);
  assert.equal(reported.title, true);
  // With room, the chip still speaks.
  const wide = await at(1440, { host: "desk", says: "ended", ...REPORTED });
  assert.deepEqual(wide.words, ["question", "stopped", "requests", "in 11 min"]);
  assert.equal(wide.title, true);
  const two = await at(393, { host: "phone", says: "ended", ...TWO });
  assert.deepEqual(two.words, ["questions", "request"]);
  assert.equal(two.title, true);
});

run("a full tally on a phone leaves whole words of the sentence, or none", async () => {
  const running = await at(393, { host: "phone", says: "running", ...REPORTED });
  assert.equal(running.said.whole[0], "Running");
  for (const width of [320, 340, 360, 375, 393, 430]) for (const zoom of [1, 1.35]) for (const says of ["ended", "waiting", "running", "reports"]) {
    for (const counts of [REPORTED, WORST, PARKED]) {
      const { said } = await at(width, { host: "phone", says, zoom, ...counts });
      assert.deepEqual(said.cut, [], `${width} x${zoom} ${says}: ${JSON.stringify(said)}`);
    }
  }
});

run("without a connection the line says so whole, and Reconnect is always there", async () => {
  const failed = [];
  for (const [host, widths] of Object.entries({ phone: [320, 360, 393, 430], pane: [320, 480, 700], desk: [600, 700, 900, 1440] })) {
    for (const width of widths) for (const zoom of [1, 1.35]) for (const phase of ["reconnecting", "offline", "unreachable"]) {
      for (const [name, counts] of Object.entries({ NONE, REPORTED, WORST, PARKED, TWO })) {
        const { problems, retry, link, since } = await at(width, { host, says: "link-" + phase, zoom, ...counts });
        const where = `${host} ${width} x${zoom} ${phase} ${name}`;
        // An empty tally draws no chip.
        const real = problems.filter((p) => name !== "NONE" || !p.includes("chevron"));
        if (real.length) failed.push(`${where}: ${real.join("; ")}`);
        if (phase !== "reconnecting" && !retry) failed.push(`${where}: Reconnect is cut`);
        if (!since && zoom === 1) failed.push(`${where}: the time is cut`);
        // Larger text beside hundreds of things may end in "…".
        if (!link && zoom === 1 && name !== "WORST") failed.push(`${where}: the words are cut`);
      }
    }
  }
  assert.equal(failed.length, 0, failed.join("\n"));
});
