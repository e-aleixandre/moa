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
        import { PermissionPrompt } from "./src/components/index.js";
        import { VoiceCallScreen } from "./src/components/VoiceCall/VoiceCall.jsx";
        window.sent = [];
        window.fetch = async (url, init) => /permission/.test(url) && window.sent.push(JSON.parse(init?.body || "{}"))
          ? new Response('{"error":"The decision could not be saved"}', { status: 500 }) : Response.json(/for-you$/.test(url) ? { items: window.forYou || [], news: [] } : {});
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
        window.openCard = (pendingPerm) => render(h(PermissionPrompt, { session: { id: "s1", cwd: "/srv/bookings", permissionMode: "ask", pendingPerm } }), document.getElementById("root"));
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
  window.keyboard = (on, by = height) => { up = on; height = by; visualViewport.dispatchEvent(new Event("resize")); };
};

async function phone(size, session, { safe = false, text = 100 } = {}) {
  const [width, height] = size.split("x").map(Number);
  const context = await browser.newContext({ viewport: { width, height }, isMobile: true, hasTouch: true, colorScheme: "dark" });
  const page = await context.newPage();
  page.on("pageerror", (error) => assert.fail(error));
  await page.addInitScript(iosKeyboard, height < 600 ? 253 : 336);
  await page.goto(url);
  if (safe) await page.addStyleTag({ content: ":root { --shell-top: 47px !important; --shell-bottom: 34px !important; }" });
  if (text !== 100) await page.addStyleTag({ content: `html { -webkit-text-size-adjust: ${text}% !important; text-size-adjust: ${text}% !important; }` });
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate((s) => window.openPhone(s), session);
  await page.waitForTimeout(500); // past the pause before a press counts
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

// What can be seen and touched, in px of each element.
const sight = (page) => page.evaluate(() => {
  const px = (el) => {
    if (!el) return 0;
    const r = el.getBoundingClientRect();
    let n = 0;
    for (let y = Math.max(0, r.top); y < Math.min(r.bottom, visualViewport.height); y += 1) if (el.contains(document.elementFromPoint(r.left + 6, y))) n += 1;
    return n;
  };
  const card = document.querySelector(".mconv-blocking .zl-ask");
  return {
    fit: document.querySelector(".mconv").getAttribute("data-fit"),
    command: px(card.querySelector(".zl-ask-cmd-text")),
    answers: Math.max(...[...card.querySelectorAll(".zl-ask-acts .zl-ask-btn")].map(px)),
    title: px(card.querySelector(".zl-ask-t")) >= 14,
    review: px(card.querySelector(".zl-ask-review")) >= 24,
  };
});

// One row that says a permission waits, and nothing to answer it with.
async function waiting(page, name) {
  if (process.env.MOA_SHOTS) await page.screenshot({ path: join(process.env.MOA_SHOTS, `${name.replaceAll(" ", "-")}.png`) });
  const s = await sight(page);
  assert.ok(s.review && !s.answers, `${name}: ${JSON.stringify(s)}`);
}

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
  for (const size of ["320x568", "360x640", "390x664", "390x844"]) {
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
        const name = `${size} ${kind} keyboard ${field}`;
        if (size === "320x568") {
          await waiting(page, name);
          await page.context().close();
          continue;
        }
        await check(page, name, 1);
        const typed = await page.evaluate(() => {
          const r = document.activeElement.getBoundingClientRect();
          return document.activeElement.value === "Wait" && r.top > 0 && r.bottom <= visualViewport.height;
        });
        assert.ok(typed, "the field typed in is in sight");
        await page.waitForTimeout(300);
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
  for (const size of ["320x568", "390x664", "390x844"]) {
    for (const name of ["line", "script", "folded"]) {
      for (const keyboard of size === "390x844" ? [false, true] : [false]) {
        const base = name === "folded" ? PERMS.short : PERMS[name];
        const rule = { line: "Bash(rsync:*)", script: `Bash(${SCRIPT})`, folded: "Bash(a\nb)" }[name];
        const page = await phone(size, { pendingPerm: { id: "p1", ...base, allow_pattern: rule } });
        if (keyboard) {
          await page.locator("textarea.zl-ta").tap();
          await page.evaluate(() => window.keyboard(true));
          await page.waitForTimeout(700);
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

run("at any height, no answer without its command, and it is always seen that something waits", async () => {
  const cases = [];
  for (const width of [320, 360, 375, 390]) for (const untrustedMcp of [false, true]) for (const safe of [false, true]) {
    for (const keyboard of ["none", "ios", "android"]) cases.push({ width, untrustedMcp, safe, keyboard });
  }
  const sweep = async ({ width, untrustedMcp, safe, keyboard }) => {
    const page = await phone(`${width}x844`, { ...perm("script"), untrustedMcp }, { safe });
    if (keyboard !== "none") await page.locator("textarea.zl-ta").tap();
    const bad = [];
    for (let h = 620; h >= 150; h -= 10) {
      if (keyboard === "ios") await page.evaluate((by) => window.keyboard(true, by), 844 - h);
      else await page.setViewportSize({ width, height: h });
      await page.waitForTimeout(50);
      const s = await sight(page);
      if ((s.answers && s.command < 21) || !(s.title || s.review)) bad.push([h, s]);
    }
    assert.deepEqual(bad, [], JSON.stringify({ width, untrustedMcp, safe, keyboard }));
    await page.context().close();
  };
  while (cases.length) await Promise.all(cases.splice(0, 6).map(sweep));
});

run("a double tap on the row that waits answers nothing", async () => {
  const page = await phone("390x420", perm("script"));
  const spot = await middle(page.locator(".zl-ask-review"));
  await page.touchscreen.tap(...spot);
  await page.touchscreen.tap(...spot);
  await page.waitForTimeout(500);
  assert.equal(await sentBy(page), 0);
  await page.context().close();
});

run("the row that waits opens the permission, with a keyboard to put away and without", async () => {
  for (const [size, keyboard] of [["320x568", 253], ["390x420", 0], ["390x420", 200]]) {
    const page = await phone(size, perm("script"));
    await page.evaluate((p) => {
      window.forYou = [{ id: p.id, kind: "permission", session_id: "s1", tool: p.tool_name, args: p.args, blocking: true }];
    }, perm("script").pendingPerm);
    if (keyboard) {
      await page.locator("textarea.zl-ta").tap();
      await page.keyboard.type("Draft");
      await page.evaluate((by) => window.keyboard(true, by), keyboard);
      await page.waitForTimeout(700);
    }
    const name = `waiting ${size}${keyboard ? " keyboard" : ""}`;
    await waiting(page, name);
    const spot = await middle(page.getByRole("button", { name: /Run this command\? ?Review/ }));
    await page.touchscreen.tap(...spot);
    await page.evaluate(() => window.keyboard(false));
    await page.waitForTimeout(700);
    if (process.env.MOA_SHOTS) await page.screenshot({ path: join(process.env.MOA_SHOTS, `${name.replaceAll(" ", "-")}-open.png`) });
    const s = await page.evaluate(() => {
      const command = document.querySelector(".msheet .fy-cmd");
      const r = command.getBoundingClientRect();
      return { text: command.textContent, seen: command.contains(document.elementFromPoint(r.left + 14, r.top + 18)),
        typing: document.activeElement.localName === "textarea", sent: window.sent };
    });
    assert.deepEqual(s, { text: SCRIPT, seen: true, typing: false, sent: [] }, name);
    if (keyboard) assert.equal(await page.locator("textarea.zl-ta").inputValue(), "Draft");
    await page.evaluate(() => window.updatePhone({ pendingPerm: null, state: "running" }));
    await page.waitForTimeout(500);
    assert.equal(await page.locator(".msheet.is-open").count(), 0, `${name}: the sheet goes with the permission`);
    await page.context().close();
  }
});

// Whatever is on screen can be replaced under the finger.
const NEXT = { id: "perm_2", tool_name: "bash", args: { command: "rm -rf /srv/bookings" }, allow_pattern: "Bash(rm:*)" };
const middle = (locator) => locator.evaluate((el) => { const r = el.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; });
const sentBy = (page) => page.evaluate(() => window.sent.length);

run("a press meant for one permission never answers the next: Always, Allow, and Allow in For you", async () => {
  const show = {
    phone: (page, p) => page.evaluate((p) => window.updatePhone({ pendingPerm: p }), p),
    desktop: (page, p) => page.evaluate((p) => window.openCard(p), p),
    row: (page, p) => page.evaluate((p) => window.openRow(p), p),
  };
  for (const [where, next] of Object.entries(show)) {
    for (const button of where === "row" ? [".is-primary"] : [".is-always", ".is-primary"]) {
      for (const id of ["perm_1", "perm_2"]) { // a restarted server repeats its ids
        const why = `${where} ${button} ${id}`;
        const page = await phone("360x640", {});
        const first = { id: "perm_1", ...bash(SCRIPT) };
        const at = page.locator(`${where === "phone" ? ".mconv-blocking" : "#root"} ${button}`).first();
        await next(page, { ...NEXT, id });
        const there = await middle(at);
        await next(page, first);
        await page.waitForTimeout(600);
        // A tap that comes right after the change.
        const spot = await middle(at);
        await next(page, { ...NEXT, id });
        await page.waitForTimeout(50);
        await page.touchscreen.tap(...spot);
        await page.touchscreen.tap(...there);
        await page.waitForTimeout(50);
        assert.equal(await sentBy(page), 0, `${why}: right after`);
        // A press that began before it, however long it lasts.
        await next(page, first);
        await page.waitForTimeout(600);
        const cdp = await page.context().newCDPSession(page);
        const touch = (type, touchPoints) => cdp.send("Input.dispatchTouchEvent", { type, touchPoints });
        await touch("touchStart", [{ x: there[0], y: there[1] }]);
        await next(page, { ...NEXT, id });
        await page.waitForTimeout(450);
        await touch("touchEnd", []);
        await page.waitForTimeout(100);
        assert.equal(await sentBy(page), 0, `${why}: held`);
        // Its own press does answer it.
        await page.waitForTimeout(600);
        await page.touchscreen.tap(...there);
        await page.waitForTimeout(100);
        assert.equal(await sentBy(page), 1, `${why}: its own`);
        await page.context().close();
      }
    }
  }
});

run("Enter answers once, and held down it answers nothing else", async () => {
  for (const target of [".zl-ask", ".is-primary", ".is-always"]) {
    const page = await phone("390x844", {});
    const show = (p) => page.evaluate((p) => window.openCard(p), p);
    await show({ id: "perm_1", ...bash("ls") });
    await page.waitForTimeout(600);
    await page.locator(`#root ${target}`).focus();
    await page.keyboard.down("Enter");
    await page.waitForTimeout(50);
    assert.equal(await sentBy(page), 1, target);
    await show(NEXT);
    await page.waitForTimeout(600);
    await page.locator(`#root ${target}`).focus();
    for (let i = 0; i < 5; i += 1) await page.keyboard.down("Enter"); // repeats
    await page.waitForTimeout(50);
    assert.equal(await sentBy(page), 1, `${target}: held`);
    await page.keyboard.up("Enter");
    await page.keyboard.press("Enter");
    await page.waitForTimeout(50);
    assert.equal(await sentBy(page), 2, `${target}: pressed again`);
    await page.context().close();
  }
});

run("another request with the same id starts the card again", async () => {
  const page = await phone("390x844", { pendingPerm: { id: "perm_1", ...bash(SCRIPT) } });
  await page.locator(".zl-ask-acts button", { hasText: "feedback" }).tap();
  await page.locator(".perm-inline-field input").fill("Only the terrace");
  await page.evaluate((p) => window.updatePhone({ pendingPerm: p }), { ...NEXT, id: "perm_1" });
  await page.waitForTimeout(700);
  assert.equal(await page.locator(".perm-inline-field").count(), 0);
  await page.locator(".zl-ask .is-primary").tap();
  await page.waitForTimeout(50);
  assert.deepEqual((await page.evaluate(() => window.sent)).map((d) => d.feedback), [""]);
  await page.context().close();
});

run("with large text no button is cut short or runs over another", async () => {
  for (const size of ["320x568", "320x844", "390x844"]) {
    for (const text of [130, 200]) {
      for (const name of ["line", "script", "mcp"]) {
        const page = await phone(size, perm(name), { text });
        const why = `text ${text} ${size} ${name}`;
        if (process.env.MOA_SHOTS) await page.screenshot({ path: join(process.env.MOA_SHOTS, `${why.replaceAll(" ", "-")}.png`) });
        const s = await page.evaluate(() => {
          const shown = [...document.querySelectorAll(".mconv-blocking button, .mconv-blocking .zl-ask-t")].filter((el) => el.offsetParent);
          const words = (el) => { const range = document.createRange(); range.selectNodeContents(el); return range.getBoundingClientRect(); };
          const boxes = shown.map((el) => el.getBoundingClientRect());
          return {
            font: parseFloat(getComputedStyle(document.querySelector(".zl-ask-btn")).fontSize),
            cut: shown.filter((el) => el.matches(".zl-ask-btn:not(.is-always)")).filter((el) => {
              const [t, b] = [words(el), el.getBoundingClientRect()];
              return t.left < b.left || t.right > b.right + 0.5 || t.height > b.height || b.right > innerWidth;
            }).map((el) => el.textContent),
            over: boxes.some((a, i) => boxes.some((b, j) => j > i && a.left < b.right - 1 && b.left < a.right - 1 && a.top < b.bottom - 9 && b.top < a.bottom - 9)),
          };
        });
        assert.deepEqual([s.cut, s.over], [[], false], `${why}: ${JSON.stringify(s)}`);
        const seen = await sight(page);
        assert.ok(seen.title || seen.review, why);
        await page.context().close();
      }
    }
  }
});
