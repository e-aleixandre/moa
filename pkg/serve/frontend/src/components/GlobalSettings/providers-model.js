// providers-model.js — what the Providers page says and offers for each row,
// from the server's status DTO alone. Pure, so the copy and the gating can be
// pinned without a DOM.
//
// The rows never draw an account, a key hint or a token: the DTO does not carry
// them, and nothing here reaches for anything beyond state/kind/source/actions.

import { attentionLabel } from "../../data/providers.js";
import { resetMs } from "../../data/util/usage-pills.js";

export const PROVIDER_ROWS = [
  { id: "anthropic", name: "Anthropic", flow: "paste_code_state" },
  { id: "openai", name: "OpenAI", flow: "paste_url" },
  { id: "xai", name: "Grok (xAI)", flow: "device" },
];

export function providerName(id) {
  return PROVIDER_ROWS.find((row) => row.id === id)?.name || id;
}

const KIND = { api_key: "API key", oauth: "Subscription" };

export function kindLabel(kind) {
  return KIND[kind] || "";
}

// planKey — the Anthropic API key stored next to a plan sign-in, or null. The
// plan comes first; the key takes over at a 5h or weekly limit.
export function planKey(row) {
  const key = row?.plan_api_key;
  return key && key.generation ? key : null;
}

// rowKind — the kind word of a row: a plan with a key beside it says both.
export function rowKind(row) {
  const kind = kindLabel(row?.kind);
  return kind && planKey(row) ? `${kind} + API key` : kind;
}

// planKeyNote — what the key beside the plan needs, or "" when nothing.
export function planKeyNote(row) {
  switch (planKey(row)?.state) {
    case "api_error":
      return "The API key failed on its last use. Replace it.";
    case "save_failed":
      return "The API key isn't used until the change is saved. Remove it again.";
    default:
      return "";
  }
}

// accountList — Anthropic's plan accounts in priority order (owner list only).
export function accountList(row) {
  return row?.id === "anthropic" && Array.isArray(row.accounts) ? row.accounts : [];
}

// accountBars — the 5h and weekly readings of one entry of the accounts-usage
// answer, or null when the account has none to show.
export function accountBars(entry) {
  const usage = entry?.usage;
  if (!usage) return null;
  const bar = (label, w) => (w && Number.isFinite(w.utilization) ? { label, pct: Math.round(w.utilization), resetsAt: resetMs(w.resets_at) == null ? null : w.resets_at } : null);
  const bars = [bar("5h", usage.five_hour), bar("Week", usage.seven_day)].filter(Boolean);
  return bars.length ? bars : null;
}

// OpenAI reports account windows; xAI reports the actual plan period, which
// can be weekly or monthly. Do not invent a window for a missing reading.
export function providerQuotaBars(provider, usage) {
  if (provider === "openai") return accountBars({ usage }) || [];
  if (provider !== "xai" || !Array.isArray(usage?.quotas)) return [];
  return usage.quotas.filter((q) => Number.isFinite(q?.utilization)).map((q) => {
    const period = q.label || q.period_kind || "Plan";
    return {
      id: q.id,
      label: period.charAt(0).toUpperCase() + period.slice(1),
      pct: Math.round(q.utilization),
      resetsAt: resetMs(q.period_end) == null ? null : q.period_end,
    };
  });
}

// accountUsageNote — why an account shows no bars.
export function accountUsageNote(entry) {
  switch (entry?.reason) {
    case "temporarily_unavailable":
      return "Usage unavailable for now";
    case "reconnect":
      return "";
    default:
      return "";
  }
}

// removeAccountWarning — what removing this account changes beyond the
// account, or "" when nothing: with the API key beside the plan, the last
// account's removal makes the key pay for everything.
export function removeAccountWarning(row) {
  return accountList(row).length === 1 && planKey(row) ? "From then on, everything is paid with the API key." : "";
}

function clock(date, locale) {
  return date.toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit" });
}

