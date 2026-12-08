import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { SETTINGS_PAGES } from "./settings-rows.js";

// How Providers is reached. Source facts: a DOM test would need the whole
// sheet and both shells mounted to say what a grep says exactly.
const read = (p) => readFileSync(new URL(p, import.meta.url), "utf8");
const sheet = read("./GlobalSettings.jsx");
const desktop = read("../../layout/DesktopShell/DesktopShell.jsx");
const mobile = read("../../layout/mobile/MobileConversationScreen/MobileConversationScreen.jsx");
const screen = read("../../layout/DesktopShell/SettingsScreen.jsx");

describe("Settings → Providers", () => {
  test("it is the first group of the root: sign-ins inline, models by role beside them", () => {
    expect(SETTINGS_PAGES["providers-models"]).toBe("Providers & Models");
    expect(sheet).toMatch(/"providers-models": \(\s*<>\s*<Section label="Sign-ins">\s*<ProvidersPage/);
    expect(sheet).toMatch(/<Section label="Models by role">/);
    // Its root row says in amber when a provider needs the owner, and the
    // notice that leads the root offers Fix.
    expect(sheet).toMatch(/attention=\{id === "providers-models" && providerStatus\.attentionCount > 0\}/);
    expect(sheet).toMatch(/<AttentionNotice notice=\{notice\} onFix=\{fix\} \/>/);
  });

  test("both hosts open it on request, focused on a provider", () => {
    for (const host of [desktop, mobile]) {
      expect(host).toMatch(/subscribeProviderSettings\(/);
      expect(host).toMatch(/openSettingsView\(request\)/);
    }
    // Settings is a place: the focus request rides the store to the screen.
    expect(screen).toMatch(/initialPage=\{focus \? "providers-models" : "root"\}/);
    expect(screen).toMatch(/providerFocus=\{focus\}/);
    expect(mobile).toMatch(/initialPage=\{providerFocus \? "providers-models" : "root"\}/);
    expect(mobile).toMatch(/providerFocus=\{providerFocus\}/);
  });

  test("on the phone the place opens under the drawer as it closes", () => {
    const block = mobile.slice(mobile.indexOf("subscribeProviderSettings("), mobile.indexOf("subscribeProviderSettings(") + 400);
    expect(block).toMatch(/openSettingsView\(request\);\s*if \(store\.get\(\)\.drawerOpen\) closeDrawer\(\);/);
  });

  test("the badge refreshes on load, on foreground and on the roster tick", () => {
    const app = read("../../app.jsx");
    expect(app.match(/loadProviderStatus\(\)/g).length).toBeGreaterThanOrEqual(2);
    const actions = read("../../data/session-actions.js");
    const tick = actions.slice(actions.indexOf("const poll = cadence("), actions.indexOf("export function stopPolling"));
    expect(tick).toMatch(/loadProviderStatus\(\)/);
  });
});
