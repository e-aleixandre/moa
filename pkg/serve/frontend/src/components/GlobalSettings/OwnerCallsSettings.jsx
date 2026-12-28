import { useState } from "preact/hooks";
import { ChevronRight } from "lucide-preact";
import { Field } from "../../primitives/Field/Field.jsx";
import { useStore } from "../../hooks/useStore.js";
import { OwnerAvatarFor } from "../Owners/OwnerAvatar.jsx";
import { ownerState } from "../../data/owners-model.js";
import {
  PAUSE_OPTIONS, QUESTION_CALL_DEFAULT, QUESTION_CALL_MAX, QUESTION_CALL_MIN, RING_DEFAULT, RING_MAX, RING_MIN,
  deviceTimeZone, hoursBlock, ownerCallsRow, pauseUntil, pausedLabel, pausedNow, questionCallMinutesValue, ringSecondsValue,
} from "../../data/owner-calls.js";
import "./OwnerCallsSettings.css";

/* Calls from owners — what is global: when you can be called. Each owner's
   own level (Never / Ask first / Ring) is chosen on its page, so here it is a
   read-only list whose rows open that page. Every control reports ONE change
   to saveCalls, which writes them in turn from the confirmed block; when a
   write ends the control shows what the server holds. A control waits,
   disabled, while its own write is pending: a change made then would be
   compared with a block about to be replaced. No daily cap: hours and
   a pause are the only limits. */

function Hours({ calls, saveCalls, loaded }) {
  const saved = calls.hours || null;
  const [between, setBetween] = useState(!!saved);
  const [from, setFrom] = useState(saved?.from || "08:00");
  const [until, setUntil] = useState(saved?.until || "22:00");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(0);
  const tz = saved?.tz || deviceTimeZone();
  const send = (hours) => {
    setBusy((n) => n + 1);
    return saveCalls({ hours }).then((r) => {
      // Show what the server holds, whether the write worked or not.
      const held = r.calls?.hours || null;
      setBetween(!!held);
      if (held) { setFrom(held.from); setUntil(held.until); }
    }).finally(() => setBusy((n) => n - 1));
  };
  const commit = (nextFrom, nextUntil) => {
    const r = hoursBlock({ from: nextFrom, until: nextUntil });
    if (r.error) { setError(r.error); return; }
    setError("");
    send(r.hours);
  };
  return (
    <>
      <span class="zl-set-k is-page">Allowed hours</span>
      <div class="oc-seg" role="radiogroup" aria-label="Allowed hours">
        <button type="button" role="radio" aria-checked={!between} class={`oc-opt${!between ? " is-on" : ""}`} disabled={!loaded || busy > 0}
          onClick={() => { if (busy) return; setBetween(false); setError(""); if (saved) send(null); }}>
          Any time
        </button>
        <button type="button" role="radio" aria-checked={between} class={`oc-opt${between ? " is-on" : ""}`} disabled={!loaded || busy > 0}
          onClick={() => { if (busy) return; setBetween(true); commit(from, until); }}>
          From – Until
        </button>
      </div>
      {between && (
        <div class="oc-hours">
          <label class="oc-time">
            <span>From</span>
            <Field variant="box" type="time" value={from} aria-label="Calls allowed from" disabled={busy > 0}
              onInput={(e) => { setFrom(e.currentTarget.value); commit(e.currentTarget.value, until); }} />
          </label>
          <label class="oc-time">
            <span>Until</span>
            <Field variant="box" type="time" value={until} aria-label="Calls allowed until" disabled={busy > 0}
              onInput={(e) => { setUntil(e.currentTarget.value); commit(from, e.currentTarget.value); }} />
          </label>
          <span class="oc-tz zl-data">{tz}</span>
        </div>
      )}
      {error && <p class="oc-fail" role="alert">{error}</p>}
    </>
  );
}

function Pause({ calls, saveCalls, loaded }) {
  const paused = pausedNow(calls);
  return (
    <>
      <span class="zl-set-k is-page">Pause calls</span>
      {paused ? (
        <div class="oc-paused">
          <span class="oc-paused-t">{pausedLabel(calls)}</span>
          <button type="button" class="oc-btn" onClick={() => saveCalls({ paused_until: "" })}>Resume</button>
        </div>
      ) : (
        <div class="oc-pause" role="group" aria-label="Pause calls">
          {PAUSE_OPTIONS.map((o) => (
            <button key={o.id} type="button" class="oc-btn" disabled={!loaded}
              onClick={() => saveCalls({ paused_until: pauseUntil(o.id) })}>
              {o.label}
            </button>
          ))}
        </div>
      )}
    </>
  );
}