// limitedLabel — "Exhausted until 14:00"; another day names it ("Fri 14:00").
export function limitedLabel(until, now = new Date(), locale) {
  const date = new Date(Date.parse(until || ""));
  if (!Number.isFinite(date.getTime())) return "Exhausted";
  const sameDay = date.toDateString() === now.toDateString();
  const day = sameDay ? "" : `${date.toLocaleDateString(locale, { weekday: "short" })} `;
  return `Exhausted until ${day}${clock(date, locale)}`;
}

// accountReading — the state line of one account.
export function accountReading(account, now = new Date(), locale) {
  switch (account?.state) {
    case "available":
      return { text: "Available", tone: "ok" };
    case "limited":
      return { text: limitedLabel(account.limited_until, now, locale), tone: "warn" };
    case "reconnect":
      return { text: "Sign-in expired. Reconnect.", tone: "bad" };
    case "renew_on_use":
      return { text: "Renews automatically on next use", tone: "muted" };
    case "save_failed":
      return { text: "Could not save credentials.", tone: "bad" };
    default:
      return { text: "", tone: "muted" };
  }
}

// rowReading — the second line of a row: what state the credential is in and,
// when it needs something, what to do. `tone` drives colour only.
export function rowReading(row, canAdmin) {
  const name = providerName(row?.id);
  const owner = canAdmin !== false;
  if (!row) return { text: "", tone: "muted" };
  if (row.source === "env") {
    const rejected = row.state === "reconnect" || row.state === "key_rejected" || row.state === "missing";
    return rejected
      ? { text: "Managed by environment. Update the environment variable on the server.", tone: "warn" }
      : { text: "Managed by environment", tone: "muted" };
  }
  switch (row.state) {
    case "missing":
      return { text: "Not connected", tone: "muted" };
    case "saved":
      return { text: "Saved", tone: "muted" };
    case "ready":
      return { text: "Ready", tone: "ok" };
    case "renew_on_use":
      return { text: "Renews automatically on next use", tone: "muted" };
    case "reconnect":
      return owner
        ? { text: "Sign-in expired. Reconnect.", tone: "bad" }
        : { text: `Ask the owner to reconnect ${name}.`, tone: "bad" };
    case "key_rejected":
      return owner
        ? { text: "API key rejected. Replace it.", tone: "bad" }
        : { text: `Ask the owner to replace the ${name} API key.`, tone: "bad" };
    case "temporary":
      return { text: "The provider didn't answer. Send again.", tone: "warn" };
    case "save_failed":
      return owner
        ? { text: "Could not save credentials.", tone: "bad" }
        : { text: `Ask the owner to retry saving ${name} credentials.`, tone: "bad" };
    case "store_unavailable":
      return owner
        ? { text: "The credential file can't be read. Repair it on the server.", tone: "bad" }
        : { text: "Ask the owner to repair the credential file on the server.", tone: "bad" };
    default:
      return { text: "", tone: "muted" };
  }
}

// rowActions — the buttons a row offers. Only the owner list (GET
// /api/providers) carries `actions`; a device reading /status gets none, so a
// device row is words only. env and store_unavailable come with `[]` too.
export function rowActions(row, canAdmin) {
  const none = { signIn: null, addAccount: null, apiKey: null, retrySave: false, primary: null };
  if (!row || canAdmin === false || row.source === "env" || row.state === "store_unavailable") return none;
  const actions = Array.isArray(row.actions) ? row.actions : [];
  // With plan accounts listed, signing in again belongs to each account and a
  // new one is added next to them; the row has no single sign-in to redo.
  const chained = accountList(row).length > 0;
  const canSignIn = actions.includes("sign_in") && row.oauth_enabled !== false;
  const signIn = canSignIn && !chained
    ? (row.kind === "api_key" ? "Use subscription" : row.kind === "oauth" ? "Reconnect" : "Sign in")
    : null;
  const addAccount = canSignIn && chained ? "Add another account" : null;
  // Beside a plan sign-in the key is added, never swapped for the sign-in.
  const besidePlan = !!row.plan_api_key;
  const apiKey = actions.includes("api_key") && row.api_key_enabled !== false
    ? (row.kind === "api_key" || planKey(row) ? "Replace API key" : row.kind === "oauth" && !besidePlan ? "Use API key" : "Add API key")
    : null;
  const removeKey = !!apiKey && !!planKey(row);
  const retrySave = actions.includes("retry_save");
  // The primary is what the row's state needs: a rejected key wants a new key,
  // an expired sign-in wants a sign-in, a failed save wants a retry.
  const wanted = row.state === "key_rejected" ? ["apiKey", "signIn"] : ["retrySave", "signIn", "apiKey"];
  const have = { signIn, apiKey, retrySave };
  const primary = wanted.find((k) => have[k]) || null;
  return { signIn, addAccount, apiKey, removeKey, retrySave, primary };
}

