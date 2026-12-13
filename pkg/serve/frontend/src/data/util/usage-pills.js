// usage-pills — pure selectors + formatters for the StatusStrip's plan-usage
// telemetry. This is the DUAL-source logic ported from the old
// TaskBar, kept UI-free so it can be unit-tested in isolation.
//
// The two providers report plan usage from different places:
//   • Anthropic (provider empty or 'anthropic'): the 5h/weekly windows and the
//     extra-usage spend come from the GLOBAL /api/usage snapshot (shared across
//     sessions), which also carries reset timestamps.
//   • OpenAI/Codex (provider 'openai'): there is NO usage endpoint, so the
//     5h/weekly meters come from the process-local provider snapshot assembled
//     from response headers — percent plus reset time when the server knows it.
//
// usageForSession collapses both into ONE shape the StatusStrip renders without
// caring which provider it came from:
//
//   {
//     fiveHour: { pct:number, resetsAt:string|null, source:'anthropic'|'openai' } | null,
//     week:     { pct:number, resetsAt:string|null, source:'anthropic'|'openai' } | null,
//     extra:    { enabled:bool, used:number, limit:number|null,
//                 currency:string, decimalPlaces:number } | null,
//     onOverage: bool,
//   }
//
// Guards: a null / unavailable global snapshot yields null anthropic meters (we
// never fake a window). Missing/negative rl* percents yield null openai meters.
// `extra` is null unless the Anthropic snapshot reports extra usage as enabled.

/** usageLevel buckets a percent into a severity class name suffix:
 *  ≥80 → 'high', ≥50 → 'med', otherwise 'low'. */
export function usageLevel(pct) {
  return pct >= 80 ? "high" : pct >= 50 ? "med" : "low";
}

// resetMs parses a reset timestamp. Go's zero time (0001-01-01T00:00:00Z) is
// what legacy windows carry for "unknown"; it is not a reset, so it yields null.
export function resetMs(iso) {
  if (!iso) return null;
  const t = new Date(iso).getTime();
  return Number.isFinite(t) && t > Date.UTC(2000, 0, 1) ? t : null;
}

const validReset = (iso) => (resetMs(iso) == null ? null : iso);

/** fmtResetAt renders the local wall-clock time of a reset, as short as it can
 *  be unambiguous: "2:05 PM" today, "Tue 2:05 PM" within a week, "14 Dec 2:05 PM"
 *  beyond. Unknown/invalid → ''. */
export function fmtResetAt(iso, now = Date.now()) {
  const t = resetMs(iso);
  if (t == null) return "";
  const d = new Date(t);
  const time = { hour: "numeric", minute: "2-digit" };
  if (d.toDateString() === new Date(now).toDateString()) return d.toLocaleTimeString(undefined, time);
  const day = t - now < 6 * 86400000 ? { weekday: "short" } : { day: "numeric", month: "short" };
  return d.toLocaleString(undefined, { ...day, ...time }).replace(",", "");
}

/** fmtResetFull is the countdown plus the local time: "2d 3h · Tue 2:05 PM". */
export function fmtResetFull(iso) {
  const left = fmtReset(iso);
  if (!left) return "";
  const at = fmtResetAt(iso);
  return at && left !== "now" ? `${left} · ${at}` : left;
}

/** fmtReset renders the time until an ISO reset timestamp as a compact
 *  "2d 3h" / "4h 5m" / "30m" / "now". A missing/invalid iso → ''. */
export function fmtReset(iso) {
  const t = resetMs(iso);
  if (t == null) return "";
  const ms = t - Date.now();
  if (!(ms > 0)) return "now";
  const m = Math.floor(ms / 60000);
  const h = Math.floor(m / 60);
  const d = Math.floor(h / 24);
  if (d > 0) return `${d}d ${h % 24}h`;
  if (h > 0) return `${h}h ${m % 60}m`;
  return `${m}m`;
}

function currencySymbol(cur) {
  switch ((cur || "").toUpperCase()) {
    case "":
    case "USD":
      return "$";
    case "EUR":
      return "€";
    case "GBP":
      return "£";
    default:
      return cur + " ";
  }
}

/** money formats a value the endpoint reports in MINOR currency units (e.g.
 *  cents) into a display string, scaling by decimal_places (default 2) and
 *  prefixing the currency symbol (USD $ / EUR € / GBP £, else "CODE "). */
export function money(minor, extra) {
  const dp = extra && Number.isInteger(extra.decimal_places) ? extra.decimal_places : 2;
  const major = (minor ?? 0) / Math.pow(10, dp);
  return `${currencySymbol(extra && extra.currency)}${major.toFixed(2)}`;
}

/** fmtCost mirrors the TUI cost segment: a sub-cent spend shows 4 decimals so a
 *  fraction of a cent stays visible, otherwise 2. */
export function fmtCost(usd) {
  const v = usd ?? 0;
  return v < 0.01 ? `$${v.toFixed(4)}` : `$${v.toFixed(2)}`;
}

