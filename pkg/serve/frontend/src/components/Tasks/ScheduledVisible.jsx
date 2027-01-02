import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { ChevronDown, ChevronRight, MoreHorizontal, Pause, Play, Trash2, Repeat, Clock3, AlertTriangle } from "lucide-preact";
import { useStore } from "../../hooks/useStore.js";
import { addToast } from "../../data/notifications.js";
import { ownersSlice } from "../../data/owners.js";
import { deleteTaskAt, keepSchedule, pauseSchedule, resumeSchedule, selectSessionDirectory, tasksSlice } from "../../data/tasks.js";
import { deletePath, errorText } from "../../data/tasks-model.js";
import { deviceZone, isRepeat, lateRun, schedRight, stateOf, whenShort } from "../../data/schedule-model.js";
import {
  costWords, creatorWords, daysWords, didNotRun, dueWords, neverFinished, nextWords, projectOf, recurrenceWords, runState, scheduledView,
  waitsForYou, watchFolded, watchList,
} from "../../data/scheduled-visible.js";
import { useNow } from "./Scheduled.jsx";
import { ActionMenu } from "../ActionMenu/ActionMenu.jsx";
import "./ScheduledVisible.css";

// Scheduled tasks always in sight (docs/serve.md, Scheduled tasks): the
// Scheduled section of Tasks, by project, and For you's "Running on its own".
// What decides lives in data/scheduled-visible.js.

function fail(title, error) {
  addToast({ title, detail: errorText(error), type: "error" });
}

// useDeleteAsk — the question Delete asks before deleting. It is about the task
// as it was read: another one, or a change to this one, withdraws it.
function useDeleteAsk(t) {
  const [asked, setAsked] = useState(null);
  const asking = !!asked && asked.id === t.id && asked.revision === t.revision;
  return [asking, (on) => setAsked(on ? { id: t.id, revision: t.revision } : null)];
}

// RowActions — Pause/Resume (a recurring task) and Delete on the row itself.
// Delete asks once, in place.
function RowActions({ t, phone, icons }) {
  const [confirm, setConfirm] = useDeleteAsk(t);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (!confirm) return undefined;
    const id = setTimeout(() => setConfirm(false), 3500);
    return () => clearTimeout(id);
  }, [confirm]);
  const paused = stateOf(t) === "paused";
  const stop = (e) => e.stopPropagation();
  const toggle = (e) => {
    stop(e);
    // Not `disabled`: that would drop the keyboard's focus off the row.
    if (busy) return;
    setBusy(true);
    (paused ? resumeSchedule(t) : pauseSchedule(t)).catch((err) => fail(paused ? "Could not resume" : "Could not pause", err)).finally(() => setBusy(false));
  };
  const del = (e) => {
    stop(e);
    if (busy) return;
    if (!confirm) { setConfirm(true); return; }
    setBusy(true);
    deleteTaskAt(deletePath(t), t.id).catch((err) => { fail("Could not delete", err); setBusy(false); });
  };
  return (
    <span class={`sv-acts${phone ? " is-phone" : ""}${icons ? " is-icons" : ""}${confirm ? " is-asking" : ""}`} onClick={stop}>
      {isRepeat(t) && (
        <button type="button" class="sv-act" aria-disabled={busy || undefined} onClick={toggle} aria-label={paused ? `Resume ${t.title}` : `Pause ${t.title}`} title={paused ? "Resume" : "Pause"}>
          {paused ? <Play size={14} aria-hidden="true" /> : <Pause size={14} aria-hidden="true" />}
          {!phone && !icons && <span class="sv-act-t">{paused ? "Resume" : "Pause"}</span>}
        </button>
      )}
      <button type="button" class={`sv-act is-del${confirm ? " is-confirm" : ""}`} aria-disabled={busy || undefined} onClick={del} aria-label={confirm ? `Confirm delete ${t.title}` : `Delete ${t.title}`}>
        <Trash2 size={14} aria-hidden="true" />
        {((!phone && !icons) || confirm) && <span class="sv-act-t">{confirm ? "Delete?" : "Delete"}</span>}
      </button>
    </span>
  );
}

// PhoneActions — the same two actions behind one ⋯, so a row keeps its width
// for what it does. Delete asks inside the menu, as a session's does.
function PhoneActions({ t }) {
  const [open, setOpen] = useState(false);
  const [asking, setAsking] = useDeleteAsk(t);
  useEffect(() => { if (!open) setAsking(false); }, [open]);
  const paused = stateOf(t) === "paused";
  const toggle = () => (paused ? resumeSchedule(t) : pauseSchedule(t)).catch((err) => fail(paused ? "Could not resume" : "Could not pause", err));
  const del = () => deleteTaskAt(deletePath(t), t.id).catch((err) => fail("Could not delete", err));
  const actions = [
    ...(isRepeat(t) ? [{ id: "pause", icon: paused ? Play : Pause, label: paused ? "Resume" : "Pause", onClick: toggle }] : []),
    asking
      ? { id: "delete", icon: Trash2, label: "Delete it for good", danger: true, onClick: del }
      : { id: "delete", icon: Trash2, label: "Delete…", danger: true, closeOnClick: false, onClick: () => setAsking(true) },
  ];
  return (
    <span class="sv-more-acts" onClick={(e) => e.stopPropagation()}>
      <ActionMenu
        actions={actions}
        open={open}
        onOpenChange={setOpen}
        icon={MoreHorizontal}
        label={`Actions for ${t.title}`}
        triggerClass="sv-more-btn"
        triggerSize={18}
        placement="auto"
        align="end"
        scrollContainerSelector=".tk-phone-body"
      />
    </span>
  );
}