export const REPLACE_NOTICE =
  "Applies to all sessions on the next request. Existing history and attachments may be sent using this account.";

// replaceNotice — the confirmation shown before a credential is replaced, or
// null when there is nothing to replace. `method` is what the user is about to
// use: "oauth" or "api_key". Switching between them changes who bills.
export function replaceNotice(row, method) {
  if (!row || row.state === "missing") return null;
  // A key saved beside a plan sign-in replaces nothing.
  if (method === "api_key" && row.plan_api_key) return null;
  const name = providerName(row.id);
  let billing = "";
  if (row.kind === "api_key" && method === "oauth") {
    billing = `${name} will bill your subscription instead of API billing.`;
  } else if (row.kind === "oauth" && method === "api_key") {
    billing = `${name} will use API billing instead of your subscription.`;
  }
  return { text: REPLACE_NOTICE, billing };
}

// providersValue — the Providers row's reading on the root page. The row is
// never disabled: Settings must reach Providers even when nothing could be
// read, which is exactly when it is needed.
export function providersValue(status) {
  if (!status?.loaded) return "—";
  if (status.attentionCount > 0) return attentionLabel(status.attentionCount);
  const connected = (status.providers || []).filter((row) => row.state !== "missing" && row.state !== "store_unavailable").length;
  return connected ? `${connected} connected` : "None connected";
}

// providersGroupValue — the Settings root's reading of Providers & Models:
// how many are connected and, in the same breath, how many need the owner.
export function providersGroupValue(status) {
  if (!status?.loaded) return "—";
  const connected = (status.providers || []).filter((row) => row.state !== "missing" && row.state !== "store_unavailable").length;
  const base = connected ? `${connected} connected` : "None connected";
  return status.attentionCount > 0 ? `${base} · ${status.attentionCount} to fix` : base;
}

// attentionNotice — the line Settings leads with when a provider needs the
// owner: which one and what to do, in words. Null when nothing does. The
// `focus` is the provider to land on, or "" when several need it.
const ATTENTION_STATES = new Set(["reconnect", "key_rejected", "save_failed", "store_unavailable"]);

export function attentionNotice(status) {
  if (!status?.loaded || !(status.attentionCount > 0)) return null;
  const rows = (status.providers || []).filter((row) => ATTENTION_STATES.has(row.state));
  if (rows.length !== 1) {
    return { title: attentionLabel(status.attentionCount), detail: "", focus: "" };
  }
  const [row] = rows;
  const name = providerName(row.id);
  const copy = {
    reconnect: [`${name} needs you to sign in again.`, `Chats on ${name} fail until you do.`],
    key_rejected: [`${name} rejected its API key.`, "Replace it to keep using it."],
    save_failed: [`${name} could not save its sign-in.`, "Try again."],
    store_unavailable: ["The credential file can't be read.", "Repair it on the server."],
  }[row.state];
  return { title: copy[0], detail: copy[1], focus: row.id };
}

// Copy for an attempt that ended on the server (xAI progress). The progress
// body carries a class, not the server's copy, so the page states it here in
// the same words the action endpoints use.
const ENDED = {
  denied: "Sign-in was not approved. Start again.",
  expired: "This sign-in has ended. Start again.",
  canceled: "This sign-in has ended. Start again.",
  superseded: "A newer sign-in replaced this one. Start again.",
  save_failed: "Could not save credentials. Start again.",
};

export function progressEndCopy(progress) {
  return ENDED[progress?.state] || "Something went wrong. Start again.";
}

export const TERMINAL_PROGRESS = new Set(["saved", "save_failed", "denied", "expired", "canceled", "superseded", "failed"]);

