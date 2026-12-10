// Pure model for the Remote MCP section: how a client, its last use and the
// recent activity are said in words. Reads only what GET /api/remote-mcp sends.

import { clockMs } from "../../data/util/clock.js";
import { relAge } from "./devices-model.js";

export const POLL_MS = 3000;
export const ACTIVITY_MAX = 20;
export const DEFAULT_TOKEN_NAME = "Script";

export const CONFIG_HINT = 'Add "remote_mcp": {"enabled": true} to your global config and restart moa to connect remote agents.';

// normalize — a payload with every list present, so the view never guards.
export function normalize(payload) {
  const p = payload || {};
  return {
    configured: !!p.configured,
    enabled: !!p.enabled,
    url: p.url || "",
    clients: Array.isArray(p.clients) ? p.clients : [],
    pending: Array.isArray(p.pending) ? p.pending : [],
    activity: Array.isArray(p.activity) ? p.activity.slice(0, ACTIVITY_MAX) : [],
  };
}

export function kindLabel(kind) {
  return kind === "oauth" ? "OAuth" : "Token";
}

export function lastUsedLine(client, now = Date.now()) {
  if (!client?.last_used_at) return "Never used";
  const age = relAge(client.last_used_at, now);
  return age === "just now" ? "Last used just now" : `Last used ${age}`;
}

// Newest use first, never-used last (by creation, newest first).
export function sortClients(clients, now = Date.now()) {
  const seen = (c) => clockMs(c?.last_used_at) ?? 0;
  const made = (c) => clockMs(c?.created_at) ?? 0;
  return [...(clients || [])].sort((a, b) => (seen(b) - seen(a)) || (made(b) - made(a)));
}

export function tokenName(raw) {
  const name = String(raw || "").trim();
  return name || DEFAULT_TOKEN_NAME;
}

export function activityLine(entry) {
  const what = [entry?.tool, entry?.action].filter(Boolean).join(" ");
  return [entry?.client, what, entry?.target].filter(Boolean).join(" · ");
}

export function activityWhen(entry, now = Date.now()) {
  return relAge(entry?.at, now);
}

export function activitySummary(activity) {
  const n = (activity || []).length;
  return n === 1 ? "Recent activity · 1 call" : `Recent activity · ${n} calls`;
}

// Without a stored copy the section would have nothing to roll back to when a
// switch PATCH fails.
export function withEnabled(state, enabled) {
  return { ...state, enabled: !!enabled };
}
