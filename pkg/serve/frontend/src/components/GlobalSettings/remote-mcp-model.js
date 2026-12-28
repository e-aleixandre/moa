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
    webhooks: Array.isArray(p.webhooks) ? p.webhooks : [],
    watches: Array.isArray(p.watches) ? p.watches : [],
    activity: Array.isArray(p.activity) ? p.activity.slice(0, ACTIVITY_MAX) : [],
  };
}

// What the rows of Connected apps and Alerts to apps say on their right.
// A failed read wins over what an earlier one said: that may no longer be so.
function notReady({ state, failed }) {
  if (failed) return { value: "Unavailable", tone: "muted" };
  if (!state) return { value: null, tone: "muted" };
  return state.configured ? null : { value: "Not set up", tone: "muted" };
}

export function appsReading(remote) {
  const none = notReady(remote);
  if (none) return none;
  if (!remote.state.enabled) return { value: "Off", tone: "muted" };
  const n = remote.state.clients.length;
  if (n === 0) return { value: "No apps yet", tone: "muted" };
  return { value: n === 1 ? "1 app" : `${n} apps`, tone: "ok" };
}

export function alertsReading(remote) {
  const none = notReady(remote);
  if (none) return none;
  // Nothing is sent while remote control is off, whatever the last one did.
  if (!remote.state.enabled) return { value: "Off", tone: "muted" };
  const hooks = remote.state.webhooks;
  const failing = hooks.filter((h) => h.last_error).length;
  if (failing > 0) return { value: `${failing} failing`, tone: "bad" };
  if (hooks.length === 0) return { value: "None", tone: "muted" };
  // Green once something has arrived: one never used has proved nothing.
  return {
    value: hooks.length === 1 ? "1 webhook" : `${hooks.length} webhooks`,
    tone: hooks.some((h) => h.last_at) ? "ok" : "muted",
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

const EVENT_LABELS = {
  "session.done": "Session finished",
  "session.failed": "Session failed",
  "session.needs_input": "Session needs you",
  "for_you.waiting": "Something waits for you",
  "for_you.news": "New news",
  "task.done": "Task done",
  "task.comment": "Task comment",
};

export function eventLabel(id) {
  return EVENT_LABELS[id] || String(id || "");
}

export function watchTitle(watch) {
  return (watch?.events || []).map(eventLabel).join(", ");
}

export function watchScope(watch) {
  if (watch?.session_id) return `Session ${String(watch.session_id).slice(0, 8)}`;
  if (watch?.owner_id) return `Owner ${String(watch.owner_id).slice(0, 8)}`;
  if (watch?.task_id) return `Task #${watch.task_id}`;
  return "";
}

// The last delivery (or, without one, the watch's own state) in words, with the
// tone of its dot: green only when the receiver took it.
export function watchStatusLine(watch, now = Date.now()) {
  const w = watch || {};
  const age = relAge(w.last_fired_at, now);
  const why = w.last_error ? `: ${w.last_error}` : "";
  if (w.state === "paused") return { text: "Paused: Remote control is off or the app is disconnected", tone: "warn" };
  if (w.state === "expired") return { text: "Expired", tone: "muted" };
  if (w.last_status === "sending") return { text: "Sending…", tone: "muted" };
  if (w.last_status === "delivered") return { text: `Sent ${age}`.trim(), tone: "ok" };
  if (w.last_status === "failed") return { text: `Failed ${age}${why}`.replace(/\s+:/, ":"), tone: "bad" };
  if (w.last_status === "dropped") return { text: `Not sent ${age}${why}`.replace(/\s+:/, ":"), tone: "warn" };
  if (w.state === "fired") return { text: `Fired ${age}`.trim(), tone: "muted" };
  return { text: "Waiting", tone: "muted" };
}

// A row's subline: meta is what the thing is, status how its last delivery
// went; text is both.
function subline(parts, status) {
  const meta = parts.filter(Boolean).join(" · ");
  return { text: [meta, status.text].filter(Boolean).join(" · "), meta, status: status.text, tone: status.tone };
}

export function watchLine(watch, now = Date.now()) {
  return subline([
    watchScope(watch),
    watch?.client ? `by ${watch.client}` : "",
    watch?.webhook ? `→ ${watch.webhook}` : "",
    watch?.once ? "Once" : "",
    watch?.note || "",
  ], watchStatusLine(watch, now));
}

export function webhookLine(hook, now = Date.now()) {
  const h = hook || {};
  let last = { text: "Never sent", tone: "muted" };
  if (h.last_at) {
    const age = relAge(h.last_at, now);
    if (h.last_error) last = { text: `Failed ${age}: ${h.last_error}`, tone: "bad" };
    else last = { text: h.last_code ? `Last sent ${age} · ${h.last_code}` : `Last sent ${age}`, tone: "ok" };
  }
  return subline([h.host, h.signed ? "Signed" : "", (h.header_names || []).join(", ")], last);
}

// Half a header would be dropped without a word: the form asks for the rest.
export function headerIncomplete(name, value) {
  return !!String(name || "").trim() !== !!String(value || "").trim();
}

// One optional extra header: sent only when both halves are filled.
export function webhookHeaders(name, value) {
  const n = String(name || "").trim();
  const v = String(value || "").trim();
  return n && v ? { [n]: v } : undefined;
}

export function deleteWebhookPrompt(hook, watches = 0) {
  if (!watches) return `Delete ${hook?.name}?`;
  return `Delete ${hook?.name} and its ${watches} ${watches === 1 ? "watch" : "watches"}?`;
}

// The ids of the watches that send to this webhook, the ones that go with it.
export function watchesOf(state, hook) {
  return (state?.watches || []).filter((w) => w.webhook_id === hook.id).map((w) => w.id);
}