/** usageForSession — see file header for the returned contract. Pure: reads
 *  only `session` (per-session fields) and `globalUsage` (the /api/usage
 *  snapshot, or null before the first poll). */
export function usageForSession(session, globalUsage) {
  const s = session || {};
  const isOpenAI = s.provider === "openai";
  const isAnthropic = !s.provider || s.provider === "anthropic";
  // v2 is provider-qualified; accepting the old flat contract keeps saved
  // frontend bundles and server upgrades compatible.
  const u = globalUsage && globalUsage.available
    ? ((globalUsage.providers && globalUsage.providers[s.provider || "anthropic"]) || (!globalUsage.providers && isAnthropic && globalUsage))
    : null;
  const providerStatus = globalUsage && globalUsage.provider_status && globalUsage.provider_status[s.provider || "anthropic"];

  let fiveHour = null;
  let week = null;
  let extra = null;
  let moreQuotas = null;

  if (isAnthropic && u) {
    if (u.five_hour && Number.isFinite(u.five_hour.utilization)) {
      fiveHour = {
        pct: Math.round(u.five_hour.utilization),
        resetsAt: u.five_hour.resets_at || null,
        source: "anthropic",
      };
    }
    if (u.seven_day && Number.isFinite(u.seven_day.utilization)) {
      week = {
        pct: Math.round(u.seven_day.utilization),
        resetsAt: u.seven_day.resets_at || null,
        source: "anthropic",
      };
    }
    if (u.extra_usage && u.extra_usage.is_enabled) {
      const e = u.extra_usage;
      extra = {
        enabled: true,
        used: e.used_credits ?? 0,
        limit: e.monthly_limit != null ? e.monthly_limit : null,
        currency: e.currency || "USD",
        decimalPlaces: Number.isInteger(e.decimal_places) ? e.decimal_places : 2,
      };
    }
  }

  // Generic consumer plan snapshots (xAI today, future providers tomorrow).
  // No hardcoded provider fields: the API owns labels, periods and money ids.
  if (!isAnthropic && !isOpenAI && u) {
    const qs = Array.isArray(u.quotas) ? u.quotas : [];
    if (qs[0] && Number.isFinite(qs[0].utilization)) fiveHour = { pct: Math.round(qs[0].utilization), resetsAt: qs[0].period_end || null, label: qs[0].label || null, source: s.provider, stale: !!u.stale };
    if (qs[1] && Number.isFinite(qs[1].utilization)) week = { pct: Math.round(qs[1].utilization), resetsAt: qs[1].period_end || null, label: qs[1].label || null, source: s.provider, stale: !!u.stale };
    // Further meters (Gemini's Claude and GPT group) read the same way.
    moreQuotas = qs.slice(2).filter((q) => Number.isFinite(q.utilization))
      .map((q) => ({ id: q.id, pct: Math.round(q.utilization), resetsAt: q.period_end || null, label: q.label || q.id }));
    const payg = (u.money || []).find((b) => b.id === "payg");
    if (payg) extra = { enabled: true, used: payg.used_minor ?? 0, limit: payg.limit_minor ?? null, currency: payg.currency || "USD", decimalPlaces: Number.isInteger(payg.decimals) ? payg.decimals : 2 };
  }

  if (isOpenAI) {
    if (u?.five_hour && Number.isFinite(u.five_hour.utilization)) {
      fiveHour = { pct: Math.round(u.five_hour.utilization), resetsAt: validReset(u.five_hour.resets_at), source: "openai" };
    } else if (typeof s.rlFiveHourPct === "number" && s.rlFiveHourPct >= 0) {
      // Kept as a compatibility fallback while an older server is upgraded.
      fiveHour = { pct: Math.round(s.rlFiveHourPct), resetsAt: null, source: "openai" };
    }
    if (u?.seven_day && Number.isFinite(u.seven_day.utilization)) {
      week = { pct: Math.round(u.seven_day.utilization), resetsAt: validReset(u.seven_day.resets_at), source: "openai" };
    } else if (typeof s.rlSevenDayPct === "number" && s.rlSevenDayPct >= 0) {
      // Kept as a compatibility fallback while an older server is upgraded.
      week = { pct: Math.round(s.rlSevenDayPct), resetsAt: null, source: "openai" };
    }
  }

  const result = { fiveHour, week, extra, onOverage: !!s.onOverage };
  if (moreQuotas?.length) result.moreQuotas = moreQuotas;
  // The readings are those of the account being spent; name it when it is not
  // the first (the usual case needs no label).
  if (isAnthropic && u && providerStatus?.account > 1) {
    result.account = { position: providerStatus.account, generation: providerStatus.account_id || "" };
  }
  if (u && (Array.isArray(u.money) || u.plan || u.stale)) {
    result.moneyBuckets = Array.isArray(u.money) ? u.money : [];
    result.tier = u.plan && u.plan.tier;
    result.stale = !!u.stale;
  }
  if (providerStatus) result.providerStatus = providerStatus;
  return result;
}
