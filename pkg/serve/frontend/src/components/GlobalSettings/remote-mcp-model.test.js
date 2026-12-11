import { describe, expect, test } from "bun:test";
import {
  ACTIVITY_MAX, DEFAULT_TOKEN_NAME, activityLine, activitySummary, activityWhen, kindLabel,
  deleteWebhookPrompt, eventLabel, watchLine, watchScope, watchStatusLine, watchTitle, webhookHeaders, webhookLine,
  lastUsedLine, normalize, sortClients, tokenName, withEnabled,
} from "./remote-mcp-model.js";

const NOW = Date.parse("2026-09-10T12:00:00Z");
const ago = (ms) => new Date(NOW - ms).toISOString();

describe("normalize", () => {
  test("null and partial payloads get every list", () => {
    expect(normalize(null)).toEqual({ configured: false, enabled: false, url: "", clients: [], webhooks: [], watches: [], activity: [] });
    expect(normalize({ configured: true, clients: null }).clients).toEqual([]);
  });
  test("activity is capped", () => {
    const activity = Array.from({ length: 30 }, (_, i) => ({ tool: String(i) }));
    expect(normalize({ activity }).activity).toHaveLength(ACTIVITY_MAX);
  });
});

describe("clients", () => {
  test("kind labels", () => {
    expect(kindLabel("oauth")).toBe("OAuth");
    expect(kindLabel("bearer")).toBe("Token");
  });
  test("last used", () => {
    expect(lastUsedLine({ last_used_at: null }, NOW)).toBe("Never used");
    expect(lastUsedLine({ last_used_at: ago(5 * 60000) }, NOW)).toBe("Last used 5m ago");
    expect(lastUsedLine({ last_used_at: ago(1000) }, NOW)).toBe("Last used just now");
  });
  test("sorted by last use, never-used by creation, without mutating", () => {
    const list = [
      { id: "a", created_at: ago(9000), last_used_at: null },
      { id: "b", created_at: ago(99999), last_used_at: ago(60000) },
      { id: "c", created_at: ago(5000), last_used_at: null },
      { id: "d", created_at: ago(99999), last_used_at: ago(1000) },
    ];
    expect(sortClients(list).map((c) => c.id)).toEqual(["d", "b", "c", "a"]);
    expect(list[0].id).toBe("a");
  });
});

describe("token name", () => {
  test("blank falls back", () => {
    expect(tokenName("  ")).toBe(DEFAULT_TOKEN_NAME);
    expect(tokenName(" CI ")).toBe("CI");
  });
});

describe("activity", () => {
  test("line skips empty parts", () => {
    expect(activityLine({ client: "Grok", tool: "session_act", action: "send", target: "Fix bug" })).toBe("Grok · session_act send · Fix bug");
    expect(activityLine({ client: "Grok", tool: "list", action: "", target: "" })).toBe("Grok · list");
  });
  test("when and summary", () => {
    expect(activityWhen({ at: ago(3 * 3600000) }, NOW)).toBe("3h ago");
    expect(activitySummary([1])).toBe("Recent activity · 1 call");
    expect(activitySummary([1, 2])).toBe("Recent activity · 2 calls");
  });
});

test("withEnabled", () => {
  expect(withEnabled({ enabled: true, url: "x" }, false)).toEqual({ enabled: false, url: "x" });
});

describe("webhooks and watches", () => {
  test("normalize keeps the lists, defaults them", () => {
    expect(normalize({ webhooks: [{ id: "a" }], watches: [{ id: "b" }] })).toMatchObject({ webhooks: [{ id: "a" }], watches: [{ id: "b" }] });
    expect(normalize({ webhooks: null }).watches).toEqual([]);
  });
  test("event labels and title", () => {
    expect(eventLabel("session.done")).toBe("Session finished");
    expect(eventLabel("x.y")).toBe("x.y");
    expect(watchTitle({ events: ["session.done", "task.comment"] })).toBe("Session finished, Task comment");
    expect(watchTitle({})).toBe("");
  });
  test("scope", () => {
    expect(watchScope({ session_id: "abcdef123456" })).toBe("Session abcdef12");
    expect(watchScope({ owner_id: "abcdef123456" })).toBe("Owner abcdef12");
    expect(watchScope({ task_id: 7 })).toBe("Task #7");
    expect(watchScope({})).toBe("");
  });
  test("watch status", () => {
    const at = ago(5 * 60000);
    expect(watchStatusLine({ state: "active" }, NOW)).toEqual({ text: "Waiting", failed: false });
    expect(watchStatusLine({ state: "active", last_status: "delivered", last_fired_at: at }, NOW).text).toBe("Sent 5m ago");
    expect(watchStatusLine({ state: "active", last_status: "failed", last_fired_at: at, last_error: "HTTP 500" }, NOW)).toEqual({ text: "Failed 5m ago: HTTP 500", failed: true });
    expect(watchStatusLine({ state: "active", last_status: "dropped", last_fired_at: at, last_error: "queue full" }, NOW)).toEqual({ text: "Not sent 5m ago: queue full", failed: false });
    expect(watchStatusLine({ state: "active", last_status: "sending" }, NOW).text).toBe("Sending…");
    expect(watchStatusLine({ state: "fired", last_fired_at: at }, NOW).text).toBe("Fired 5m ago");
    expect(watchStatusLine({ state: "expired" }, NOW).text).toBe("Expired");
    expect(watchStatusLine({ state: "paused" }, NOW).text).toBe("Paused: Remote control is off or the app is disconnected");
  });
  test("watch line joins the parts", () => {
    const w = { session_id: "abcdef123456", client: "Grok", webhook: "Routine", once: true, note: "deploy", state: "active" };
    expect(watchLine(w, NOW).text).toBe("Session abcdef12 · by Grok · → Routine · Once · deploy · Waiting");
  });
  test("webhook line", () => {
    const base = { host: "hooks.example.com", signed: true, header_names: ["Authorization"] };
    expect(webhookLine({ ...base, last_at: null }, NOW)).toMatchObject({ text: "hooks.example.com · Signed · Authorization · Never sent", failed: false });
    expect(webhookLine({ host: "h.io", last_at: ago(5 * 60000), last_code: 200 }, NOW).text).toBe("h.io · Last sent 5m ago · 200");
    expect(webhookLine({ host: "h.io", last_at: ago(5 * 60000), last_error: "timeout" }, NOW)).toEqual({ text: "h.io · Failed 5m ago: timeout", meta: "h.io", status: "Failed 5m ago: timeout", failed: true });
  });
  test("headers", () => {
    expect(webhookHeaders("Authorization", "Bearer x")).toEqual({ Authorization: "Bearer x" });
    expect(webhookHeaders("Authorization", "")).toBeUndefined();
    expect(webhookHeaders("", "v")).toBeUndefined();
  });
  test("delete prompt", () => {
    expect(deleteWebhookPrompt({ name: "A", watches: 0 })).toBe("Delete A?");
    expect(deleteWebhookPrompt({ name: "A", watches: 1 })).toBe("Delete A and its 1 watch?");
    expect(deleteWebhookPrompt({ name: "A", watches: 3 })).toBe("Delete A and its 3 watches?");
  });
});
