import { useEffect, useState } from "preact/hooks";
import { AccountName } from "../AccountName/AccountName.jsx";
import "./UsagePanel.css";
import { Copy } from "lucide-preact";
import {
  usageForSession,
  usageLevel,
  fmtReset,
  fmtResetFull,
  fmtCost,
  money,
} from "../../data/util/usage-pills.js";
import { copyToClipboard } from "../../data/util/format.js";
import { loadUsage } from "../../data/session-actions.js";

// UsagePanel — level 2 of the redesigned telemetry (TELEMETRY-SETTINGS-REDESIGN
// spec §2). It is the read-only accounting the StatusStrip no longer keeps on
// the line: session cost, detailed context, and the plan windows (5h / weekly /
// extra). It is pure presentation — the container mounts it inside the
// density-appropriate chassis (popover on desktop/pane, Sheet on mobile) and
// feeds it the same `session` + global `usage` the strip gets.
//
// NO per-run token row here: the ↑/↓ tally is a live per-RUN heartbeat (it
// resets every run), not conversation accounting, so showing it in a panel
// titled like a conversation total was misleading (it read identical to the
// status line). It stays on the status line only. A true conversation-wide
// token total would need the backend to accumulate real input/output/cache per
// run; deferred until that exists.
//
// House rule: every row hides itself when its datum is missing rather than
// showing an invented/off value. Nothing here is fabricated — the absolute
// context tokens (e.g. "78k of 125k") are only shown if the model actually
// carries them; today it carries only the percent, so the Context row degrades
// to "62%".
//
// The meters (▓▓▓░) are a mini CSS progress element colored by usageLevel — the
// single color authority shared with the strip's promoted chips.
function Meter({ pct, level }) {
  return (
    <span class={`usage-panel-meter usage-${level}`} aria-hidden="true">
      <span class="usage-panel-meter-fill" style={{ width: `${Math.min(100, Math.max(0, pct))}%` }} />
    </span>
  );
}

// planReset renders the reset copy for a meter ("resets in 2h 10m"); OpenAI
// adds the local date/time of the reset.
function planReset(m) {
  const left = m.source === "openai" || m.source === "xai" ? fmtResetFull(m.resetsAt) : fmtReset(m.resetsAt);
  return left ? `resets in ${left}` : "";
}

