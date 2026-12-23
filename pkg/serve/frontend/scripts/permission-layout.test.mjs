// Real-Chromium layout test: on a phone, Allow is never on screen without the
// start of the command it approves (hooks/usePermissionFit.js). bun has no
// layout engine, and this is all geometry.
//
//   cd pkg/serve/frontend && node --test scripts/permission-layout.test.mjs
//
// playwright-core and Chromium are found as in markdown-security.test.mjs.
// MOA_SHOTS=<dir> also saves what each case looks like.
import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import http from "node:http";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { createRequire } from "node:module";
import { build } from "esbuild";

const frontend = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const skip = typeof Bun !== "undefined"; // `bun test` globs this file too
const run = skip ? () => {} : test;

async function loadChromium() {
  const dir = process.env.MOA_PLAYWRIGHT_CORE;
  const mod = await import(dir ? pathToFileURL(createRequire(join(dir, "noop.cjs")).resolve(dir)).href : "playwright-core");
  return mod.chromium ?? mod.default.chromium;
}

const SCRIPT = `set -euo pipefail
cd /srv/bookings
for room in terrace inside bar; do
  rsync -a --delete "photos/$room/" "server:/var/www/photos/$room/"
done
ssh server "systemctl reload nginx && rm -rf /var/cache/nginx/*"
curl -fsS https://bookings.example/health`;
const bash = (command, extra) => ({ tool_name: "bash", args: { command, ...extra }, allow_pattern: `Bash(${command.split(" ")[0]}:*)` });
const PERMS = {
  short: bash("ls"),
  line: bash("rsync -a photos/ server:/var/www/photos/", { timeout: 600, async: true }),
  long: bash(`rsync -a ${Array.from({ length: 40 }, (_, i) => `photos/room-${i}/`).join(" ")} server:/var/www/photos/`),
  script: bash(SCRIPT),
  edit: { tool_name: "edit", args: { path: "menu.txt", oldText: "Autumn menu\n", newText: "Winter menu\nChestnut soup\n" }, allow_pattern: "edit(menu.txt)" },
  mcp: { tool_name: "mcp__bookings__cancel_booking_and_notify", args: { booking: "R-20412", reason: "The kitchen is closed", notify: true } },
};

