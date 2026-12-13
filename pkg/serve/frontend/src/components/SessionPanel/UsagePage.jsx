import { AccountName } from "../AccountName/AccountName.jsx";
import { useEffect, useState } from "preact/hooks";
import {
  usageForSession,
  fmtReset,
  fmtResetFull,
  fmtCost,
  money,
} from "../../data/util/usage-pills.js";
import { copyToClipboard, fmtTokens } from "../../data/util/format.js";
import { cacheAdvice, cacheMissCause, cacheUsage } from "../../data/cache-usage.js";
import { configureSession, loadUsage } from "../../data/session-actions.js";
import { keepAliveLine } from "./keepalive-line.js";
import { addToast } from "../../data/notifications.js";

// UsagePage — the dossier's Usage page. Markup is the catalogue's
// (catalog/zones-lab.jsx `UsagePage`, classes `.zl-page` / `.zl-kv*`),
// grafted onto the production readings and the house rule that a row prints
// a datum or it is absent. A `0` is not a reading.

// Meter's tone ladder is for meters where FULL IS BAD: context filling up, a
// plan window running out. `neutral` turns it off for the one meter where full
// is GOOD — the cache ratio, where 96% is the healthiest reading there is and
// would otherwise paint red. It also keeps a percentage threshold from
// re-entering through the colour: the cache's only alarm is the streak.
function Meter({ pct, neutral = false }) {
  const value = Math.min(100, Math.max(0, pct));
  const tone = neutral ? "" : value >= 90 ? "is-hot" : value >= 70 ? "is-warm" : "";
  return (
    <span class={`zl-meter ${tone}`} aria-hidden="true">
      <span class="zl-meter-fill" style={`width:${value}%`} />
    </span>
  );
}

function providerName(provider) {
  if (provider === "openai") return "OpenAI";
  if (provider === "xai") return "Grok (xAI)";
  if (!provider || provider === "anthropic") return "Anthropic";
  if (provider === "antigravity") return "Gemini";
  return provider;
}

const LIMIT_STEP = 5;
const pctToTokens = (pct, win) => Math.round((win * pct) / 100);
const tokensToPct = (tokens, win) => Math.round((tokens * 100) / win);

function ContextLimitRow({ session, disabled }) {
  const win = session?.contextWindow || 0;
  const compactAt = session?.compactAt || 0;
  const [dragPct, setDragPct] = useState(null);
  useEffect(() => setDragPct(null), [compactAt, win]);
  // Production sessions always carry compactAt (0 = auto). The catalogue
  // fixture has a window so the "126k of 200k" note can print, but no
  // threshold — hiding the slider then keeps that page pixel-faithful.
  if (!win) return null;
  if (session?.compactAt == null && session?.compactAtMin == null) return null;
  const minPct = Math.min(
    100 - LIMIT_STEP,
    Math.ceil(Math.ceil(((session?.compactAtMin || 0) * 100) / (win || 1)) / LIMIT_STEP) * LIMIT_STEP,
  );
  const settledPct = compactAt > 0 ? tokensToPct(compactAt, win) : 100;
  const pct = dragPct ?? settledPct;

  const commit = (next) => {
    setDragPct(next);
    const tokens = next >= 100 ? 0 : pctToTokens(next, win);
    if (tokens === compactAt) return;
    configureSession(session.id, { compactAt: tokens }).catch((e) => {
      setDragPct(null);
      addToast({
        title: "Could not set the context limit",
        detail: String(e.message || e),
        type: "error",
      });
    });
  };

  return (
    <div class="zl-kv-row is-limit">
      <span class="zl-kv-k">Compact at</span>
      <span class="zl-kv-v zl-data">
        {pct >= 100 ? "auto" : `${pct}%`}
        {pct < 100 && <span class="zl-kv-dim"> {fmtTokens(pctToTokens(pct, win))}</span>}
      </span>
      <input
        type="range"
        class="zl-limit"
        min={minPct}
        max={100}
        step={LIMIT_STEP}
        value={pct}
        disabled={disabled}
        style={{ "--fill": `${((pct - minPct) * 100) / (100 - minPct)}%` }}
        aria-label="Compact at"
        aria-valuetext={pct >= 100 ? "auto" : `${pct} percent`}
        onInput={(e) => setDragPct(Number(e.currentTarget.value))}
        onChange={(e) => commit(Number(e.currentTarget.value))}
      />
      <span class="zl-kv-note is-prose">
        {pct < 100
          ? `Summarizes and keeps going once the ring hits ${pct}%.`
          : "Summarizes only when the model's window is nearly full."}
      </span>
    </div>
  );
}