// NumberRow — a number with its unit at the end of a settings row, saved when
// the field is left or on Enter.
function NumberRow({ label, hint, unit, name, min, max, draft, setDraft, commit, disabled, error }) {
  return (
    <label class="zl-set-row oc-num">
      <span class="zl-set-l">
        {label}
        <em>{hint}</em>
        {error && <span class="oc-fail" role="alert">{error}</span>}
      </span>
      <span class="oc-ring">
        <Field variant="box" class="oc-ring-f" type="number" inputmode="numeric" min={min} max={max} value={draft} disabled={disabled}
          aria-label={name}
          onInput={(e) => setDraft(e.currentTarget.value)} onBlur={commit}
          onKeyDown={(e) => { if (e.key === "Enter") commit(); }} />
        <span class="oc-unit">{unit}</span>
      </span>
    </label>
  );
}

function RingFor({ calls, saveCalls, loaded }) {
  const saved = calls.ring_seconds || RING_DEFAULT;
  const [draft, setDraft] = useState(String(saved));
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const commit = () => {
    if (busy) return;
    const r = ringSecondsValue(draft);
    if (r.error) { setError(r.error); return; }
    setError("");
    if (r.seconds !== saved) {
      setBusy(true);
      saveCalls({ ring_seconds: r.seconds })
        .then((res) => setDraft(String(res.calls?.ring_seconds || RING_DEFAULT)))
        .finally(() => setBusy(false));
    }
  };
  return (
    <NumberRow label="Ring for" hint="How long your phone rings." unit="seconds" name="Ring for, in seconds"
      min={RING_MIN} max={RING_MAX} draft={draft} setDraft={setDraft} commit={commit} disabled={!loaded || busy} error={error} />
  );
}

// QuestionCallAfter — how long an owner's question that needs your tap waits
// unanswered before the owner calls you about it. Same write discipline as
// Ring for.
function QuestionCallAfter({ calls, saveCalls, loaded }) {
  const saved = calls.question_call_minutes || QUESTION_CALL_DEFAULT;
  const [draft, setDraft] = useState(String(saved));
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const commit = () => {
    if (busy) return;
    const r = questionCallMinutesValue(draft);
    if (r.error) { setError(r.error); return; }
    setError("");
    if (r.minutes !== saved) {
      setBusy(true);
      saveCalls({ question_call_minutes: r.minutes })
        .then((res) => setDraft(String(res.calls?.question_call_minutes || QUESTION_CALL_DEFAULT)))
        .finally(() => setBusy(false));
    }
  };
  return (
    <NumberRow label="Unanswered questions" hint="It calls about one that needs your tap after this long, or sooner if urgent." unit="minutes"
      name="Call about an unanswered question after, in minutes"
      min={QUESTION_CALL_MIN} max={QUESTION_CALL_MAX} draft={draft} setDraft={setDraft} commit={commit} disabled={!loaded || busy} error={error} />
  );
}

export function OwnerCallsSettings({ state, onEditOwner }) {
  const { status, loaded, saveCalls } = state;
  const owners = useStore((s) => s.owners.list);
  const calls = status?.calls || {};
  return (
    <>
      {loaded && status && (
        <>
          <Hours calls={calls} saveCalls={saveCalls} loaded />
          <Pause calls={calls} saveCalls={saveCalls} loaded />
        </>
      )}
      <span class="zl-set-k is-page">Who can call you</span>
      {owners.length === 0 ? (
        <p class="zl-set-empty">No owners yet.</p>
      ) : (
        <ul class="oc-owners zl-set-card">
          {owners.map((o) => {
            const row = ownerCallsRow(o);
            return (
              <li key={o.id} class="oc-owner">
                <button type="button" class="oc-owner-row" onClick={() => onEditOwner?.(o)}>
                  <OwnerAvatarFor owner={o} state={ownerState(o)} size={24} />
                  <span class="oc-owner-n">{row.name}</span>
                  <span class={`oc-owner-l is-${row.level}`}>{row.label}</span>
                  <ChevronRight size={16} aria-hidden="true" />
                </button>
              </li>
            );
          })}
        </ul>
      )}
      {loaded && status && (
        <>
          <span class="zl-set-k is-page">How they call</span>
          <div class="zl-set-card">
            <RingFor calls={calls} saveCalls={saveCalls} loaded />
            <QuestionCallAfter calls={calls} saveCalls={saveCalls} loaded />
          </div>
        </>
      )}
    </>
  );
}