let server, browser, url;
if (!skip) before(async () => {
  const out = await build({
    stdin: {
      contents: `
        import "./src/index.css";
        import { h, render } from "preact";
        import { setState, updateSession } from "./src/data/store.js";
        import { MobileConversationScreen } from "./src/layout/index.js";
        import { Row } from "./src/components/ForYou/ForYou.jsx";
        import { VoiceCallScreen } from "./src/components/VoiceCall/VoiceCall.jsx";
        window.sent = [];
        window.fetch = async (url, init) => /permission/.test(url) && window.sent.push(JSON.parse(init?.body || "{}"))
          ? new Response('{"error":"The decision could not be saved"}', { status: 500 }) : Response.json({});
        window.openPhone = (session) => {
          setState({ isMobile: true, sessionsLoaded: true, activeSession: "s1", view: null, sessions: { s1: {
            id: "s1", title: "Bookings", cwd: "/srv/bookings", state: "permission", permissionMode: "ask", historyHydrated: true, subagents: {},
            messages: [{ role: "user", msg_id: "m1", content: [{ type: "text", text: "Publish the photos" }] },
              { role: "assistant", msg_id: "m2", content: [{ type: "text", text: "I have compared them, dish by dish. ".repeat(30) }] }],
            ...session } } });
          render(h(MobileConversationScreen, { forceMobile: true }), document.getElementById("root"));
        };
        window.openRow = (perm) => render(h("ul", { class: "fy-phone fy-list" }, h(Row, { phone: true, open: true, row: { session: "Bookings",
          item: { id: perm.id, kind: "permission", session_id: "s1", tool: perm.tool_name, args: perm.args } } })), document.getElementById("root"));
        window.openCall = () => { setState({ voiceCall: { screen: true, active: true, phase: "listening", sessionId: "s1", passed: [], asks: 0, maxAsks: 5 } });
          render(h(VoiceCallScreen), document.body.appendChild(document.createElement("div"))); };
        window.updatePhone = (patch) => updateSession("s1", patch);`,
      resolveDir: frontend,
    },
    bundle: true, write: false, format: "iife", platform: "browser", logLevel: "silent", outdir: "/out",
    jsx: "automatic", jsxImportSource: "preact", loader: { ".woff2": "dataurl", ".svg": "dataurl" },
  });
  const file = (ext) => out.outputFiles.find((f) => f.path.endsWith(ext)).text;
  const files = { "/app.js": ["text/javascript", file(".js")], "/app.css": ["text/css", file(".css")] };
  server = http.createServer((req, res) => {
    const [type, body] = files[req.url] || ["text/html", `<!doctype html><html class="mobile-locked"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="stylesheet" href="/app.css"><body><div id="root"></div><script src="/app.js"></script>`];
    res.setHeader("content-type", `${type}; charset=utf-8`);
    res.end(body);
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  url = `http://127.0.0.1:${server.address().port}/`;
  browser = await (await loadChromium()).launch({ executablePath: process.env.MOA_CHROMIUM_PATH || undefined });
});
if (!skip) after(async () => {
  await browser?.close();
  server?.close();
});

// iOS's keyboard shrinks only the visual viewport.
const iosKeyboard = (height) => {
  const real = Object.getOwnPropertyDescriptor(VisualViewport.prototype, "height").get;
  let up = false;
  Object.defineProperty(visualViewport, "height", { configurable: true, get: () => real.call(visualViewport) - (up ? height : 0) });
  window.keyboard = (on) => { up = on; visualViewport.dispatchEvent(new Event("resize")); };
};

async function phone(size, session, { safe = false } = {}) {
  const [width, height] = size.split("x").map(Number);
  const context = await browser.newContext({ viewport: { width, height }, isMobile: true, hasTouch: true, colorScheme: "dark" });
  const page = await context.newPage();
  page.on("pageerror", (error) => assert.fail(error));
  await page.addInitScript(iosKeyboard, height < 600 ? 253 : 336);
  await page.goto(url);
  if (safe) await page.addStyleTag({ content: ":root { --shell-top: 47px !important; --shell-bottom: 34px !important; }" });
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate((s) => window.openPhone(s), session);
  await page.waitForTimeout(300);
  return page;
}

const look = (page) => page.evaluate(() => {
  const box = (el) => el.getBoundingClientRect();
  const hit = (x, y) => document.elementFromPoint(x, y);
  const card = document.querySelector(".mconv-blocking .zl-ask");
  const command = card.querySelector(".zl-ask-cmd");
  const text = card.querySelector(".zl-ask-cmd-text");
  const primary = card.querySelector(".is-primary");
  const height = window.visualViewport.height;
  const seen = (el) => {
    const r = box(el);
    return [r.left + 3, r.right - 3].every((x) => el.contains(hit(x, r.top + r.height / 2)));
  };
  let lines = 0;
  const line = parseFloat(getComputedStyle(text).lineHeight);
  for (let y = box(text).top + line / 2; y < box(text).bottom && text.contains(hit(box(text).left + 4, y)); y += line) lines += 1;
  const title = card.querySelector(".zl-ask-head");
  return {
    lines,
    total: Math.round(box(text).height / line),
    more: command.hasAttribute("data-more") && getComputedStyle(command, "::after").content !== "none",
    hidden: command.scrollHeight - command.clientHeight > 1,
    buttons: [...card.querySelectorAll(".zl-ask-acts > .zl-ask-btn")].every((b) => seen(b) && box(b).bottom <= height && box(b).height >= 44),
    title: !box(title).height || seen(title.querySelector(".zl-ask-t")),
    allow: box(primary).top,
    scrolls: card.scrollHeight - card.clientHeight > 1,
    wide: document.documentElement.scrollWidth > innerWidth,
  };
});

async function check(page, name, least = 2) {
  if (process.env.MOA_SHOTS) await page.screenshot({ path: join(process.env.MOA_SHOTS, `${name.replaceAll(" ", "-")}.png`) });
  const s = await look(page);
  const why = `${name}: ${JSON.stringify(s)}`;
  assert.ok(s.lines >= Math.min(s.total, least), `the start of the command is in sight — ${why}`);
  assert.ok(s.buttons, `the whole decision is in sight, over nothing — ${why}`);
  assert.ok(s.title, `nothing is painted over the title — ${why}`);
  assert.equal(s.more, s.hidden, `what goes on below is told — ${why}`);
  assert.ok(!s.scrolls && !s.wide, `only the command scrolls — ${why}`);
  return s;
}

const perm = (name) => ({ pendingPerm: { id: `perm-${name}`, ...PERMS[name] } });

run("the command is above Allow on every phone, whatever the tool", async () => {
  for (const size of ["320x480", "320x568", "360x640", "390x420", "390x664", "390x844"]) {
    for (const safe of [false, true]) {
      const page = await phone(size, perm("short"), { safe });
      for (const name of Object.keys(PERMS)) {
        await page.evaluate((p) => window.updatePhone(p), perm(name));
        await page.waitForTimeout(60);
        await check(page, `${size} ${name}${safe ? " safe" : ""}`);
      }
      await page.context().close();
    }
  }
});

run("the whole command can be read in the card, and the next one opens at its start", async () => {
  const page = await phone("320x568", perm("script"));
  const scroll = () => page.evaluate(() => {
    const el = document.querySelector(".zl-ask-cmd");
    el.scrollTop = 1e6;
    return el.querySelector(".zl-ask-rule-v").getBoundingClientRect().bottom <= el.getBoundingClientRect().bottom;
  });
  assert.ok(await scroll(), "it scrolls to its end");
  await page.waitForTimeout(100);
  assert.equal((await look(page)).more, false);
  await page.evaluate((p) => window.updatePhone(p), perm("long"));
  await page.waitForTimeout(100);
  assert.equal(await page.evaluate(() => document.querySelector(".zl-ask-cmd").scrollTop), 0);
  await check(page, "320x568 next");
  await page.context().close();
});

run("what else takes room gives it back: MCP banner, toggles, draft, error, question", async () => {
  const cases = {
    banner: { untrustedMcp: true },
    auto: { permissionMode: "auto" },
    question: { pendingAsk: { id: "a1", questions: [{ question: "Today or Monday?", options: ["Today", "Monday"] }] } },
    draft: {},
    error: {},
  };
  for (const size of ["320x568", "360x640", "390x844"]) {
    for (const [name, extra] of Object.entries(cases)) {
      const page = await phone(size, { ...perm("script"), ...extra });
      if (name === "draft") {
        await page.locator("textarea.zl-ta").fill("One\nTwo\nThree\nFour\nFive");
        await page.evaluate(() => document.activeElement.blur());
      }
      if (name === "error") await page.locator(".zl-ask .is-primary").tap();
      await page.waitForTimeout(300);
      await check(page, `${size} with ${name}`);
      await page.context().close();
    }
  }
});

run("over the keyboard, the decision and its command stay in sight and one tap decides", async () => {
  for (const size of ["320x568", "390x844"]) {
    for (const kind of ["ios", "android"]) {
      for (const field of ["composer", "feedback"]) {
        const page = await phone(size, perm("script"));
        const [width, height] = size.split("x").map(Number);
        const keyboard = async (on) => {
          if (kind === "ios") await page.evaluate((v) => window.keyboard(v), on);
          else await page.setViewportSize({ width, height: height - (on ? (height < 600 ? 253 : 336) : 0) });
          await page.waitForTimeout(300);
        };
        if (field === "feedback") await page.locator(".zl-ask button:visible", { hasText: "feedback" }).tap();
        await page.locator(field === "feedback" ? ".perm-inline-field input" : "textarea.zl-ta").tap();
        await keyboard(true);
        await page.keyboard.type("Wait");
        await check(page, `${size} ${kind} keyboard ${field}`, 1);
        const typed = await page.evaluate(() => {
          const r = document.activeElement.getBoundingClientRect();
          return document.activeElement.value === "Wait" && r.top > 0 && r.bottom <= visualViewport.height;
        });
        assert.ok(typed, "the field typed in is in sight");
        const asked = page.waitForFunction(() => document.querySelector(".zl-ask-error"), null, { timeout: 3000 });
        await page.locator(".zl-ask .is-primary").tap();
        await asked;
        await page.evaluate(() => document.activeElement.blur());
        await keyboard(false);
        const back = await page.evaluate(() => {
          const r = document.querySelector(".mcomposer").getBoundingClientRect();
          return Math.round(r.bottom) === innerHeight && !document.querySelector("[data-over-keyboard]");
        });
        assert.ok(back, `the composer is back: ${size} ${kind} ${field}`);
        await page.context().close();
      }
    }
  }
});

run("nothing of it is left once decided", async () => {
  const page = await phone("320x568", perm("script"));
  await page.evaluate(() => window.updatePhone({ pendingPerm: null, state: "idle" }));
  await page.waitForTimeout(100);
  assert.equal(await page.evaluate(() => document.querySelector(".mconv").hasAttribute("data-fit")), false);
  await page.context().close();
});

// For you on a phone answers with the same evidence, and so does a call.
run("For you shows what a tool was given, whole or fading out, with Allow right under it", async () => {
  const page = await phone("320x568", {});
  const big = { tool_name: "write", args: { content: "Open from 13:00 to 16:00\n".repeat(200), path: "hours.txt" } };
  for (const [name, p] of Object.entries({ ...PERMS, big })) {
    await page.evaluate((p) => window.openRow(p), { id: `row-${name}`, ...p });
    await page.waitForTimeout(100);
    if (process.env.MOA_SHOTS) await page.screenshot({ path: join(process.env.MOA_SHOTS, `row-${name}.png`) });
    const r = await page.evaluate(() => {
      const el = document.querySelector(".fy-cmd");
      const allow = document.querySelector(".fy-perm .is-primary").getBoundingClientRect();
      return { text: el.textContent, more: el.hasAttribute("data-more"), hidden: el.scrollHeight - el.clientHeight > 1,
        gap: allow.top - el.getBoundingClientRect().bottom, bottom: allow.bottom };
    });
    for (const value of Object.values(p.args).filter((v) => typeof v === "string")) {
      assert.ok(r.text.includes(p.tool_name === "bash" ? value : JSON.stringify(value).slice(1, -1)), `${name}: ${value}`);
    }
    assert.equal(r.more, r.hidden, name);
    assert.ok(r.gap >= 0 && r.gap < 24 && r.bottom <= 568, `${name}: ${JSON.stringify(r)}`);
    if (p.args.path) assert.ok(r.text.indexOf(p.args.path) < 40, `${name}: the file goes first`);
  }
  await page.context().close();
});

run("a call's card shows the command above Allow too", async () => {
  for (const size of ["320x568", "390x844"]) {
    const page = await phone(size, perm("script"));
    await page.evaluate(() => window.openCall());
    await page.waitForTimeout(200);
    if (process.env.MOA_SHOTS) await page.screenshot({ path: join(process.env.MOA_SHOTS, `call-${size}.png`) });
    const r = await page.evaluate(() => {
      const box = (s) => document.querySelector(`.vcall-screen ${s}`).getBoundingClientRect();
      return { command: box(".zl-ask-cmd").height, over: box(".zl-ask-acts").top - box(".zl-ask-cmd").bottom, inside: box(".zl-ask-cmd").top >= box(".zl-ask").top };
    });
    assert.ok(r.command >= 60 && r.over >= 0 && r.inside, `${size}: ${JSON.stringify(r)}`);
    await page.context().close();
  }
});

// Always is for good: its button says the whole rule, or shows it first.
run("Always is never given without its whole rule in sight", async () => {
  const shot = async (page, name) => process.env.MOA_SHOTS && page.screenshot({ path: join(process.env.MOA_SHOTS, `${name}.png`) });
  for (const size of ["320x568", "390x420", "390x664", "390x844"]) {
    for (const name of ["line", "script", "folded"]) {
      // With a keyboard too, 390x420 has no room for a card at all (see below).
      for (const keyboard of size === "390x420" ? [false] : [false, true]) {
        const base = name === "folded" ? PERMS.short : PERMS[name];
        const rule = { line: "Bash(rsync:*)", script: `Bash(${SCRIPT})`, folded: "Bash(a\nb)" }[name];
        const page = await phone(size, { pendingPerm: { id: "p1", ...base, allow_pattern: rule } });
        if (keyboard) {
          await page.locator("textarea.zl-ta").tap();
          await page.evaluate(() => window.keyboard(true));
          await page.waitForTimeout(300);
        }
        const why = `${size} ${name}${keyboard ? " keyboard" : ""}`;
        const button = page.locator(".zl-ask-btn.is-always");
        const label = await button.evaluate((el) => {
          const b = el.querySelector("b");
          const r = b.getBoundingClientRect();
          const whole = b.scrollWidth <= b.clientWidth && b.contains(document.elementFromPoint(r.right - 4, r.top + r.height / 2));
          return { whole, text: b.textContent };
        });
        assert.equal(label.text, rule, why);
        assert.ok(await page.getByRole("button", { name: /^Always for Bash\(/ }).count(), `${why}: the name says the rule`);
        const sent = () => page.evaluate(() => window.sent);
        const spot = await button.evaluate((el) => { const r = el.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; });
        await shot(page, `always-${why.replaceAll(" ", "-")}-1`);
        await page.touchscreen.tap(...spot);
        await page.waitForTimeout(30);
        if (label.whole && name !== "folded") {
          assert.deepEqual((await sent()).map((d) => d.allow), [rule], why);
          await page.context().close();
          continue;
        }
        await page.touchscreen.tap(...spot); // a double tap
        await page.waitForTimeout(500);
        assert.deepEqual(await sent(), [], `${why}: nothing is given yet`);
        await shot(page, `always-${why.replaceAll(" ", "-")}-2`);
        const seen = await page.evaluate(() => {
          const box = document.querySelector(".zl-ask-cmd");
          const el = box.querySelector(".zl-ask-rule-v");
          const line = parseFloat(getComputedStyle(el).lineHeight);
          const r = el.getBoundingClientRect();
          const first = el.contains(document.elementFromPoint(r.left + 4, r.top + line / 2));
          box.scrollTop = r.bottom - box.getBoundingClientRect().bottom + 30;
          const e = el.getBoundingClientRect();
          return { first, last: el.contains(document.elementFromPoint(e.left + 4, e.bottom - line / 2)), text: el.textContent,
            buttons: [...document.querySelectorAll(".zl-ask-acts > .zl-ask-btn")].map((b) => {
              const q = b.getBoundingClientRect();
              return b.contains(document.elementFromPoint(q.left + q.width / 2, q.top + q.height / 2)) && q.bottom <= visualViewport.height;
            }) };
        });
        assert.deepEqual(seen, { first: true, last: true, text: rule, buttons: [true, true] }, why);
        assert.ok(await page.getByRole("button", { name: /^Always allow Bash\(/ }).count(), `${why}: the name says the rule`);
        await page.getByRole("button", { name: "Back", exact: true }).tap();
        await page.waitForTimeout(500);
        await page.touchscreen.tap(...spot);
        await page.waitForTimeout(500);
        await button.tap();
        await page.waitForTimeout(50);
        assert.deepEqual((await sent()).map((d) => d.allow), [rule], `${why}: the second tap gives it`);
        await page.context().close();
      }
    }
  }
});

run("the rule being shown does not pass to the next permission", async () => {
  const page = await phone("320x568", perm("script"));
  await page.locator(".is-always").tap();
  await page.waitForTimeout(100);
  assert.equal(await page.locator(".is-asked").count(), 2);
  await page.evaluate((p) => window.updatePhone(p), perm("line"));
  await page.waitForTimeout(100);
  assert.equal(await page.locator(".is-asked").count(), 0);
  await check(page, "320x568 after a rule");
  await page.context().close();
});

run("Stop is back as soon as the permission is answered, the main agent's or a subagent's", async () => {
  const stop = (page) => page.getByRole("button", { name: "Stop the run" }).count();
  for (const size of ["320x568", "390x420"]) {
    for (const subagents of [{}, { job1: { jobId: "job1", task: "Upload", status: "running", async: true } }]) {
      const page = await phone(size, { ...perm("script"), subagents });
      assert.equal(await stop(page), 0, `${size}: it gave way`);
      await page.evaluate(() => window.updatePhone({ pendingPerm: null, state: "running" }));
      await page.waitForTimeout(100);
      assert.equal(await stop(page), 1, `${size}: it is back`);
      const seen = await page.evaluate(() => {
        const r = document.querySelector('[aria-label="Stop the run"]').getBoundingClientRect();
        return !!document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)?.closest('[aria-label="Stop the run"]');
      });
      assert.ok(seen);
      await page.context().close();
    }
  }
});

run("on its side with the keyboard up there is no room: then no answer is offered either", async () => {
  for (const size of ["667x375", "390x420"]) {
    const page = await phone(size, perm("script"));
    await page.locator("textarea.zl-ta").tap();
    await page.evaluate(() => window.keyboard(true));
    await page.waitForTimeout(300);
    const s = await page.evaluate(() => {
      const hit = (el, x, y) => y < visualViewport.height && el.contains(document.elementFromPoint(x, y));
      const text = document.querySelector(".zl-ask-cmd-text");
      const t = text.getBoundingClientRect();
      const offered = [...document.querySelectorAll(".zl-ask-btn.is-primary, .zl-ask-btn.is-always")].some((b) => {
        const r = b.getBoundingClientRect();
        for (let y = r.top + 1; y < r.bottom; y += 2) if (hit(b, r.left + r.width / 2, y)) return true;
        return false;
      });
      return { offered, command: hit(text, t.left + 4, t.top + 10) };
    });
    assert.ok(s.command || !s.offered, `${size}: ${JSON.stringify(s)}`);
    await page.context().close();
  }
});