export function UsagePanel({ session, usage, ctxPercent, costUSD }) {
  const u = usageForSession(session, usage);
  const provider = session?.provider;
  const gemini = provider === "antigravity";
  const [reading, setReading] = useState(false);
  useEffect(() => {
    if (!gemini) return undefined;
    let live = true;
    setReading(true);
    loadUsage({ refresh: provider }).finally(() => { if (live) setReading(false); });
    return () => { live = false; };
  }, [gemini, provider]);

  const hasCost = typeof costUSD === "number" && costUSD > 0;
  const hasCtx = typeof ctxPercent === "number" && ctxPercent >= 0;

  const extra = u.extra;
  const extraMoney = (v) =>
    money(v, { decimal_places: extra.decimalPlaces, currency: extra.currency });

  return (
    <div class="usage-panel">
      <div class="usage-panel-head">Usage</div>

      {(hasCost || hasCtx) && (
        <div class="usage-panel-group">
          {hasCost && (
            <div class="usage-panel-row">
              <span class="usage-panel-key">Session</span>
              <span class="usage-panel-val">{fmtCost(costUSD)}</span>
            </div>
          )}
          {hasCtx && (
            <div class="usage-panel-row">
              <span class="usage-panel-key">Context</span>
              <span class="usage-panel-val">{ctxPercent}%</span>
            </div>
          )}
        </div>
      )}
      {session?.id && (
        <div class="usage-panel-group">
          <button type="button" class="usage-panel-row usage-panel-idrow" onClick={() => copyToClipboard(session.id)} aria-label="Copy session ID">
            <span class="usage-panel-key">Session ID</span>
            <span class="usage-panel-val usage-panel-id">{session.id}</span>
            <Copy size={14} />
          </button>
        </div>
      )}

      {(!!(u.fiveHour || u.week || (u.moreQuotas || []).length || extra || (u.moneyBuckets || []).length) || reading) && (
        <div class="usage-panel-group">
          {reading && !u.fiveHour && !u.week && (
            <div class="usage-panel-row" role="status">
              <span class="usage-panel-key">Plan · Gemini</span>
              <span class="usage-panel-note">reading…</span>
            </div>
          )}
          {u.account && (
            <div class="usage-panel-row">
              <span class="usage-panel-key">Account</span>
              <span class="usage-panel-val usage-panel-acct"><AccountName account={u.account} /></span>
            </div>
          )}
          {u.fiveHour && (
            <div class="usage-panel-row usage-panel-meter-row">
              <span class="usage-panel-key">Plan · {u.fiveHour.label || "5h"}</span>
              <Meter pct={u.fiveHour.pct} level={usageLevel(u.fiveHour.pct)} />
              <span class="usage-panel-val">{u.fiveHour.pct}%</span>
              {planReset(u.fiveHour) && <span class="usage-panel-note">{planReset(u.fiveHour)}</span>}
            </div>
          )}
          {u.week && (
            <div class="usage-panel-row usage-panel-meter-row">
              <span class="usage-panel-key">Plan · {u.week.label || "week"}</span>
              <Meter pct={u.week.pct} level={usageLevel(u.week.pct)} />
              <span class="usage-panel-val">{u.week.pct}%</span>
              {planReset(u.week) && <span class="usage-panel-note">{planReset(u.week)}</span>}
            </div>
          )}
          {(u.moreQuotas || []).map((q) => (
            <div class="usage-panel-row usage-panel-meter-row" key={q.id}>
              <span class="usage-panel-key">{q.label}</span>
              <Meter pct={q.pct} level={usageLevel(q.pct)} />
              <span class="usage-panel-val">{q.pct}%</span>
              {planReset(q) && <span class="usage-panel-note">{planReset(q)}</span>}
            </div>
          ))}
          {extra && (
            <div class="usage-panel-row">
              <span class="usage-panel-key">Extra</span>
              <span class="usage-panel-val">
                {extraMoney(extra.used)}
                {extra.limit != null && ` of ${extraMoney(extra.limit)}`}
              </span>
              <span class="usage-panel-note">pay-as-you-go</span>
            </div>
          )}
          {(u.moneyBuckets || []).filter((b) => b.id !== "payg").map((b) => (
            <div class="usage-panel-row" key={b.id}>
              <span class="usage-panel-key">{b.label || b.id}</span>
              <span class="usage-panel-val">{b.remaining_minor != null ? money(b.remaining_minor, { decimal_places: b.decimals, currency: b.currency }) : "—"}</span>
            </div>
          ))}
        </div>
      )}

      {(u.tier || u.stale) && <div class="usage-panel-group"><div class="usage-panel-row">{u.tier && <><span class="usage-panel-key">Plan</span><span class="usage-panel-val">{u.tier}</span></>}{u.stale && <span class="usage-panel-note">stale</span>}</div></div>}
      {u.providerStatus && u.providerStatus.reason === "signed_out" && (
        <div class="usage-panel-group">
          <div class="usage-panel-row"><span class="usage-panel-note is-wrap">Sign in to Antigravity on the server (agy acp --login) to see the quota.</span></div>
        </div>
      )}
      {u.providerStatus && u.providerStatus.reason === "not_installed" && (
        <div class="usage-panel-group">
          <div class="usage-panel-row"><span class="usage-panel-note is-wrap">Antigravity CLI (agy) is not installed on the server.</span></div>
        </div>
      )}
      {u.providerStatus && u.providerStatus.reason === "temporarily_unavailable" && gemini && (
        <div class="usage-panel-group">
          <div class="usage-panel-row"><span class="usage-panel-note is-wrap">Gemini quota is temporarily unavailable.</span></div>
        </div>
      )}
      {u.providerStatus && u.providerStatus.reason === "plan_unsupported" && (
        <div class="usage-panel-group">
          <div class="usage-panel-row"><span class="usage-panel-note">Consumer plan quota is unavailable for an xAI API key.</span></div>
        </div>
      )}
    </div>
  );
}