// AgendaRow — a scheduled task in the shape of any other row of Tasks: what it
// does and when it fires next, then how often and where. The rest is in its
// detail. What needs the user says so in amber, in words.
export function AgendaRow({ t, phone, onSelect, selected, showProject = true, now, tz, details, sessions }) {
  const waits = waitsForYou(t);
  const missed = !waits && didNotRun(t);
  const going = waits || missed ? "" : runState(t, sessions);
  const past = !missed && neverFinished(t, sessions);
  const paused = stateOf(t) === "paused";
  const I = waits || missed ? AlertTriangle : paused ? Pause : isRepeat(t) ? Repeat : Clock3;
  // A late run's own time comes with its detail; until then the words say it.
  const late = waits && (lateRun(details?.[t.id]) || !isRepeat(t)) ? schedRight({ ...t, schedule_state: "late" }, now, tz, lateRun(details?.[t.id])) : "";
  const due = waits ? late || (paused ? "Paused" : "") : !isRepeat(t) && (missed || past || going) ? whenShort(t.when.at, now, tz) : dueWords(t, now, tz);
  const attn = waits ? "Waiting for you" : !missed ? "" : isRepeat(t) ? "Last run not sent" : "Didn't run";
  const meta = [
    attn && <span class="sv-attn">{attn}</span>,
    going && <span class="sv-going">{going === "running" ? "Running" : "Waiting to start"}</span>,
    !(phone && attn) && daysWords(t, tz) && <span class="sv-days">{daysWords(t, tz)}</span>,
    showProject && <span class="sv-where">{projectOf(t)}</span>,
  ].filter(Boolean);
  const when = due && <span class={`sv-due${phone ? "" : " tk-data"}${paused ? " is-paused" : ""}`}>{due}</span>;
  return (
    <div
      class={`tk-row sv-row${phone ? " is-phone" : ""}${selected ? " is-selected" : ""}${paused && !attn ? " is-paused" : ""}`}
      data-task={t.id}
      role="option"
      aria-selected={!!selected}
      tabIndex={-1}
      onClick={() => onSelect?.(t.id)}
    >
      <div class="tk-row-line">
        <span class={`sch-glyph${phone ? " is-big" : ""}${attn ? " is-attn" : going ? " is-going" : paused ? " is-paused" : ""}`} aria-hidden="true"><I size={phone ? 16 : 14} strokeWidth={2} /></span>
        <span class="tk-row-main">
          <span class="tk-row-title">{t.title}</span>
          {phone && <Line items={[(attn || going) && meta[0], when, ...meta.slice(attn || going ? 1 : 0)].filter(Boolean)} />}
        </span>
        {!phone && meta.length > 0 && <Line items={meta} />}
        {!phone && when}
        {phone ? <PhoneActions t={t} /> : <RowActions t={t} icons />}
      </div>
    </div>
  );
}

function Line({ items }) {
  return <span class="tk-row-meta">{items.map((m, i) => <>{i > 0 && <span class="tk-sep">·</span>}{m}</>)}</span>;
}

function useCtx() {
  const owners = useStore((st) => ownersSlice(st).list);
  const details = useStore((st) => tasksSlice(st).details);
  const sessions = useStore(selectSessionDirectory);
  const now = useNow();
  const tz = deviceZone();
  return { owners, now, tz, details, sessions };
}

let watchChosen = null;
export function __resetScheduledFoldForTests() { watchChosen = null; }

// useScheduledView — each visit to Tasks starts short, so the user's own
// tasks are on screen as it opens.
export function useScheduledView(list, phone) {
  const [all, setAll] = useState(false);
  const sessions = useStore(selectSessionDirectory);
  const seen = useRef(new Map());
  for (const t of list) if (stateOf(t) !== "paused") seen.current.set(t.id, t);
  const view = useMemo(() => scheduledView(list, { all, limit: phone ? 4 : 6, seen: seen.current, sessions }), [list, all, phone, sessions]);
  return { view, all, setAll };
}

