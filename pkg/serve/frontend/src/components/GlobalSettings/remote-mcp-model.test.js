import { describe, expect, test } from "bun:test";
import {
  ACTIVITY_MAX, DEFAULT_TOKEN_NAME, activityLine, activitySummary, activityWhen, kindLabel,
  lastUsedLine, normalize, sortClients, tokenName, withEnabled,
} from "./remote-mcp-model.js";

const NOW = Date.parse("2026-09-10T12:00:00Z");
const ago = (ms) => new Date(NOW - ms).toISOString();

describe("normalize", () => {
  test("null and partial payloads get every list", () => {
    expect(normalize(null)).toEqual({ configured: false, enabled: false, url: "", clients: [], pending: [], activity: [] });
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