function contextNote(session, pct) {
  const win = Number(session?.contextWindow) || 0;
  if (!(win > 0) || !(pct >= 0)) return "";
  return `${fmtTokens(Math.round((win * pct) / 100))} of ${fmtTokens(win)}`;
}

// CacheRows — the prompt cache, in the accounting where the money is.
//
// Two rows, never one: the ratio is the verdict, the read/written split is the
// evidence behind it. A session that reads nothing shows `0%` next to
// `↓0 ↑15.6M`, and the second row is what makes the first one legible as a
// leak rather than as a low score.
//
// When there is no reading the row says so. `Available` false means no turn
// has reported input or cache tokens yet — printing 0% there would invent a
// diagnosis out of a session that has simply not spoken to a provider.
//
// The alert is the STREAK, and it prints as a sentence with a number in it:
// "12 turns without a cache read" says both that it is wrong and how long it
// has been wrong, which a lit dot cannot. The note under it instructs the next
// action instead of explaining prompt caching.
// CacheMissRows — what the misses cost, and why the latest one happened.
//
// The ratio says how much was read; this says what the turns that did not read
// paid for it. The total is the re-cache cost over a read, so it is money that
// a warm cache would have kept. A miss with no known cause says so: the line
// only names a cause the transcript demonstrates. An unpriced model has no
// cost, and the line leaves it out rather than print $0.
function CacheMissRows({ u }) {
  const last = u.lastMiss;
  const detail = last
    ? [cacheMissCause(last), `${fmtTokens(last.tokens)} re-cached`, last.costUSD > 0 ? fmtCost(last.costUSD) : ""]
        .filter(Boolean)
        .join(" · ")
    : "";
  return (
    <div class="zl-kv-row is-cache-misses">
      <span class="zl-kv-k">Cache misses</span>
      <span class="zl-kv-v zl-data">
        {u.misses}
        {u.missCostUSD > 0 && <span class="zl-kv-dim"> · {fmtCost(u.missCostUSD)}</span>}
      </span>
      {detail && <span class="zl-kv-note is-prose">Last: {detail}</span>}
    </div>
  );
}

function CacheRows({ session }) {
  const u = cacheUsage(session);

  if (!u.available) {
    return (
      <div class="zl-kv-row">
        <span class="zl-kv-k">Cache</span>
        <span class="zl-kv-v zl-data is-dim">no reading yet</span>
      </div>
    );
  }

  const pct = Math.round(u.ratio * 100);
  return (
    <>
      <div class={`zl-kv-row is-meter${u.alert ? " is-cache-alert" : ""}`}>
        <span class="zl-kv-k">Cache</span>
        <span class={`zl-kv-v zl-data${u.alert ? " is-warn" : ""}`}>{pct}%</span>
        <Meter pct={pct} neutral />
        {u.alert && (
          <span class="zl-kv-note is-prose is-warn">
            {u.streak} turns without a cache read
          </span>
        )}
      </div>
      <div class="zl-kv-row is-cache-tokens">
        <span class="zl-kv-k">Cache tokens</span>
        <span class="zl-kv-v zl-data">
          ↓{fmtTokens(u.read)} read
          <span class="zl-kv-dim"> · ↑{fmtTokens(u.written)} written</span>
        </span>
        {u.alert && <span class="zl-kv-note is-prose">{cacheAdvice(session)}</span>}
      </div>
      {u.misses > 0 && <CacheMissRows u={u} />}
    </>
  );
}