// ScheduledSection — Scheduled on top of Tasks. It never folds away
// (decisions/programar-tareas, 20/10: what runs on its own must be seen
// without looking for it): short, it shows what needs the user and what fires
// next, and "Show all" lays out every task by project.
export function ScheduledSection({ view, all, setAll, phone, onSelect, selected, single }) {
  const ctx = useCtx();
  const root = useRef(null);
  if (!view.total) return null;
  const row = (t, showProject) => <AgendaRow key={t.id} t={t} phone={phone} onSelect={onSelect} selected={selected === t.id} showProject={showProject && !single} {...ctx} />;
  const foldable = view.hidden > 0;
  // Closing a long list from its end leaves the reader at the section, not
  // wherever the page happens to land.
  const toggleAll = () => {
    setAll(!all);
    if (all) requestAnimationFrame(() => root.current?.scrollIntoView({ block: "nearest" }));
  };
  return (
    <div class={`tk-list sch-list sv-list${phone ? " is-phone" : ""}`} role="listbox" aria-label="Scheduled" ref={root}>
      <section class="tk-sec" aria-label="Scheduled">
        <div class="tk-group">
          <span class="tk-group-t">Scheduled</span>
          <span class="tk-group-n tk-data">{view.total}</span>
          {view.waiting > 0 && <span class="sch-group-wait">{view.waiting} waiting for you</span>}
        </div>
        {!all && view.short.map((t) => row(t, true))}
        {all && view.groups.map((g) => (
          <div class="sv-proj" role="group" aria-label={g.name} key={g.key}>
            {!single && <div class="sv-proj-t">{g.name}<span class="tk-data">{g.rows.length}</span></div>}
            {g.rows.map((t) => row(t, false))}
          </div>
        ))}
        {all && view.past.length > 0 && (
          <div class="sv-proj" role="group" aria-label="Never finished">
            <div class="sv-proj-t is-past">Never finished<span class="tk-data">{view.past.length}</span></div>
            {view.past.map((t) => row(t, true))}
          </div>
        )}
        {foldable && (
          <button type="button" class={`tk-add sv-all${phone ? " is-phone" : ""}`} aria-expanded={all} onClick={toggleAll}>
            <ChevronDown size={14} class={all ? "is-open" : ""} aria-hidden="true" />
            {all ? "Show less" : (
              <span class="sv-all-t">
                <span>Show {view.hidden} more</span>
                {view.hiddenPaused > 0 && <span class="sv-all-p"><span class="tk-sep">·</span><span>{view.hiddenPaused} paused</span></span>}
              </span>
            )}
          </button>
        )}
      </section>
    </div>
  );
}

// RecurringWatch — For you's "Running on its own": a recurring task an agent
// set, that has run three times or more, asks once whether to keep it.
export function RecurringWatch({ phone }) {
  const list = useStore((st) => {
    const t = tasksSlice(st);
    return t.loaded || (t.list && t.list.length > 0) ? t.list : (t.recurringWatch || []);
  });
  const ctx = useCtx();
  const [chosen, setChosen] = useState(watchChosen);
  const rows = watchList(list);
  if (!rows.length) return null;
  const folded = watchFolded(chosen, rows.length);
  const setFolded = (f) => { watchChosen = f; setChosen(f); };
  const foldable = rows.length > 2;
  return (
    <section class="fy-sec sv-watch">
      {foldable ? (
        <button type="button" class="fy-sec-head fy-sec-fold" aria-expanded={!folded} onClick={() => setFolded(!folded)}>
          <span class="fy-sec-t">Running on its own · {rows.length}</span>
          {folded && <span class="fy-sum">{rows.map((t) => t.title).join(" · ")}</span>}
          <ChevronRight size={14} class={`fy-fold-chev${folded ? "" : " is-open"}`} aria-hidden="true" />
        </button>
      ) : (
        <div class="fy-sec-head"><span class="fy-sec-t">Running on its own</span></div>
      )}
      {!folded && <p class="sv-watch-why">Each ran 3 times or more on its own. Keep the ones you want; pause or delete the rest.</p>}
      {!folded && rows.map((t) => (
        <div class={`sv-card${phone ? " is-phone" : ""}`} key={t.id}>
          <div class="sv-card-t"><Repeat size={15} aria-hidden="true" />{t.title}</div>
          <div class="sv-card-b">
            {recurrenceWords(t, ctx.tz)} since {new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", timeZone: ctx.tz }).format(t.run_stats.first_at)}
            {" · "}{t.run_stats.ran} runs{Number.isFinite(t.run_stats.cost_usd) ? ` · ${costWords(t)}` : ""}
          </div>
          <div class="sv-card-b">{projectOf(t)} · {creatorWords(t, ctx.owners)} · next {nextWords(t, ctx.now, ctx.tz)}</div>
          <div class="sv-card-acts">
            <button type="button" class="sv-btn" onClick={() => keepSchedule(t).catch((err) => fail("Could not keep it", err))}>Keep running</button>
            <RowActions t={t} phone={phone} />
          </div>
        </div>
      ))}
    </section>
  );
}