export const SAVED_COPY = "Saved. Return to your session and send again.";
export const TIMEOUT_COPY = "No answer yet. Check the status above before trying again.";

// flowErrorCopy — what a failed provider request says. The server's JSON
// error carries fixed copy (`userMessage`); anything else gets moa's own
// words, never the raw response body.
export function flowErrorCopy(error) {
  if (!error) return "";
  if (error.name === "TimeoutError") return TIMEOUT_COPY;
  if (typeof error.userMessage === "string" && error.userMessage) return error.userMessage;
  if (error.status === 401 || error.status === 403) return "Only the owner can change providers here.";
  if (!error.status) return "Couldn't reach moa. Try again.";
  return "Something went wrong. Try again.";
}

// errorIntent — what the page does after an error, from the server's action.
//   "paste_again": keep the attempt, clear the field
//   "reload":      re-read the list (stale generation, origin)
//   anything else: the attempt is over, back to the row
export function errorIntent(error) {
  if (error?.name === "TimeoutError") return "check_status";
  const action = error?.detail?.action || "";
  if (action === "paste_again") return "paste_again";
  if (action === "reload") return "reload";
  return "start_again";
}

// deadlineLabel — "Expires at 14:05" for the device code's deadline.
export function deadlineLabel(expiresAt, locale) {
  const ms = Date.parse(expiresAt || "");
  if (!Number.isFinite(ms)) return "";
  const time = new Date(ms).toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit" });
  return `Code expires at ${time}`;
}

export function flowCopy(id) {
  switch (id) {
    case "openai":
      return {
        open: "Open OpenAI",
        before: "Open OpenAI. After signing in, the localhost page won't load. Copy its full address from the address bar, come back here and paste it.",
        field: "Paste the full address",
        placeholder: "http://localhost:1455/auth/callback?code=…",
      };
    case "anthropic":
      return {
        open: "Open Anthropic",
        before: "Open Anthropic and approve access. Copy the code it shows, come back here and paste it.",
        field: "Paste the code#state value or the callback address",
        placeholder: "code#state",
      };
    default:
      return {
        open: "Get a code",
        before: "Get a code, then approve it on x.ai.",
        field: "",
        placeholder: "",
      };
  }
}

// antigravityQuotaView — projects the read-only Antigravity (Gemini) quota
// from the global /api/usage snapshot without requiring a Gemini session.
export function antigravityQuotaView(globalUsage) {
  const snap = globalUsage?.providers?.antigravity || null;
  const status = globalUsage?.provider_status?.antigravity || null;
  const quotas = Array.isArray(snap?.quotas) ? snap.quotas : [];
  const bars = quotas
    .filter((q) => q && Number.isFinite(q.utilization))
    .map((q) => {
      const label = q.label || (q.period_kind === "five_hour" ? "5h" : "Week");
      return {
        id: q.id || label,
        label,
        pct: Math.round(q.utilization),
        resetsAt: q.period_end || null,
      };
    });

  let state = "idle";
  if (bars.length > 0) {
    state = "ready";
  } else if (status?.reason === "signed_out") {
    state = "signed_out";
  } else if (status?.reason === "not_installed") {
    state = "not_installed";
  } else if (status?.reason === "temporarily_unavailable") {
    state = "unavailable";
  }
  return { state, bars, stale: !!snap?.stale };
}

// antigravityStatusLine — the state line for the read-only Antigravity row.
export function antigravityStatusLine(view, reading) {
  if (reading && view.bars.length === 0) {
    return { text: "Reading quota…", tone: "muted" };
  }
  switch (view.state) {
    case "ready":
      return {
        text: view.stale ? "Signed in via agy CLI · stale" : "Signed in via agy CLI",
        tone: view.stale ? "warn" : "ok",
      };
    case "signed_out":
      return { text: "Not signed in — run agy acp --login on the server", tone: "warn" };
    case "not_installed":
      return { text: "Antigravity CLI (agy) not installed on the server", tone: "muted" };
    case "unavailable":
      return { text: "Quota temporarily unavailable", tone: "warn" };
    default:
      return { text: "On-demand via agy CLI", tone: "muted" };
  }
}