export function UsagePage({ session, usage, ctxPercent, costUSD }) {
  const u = usageForSession(session, usage);
  const busy = session?.state === "running" || session?.state === "permission";
  // Gemini's quota is read from agy only when asked: on opening this page.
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

  const refreshGemini = () => {
    if (!gemini || reading) return;
    setReading(true);
    loadUsage({ refresh: provider, force: true }).finally(() => setReading(false));
  };

  const hasCost = typeof costUSD === "number" && costUSD > 0;
  const keepAlive = keepAliveLine(session);
  const hasCtx = typeof ctxPercent === "number" && ctxPercent >= 0;
  const note = hasCtx ? contextNote(session, ctxPercent) : "";

  const up = Number(session?.runTokensUp) || 0;
  const down = Number(session?.runTokensDown) || 0;
  const hasTokens = up > 0 || down > 0;

  const extra = u.extra;
  const extraMoney = (v) => {
    const s = money(v, { decimal_places: extra.decimalPlaces, currency: extra.currency });
    return s.replace(/\.00$/, "");
  };
  const planReset = (m, kind) => {
    const custom = session?.planResetNotes?.[kind];
    if (custom) return custom;
    return m.resetsAt ? `resets in ${(m.source === "openai" || m.source === "xai" ? fmtResetFull : fmtReset)(m.resetsAt)}` : "";
  };

  const buckets = (u.moneyBuckets || []).filter((b) => b.id !== "payg");
  const moreQuotas = u.moreQuotas || [];
  const hasPlan = !!(u.fiveHour || u.week || moreQuotas.length || extra || buckets.length || u.tier || u.stale);

  return (
    <div class="zl-page">
      <div class="zl-group"><span>This session</span></div>
      <div class="zl-kv">
        {hasCost && (
          <div class="zl-kv-row">
            <span class="zl-kv-k">Spend</span>
            <span class="zl-kv-v zl-data">{fmtCost(costUSD)}</span>
          </div>
        )}
        {keepAlive && (
          <div class="zl-kv-row is-keepalive">
            <span class="zl-kv-k">Keep-alive</span>
            <span class="zl-kv-v zl-data">
              {keepAlive.value}
              <span class="zl-kv-dim"> · {keepAlive.detail}</span>
            </span>
            {keepAlive.note && <span class="zl-kv-note is-prose">{keepAlive.note}</span>}
          </div>
        )}
        {hasCtx && (
          <div class="zl-kv-row is-meter">
            <span class="zl-kv-k">Context</span>
            <span class="zl-kv-v zl-data">{ctxPercent}%</span>
            <Meter pct={ctxPercent} />
            {note && <span class="zl-kv-note zl-data">{note}</span>}
          </div>
        )}
        {hasTokens && (
          <div class="zl-kv-row">
            <span class="zl-kv-k">Tokens</span>
            <span class="zl-kv-v zl-data">{session.tokenLabel || `↑${fmtTokens(up)} ↓${fmtTokens(down)}`}</span>
            {session?.runTokenHint !== false && <span class="zl-kv-hint">this run</span>}
          </div>
        )}
        <ContextLimitRow session={session} disabled={busy} />
        {/* agy keeps its own context: moa has no prompt cache to read. */}
        {!gemini && <CacheRows session={session} />}
        {!!session?.id && (
          <button
            type="button"
            class="zl-kv-row is-btn"
            onClick={() => copyToClipboard(session.id)}
            aria-label="Copy session ID"
          >
            <span class="zl-kv-k">Session ID</span>
            <span class="zl-kv-v zl-data is-id">{session.id}</span>
            <span class="zl-kv-hint">copy</span>
          </button>
        )}
      </div>

      {(hasPlan || reading) && (
        <>
          <div class="zl-group">
            <span>Plan · {providerName(session?.provider)}</span>
            {reading && (u.fiveHour || u.week) && <span class="zl-group-n zl-data" role="status">updating…</span>}
            {gemini && !reading && (
              <button type="button" class="zl-group-btn" onClick={refreshGemini}>Refresh</button>
            )}
          </div>
          <div class="zl-kv">
            {reading && !u.fiveHour && !u.week && (
              <div class="zl-kv-row" role="status">
                <span class="zl-kv-k">Quota</span>
                <span class="zl-kv-v zl-data is-dim">reading…</span>
              </div>
            )}
            {u.account && (
              <div class="zl-kv-row">
                <span class="zl-kv-k">Account</span>
                <span class="zl-kv-v zl-data zl-kv-acct"><AccountName account={u.account} /></span>
              </div>
            )}
            {u.fiveHour && (
              <div class="zl-kv-row is-meter">
                <span class="zl-kv-k">{u.fiveHour.label || "5 hours"}</span>
                <span class="zl-kv-v zl-data">{u.fiveHour.pct}%</span>
                <Meter pct={u.fiveHour.pct} />
                {planReset(u.fiveHour, "fiveHour") && (
                  <span class="zl-kv-note zl-data">{planReset(u.fiveHour, "fiveHour")}</span>
                )}
              </div>
            )}
            {u.week && (
              <div class="zl-kv-row is-meter">
                <span class="zl-kv-k">{u.week.label || "Week"}</span>
                <span class="zl-kv-v zl-data">{u.week.pct}%</span>
                <Meter pct={u.week.pct} />
                {planReset(u.week, "week") && <span class="zl-kv-note zl-data">{planReset(u.week, "week")}</span>}
              </div>
            )}
            {moreQuotas.map((q) => (
              <div class="zl-kv-row is-meter" key={q.id}>
                <span class="zl-kv-k">{q.label}</span>
                <span class="zl-kv-v zl-data">{q.pct}%</span>
                <Meter pct={q.pct} />
                {q.resetsAt && <span class="zl-kv-note zl-data">resets in {fmtReset(q.resetsAt)}</span>}
              </div>
            ))}
            {extra && (
              <div class="zl-kv-row">
                <span class="zl-kv-k">Extra</span>
                <span class="zl-kv-v zl-data">
                  {extraMoney(extra.used)}
                  {extra.limit != null && (
                    <span class="zl-kv-dim"> of {extraMoney(extra.limit)}</span>
                  )}
                </span>
                <span class="zl-kv-hint">pay-as-you-go</span>
              </div>
            )}
            {buckets.map((b) => (
              <div class="zl-kv-row" key={b.id}>
                <span class="zl-kv-k">{b.label || b.id}</span>
                <span class="zl-kv-v zl-data">
                  {b.remaining_minor != null
                    ? money(b.remaining_minor, { decimal_places: b.decimals, currency: b.currency })
                    : "—"}
                </span>
              </div>
            ))}
            {u.tier && (
              <div class="zl-kv-row">
                <span class="zl-kv-k">Tier</span>
                <span class="zl-kv-v zl-data">{u.tier}</span>
                {u.stale && <span class="zl-kv-hint">stale</span>}
              </div>
            )}
            {!u.tier && u.stale && (
              <div class="zl-kv-row">
                <span class="zl-kv-k">Reading</span>
                <span class="zl-kv-v zl-data">stale</span>
              </div>
            )}
          </div>
        </>
      )}

      {u.providerStatus && u.providerStatus.reason === "signed_out" && (
        <p class="zl-page-sum">Sign in to Antigravity on the server (<code>agy acp --login</code>) to see the quota.</p>
      )}

      {u.providerStatus && u.providerStatus.reason === "not_installed" && (
        <p class="zl-page-sum">Antigravity CLI (<code>agy</code>) is not installed on the server.</p>
      )}

      {u.providerStatus && u.providerStatus.reason === "temporarily_unavailable" && gemini && (
        <p class="zl-page-sum">Gemini quota is temporarily unavailable.</p>
      )}

      {gemini && !hasPlan && !reading && (
        <div class="zl-page-acts">
          <button type="button" class="zl-btn" onClick={refreshGemini}>Refresh</button>
        </div>
      )}

      {u.providerStatus && u.providerStatus.reason === "plan_unsupported" && (
        <p class="zl-page-sum">
          Consumer plan quota is unavailable for an xAI API key.
        </p>
      )}
    </div>
  );
}
