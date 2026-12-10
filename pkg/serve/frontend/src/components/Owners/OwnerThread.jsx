import { useEffect, useState } from "preact/hooks";
import { ChevronRight, Lock, Play, Square } from "lucide-preact";
import { useStore } from "../../hooks/useStore.js";
import { ownersSlice } from "../../data/owners.js";
import { closeSessionPanel } from "../../data/session-panel.js";
import { openSession } from "../../data/tile-actions.js";
import { addToast } from "../../data/notifications.js";
import { clockHHMM } from "../../data/util/clock.js";
import {
  continueOwnerThread, fetchOwnerThread, fetchOwnerThreadById, fetchOwnerThreads, ownerById, ownerByRef, stopOwnerThread,
  threadItems, threadRowStatus, threadStatus,
} from "../../data/owner-conversations.js";
import { OwnerAvatarFor } from "./OwnerAvatar.jsx";
import "./OwnerThread.css";

// Direct conversations between owners (decisions/conversaciones-entre-owners):
// the thread the user reads, read only, as the Lab drew it
// (design/owner-conversations-lab). The user never writes in it: "Write to"
// goes to that owner's own chat.

const POLL_MS = 4000;

function usePolled(load, deps, enabled = true) {
  const [state, setState] = useState({ status: "loading", data: null });
  useEffect(() => {
    if (!enabled) return undefined;
    let alive = true;
    let timer = null;
    const tick = () => {
      load()
        .then((data) => { if (alive) setState({ status: "ready", data }); })
        .catch((error) => { if (alive) setState((s) => (s.data ? s : { status: "error", data: null, error })); })
        .finally(() => { if (alive && document.visibilityState !== "hidden") timer = setTimeout(tick, POLL_MS); else if (alive) timer = setTimeout(tick, POLL_MS * 4); });
    };
    tick();
    return () => { alive = false; clearTimeout(timer); };
  }, [...deps, enabled]);
  return [state, (data) => setState({ status: "ready", data })];
}

// OwnerPair — the two faces, overlapped, for the thread's head.
export function OwnerPair({ a, b, size = 30, live = false }) {
  const state = live ? "working" : "idle";
  return (
    <span class="oth-pair" aria-hidden="true">
      <OwnerAvatarFor owner={a} state={state} size={size} />
      <OwnerAvatarFor owner={b} state={state} size={size} />
    </span>
  );
}

// loadThread — the conversation a page names: by its id, or the pair's
// latest where the chat event that opened it recorded no id.
function loadThread(meId, otherId, threadId) {
  return threadId ? fetchOwnerThreadById(threadId, meId) : fetchOwnerThread(meId, otherId);
}

// The thread's head inside the session panel: ‹, the pair, and the subject
// over their names. A subject never changes, so it is read once.
export function OwnerThreadHead({ session, otherId, threadId = 0 }) {
  const owners = useStore(ownersSlice).list || [];
  const me = owners.find((o) => o.session_id === session?.id) || null;
  const meId = me?.id || "";
  const [subject, setSubject] = useState("");
  useEffect(() => {
    if (!meId) return undefined;
    let alive = true;
    setSubject("");
    loadThread(meId, otherId, threadId)
      .then((d) => { if (alive) setSubject(d?.thread?.subject || ""); })
      .catch(() => {});
    return () => { alive = false; };
  }, [meId, otherId, threadId]);
  const other = ownerById(owners, otherId);
  if (!me) return null;
  return (
    <div class={`oth-head${subject ? " has-subject" : ""}`}>
      <OwnerPair a={me} b={other} size={subject ? 26 : 30} />
      {subject && <span class="oth-head-subject" title={subject}>{subject}</span>}
      <span class="oth-head-names">{me.name} <span class="oth-and">&amp;</span> {other.name}</span>
    </div>
  );
}

export function OwnerThreadPage({ session, otherId, threadId = 0 }) {
  const owners = useStore(ownersSlice).list || [];
  const me = owners.find((o) => o.session_id === session?.id) || null;
  const meId = me?.id || "";
  const [{ status, data }, setData] = usePolled(() => loadThread(meId, otherId, threadId), [meId, otherId, threadId], !!meId);
  const [stepOpen, setStepOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  if (!me) return null;
  const thread = data?.thread || null;
  const messages = data?.messages || [];
  const other = ownerById(owners, otherId, thread ? (thread.owner_a === otherId ? thread.name_a : thread.name_b) : "");
  const bar = threadStatus(thread);
  const items = threadItems(messages, data?.tasks);

  const act = (fn, verb) => {
    if (!thread || busy) return;
    setBusy(true);
    fn(thread.id)
      .then(() => loadThread(meId, otherId, threadId))
      .then((fresh) => setData(fresh))
      .catch((error) => addToast({ title: `Could not ${verb}`, detail: String(error.message || error), type: "error" }))
      .finally(() => setBusy(false));
  };
  const writeTo = (o) => {
    setStepOpen(false);
    if (!o.session_id || !openSession(o.session_id)) {
      addToast({ title: `${o.name} has no conversation open`, type: "error" });
      return;
    }
    closeSessionPanel();
  };

  return (
    <div class="oth">
      {bar && (
        <div class={`oth-bar is-${bar.tone}`} role="status">
          <span class="oth-bar-t">{bar.tone === "live" && <span class="oth-dot" aria-hidden="true" />}{bar.text}</span>
          <button type="button" class="oth-bar-btn" disabled={busy}
            onClick={() => (bar.action === "stop" ? act(stopOwnerThread, "stop the conversation") : act(continueOwnerThread, "let them continue"))}>
            {bar.action === "stop" ? <><Square size={12} aria-hidden="true" />Stop</> : <><Play size={13} aria-hidden="true" />Let them continue</>}
          </button>
        </div>
      )}
      <div class="oth-scroll">
        <div class="oth-body">
          {status === "loading" && !data && <p class="oth-quiet">Loading…</p>}
          {status === "error" && <p class="oth-quiet">Could not load this conversation.</p>}
          {status === "ready" && messages.length === 0 && <p class="oth-quiet">{me.name} and {other.name} have not talked yet.</p>}
          {items.map((it) => {
            if (it.type === "task") {
              return (
                <div class="oth-task" key={it.id}>
                  <span class="oth-task-k">Task</span>
                  <span class="oth-task-t">{it.task.title}</span>
                  {it.task.status && <span class={`oth-task-s is-${it.task.status}`}>{it.task.status === "done" ? "Done" : it.task.status === "in_progress" ? "In progress" : "Open"}</span>}
                </div>
              );
            }
            const m = it.message;
            const who = ownerById(owners, m.from_owner_id, m.from_owner_name);
            return (
              <div class={`oth-msg${it.first ? " is-first" : ""}${m.held ? " is-held" : ""}`} key={it.id}>
                {it.first && (
                  <div class="oth-msg-h">
                    <OwnerAvatarFor owner={who} size={22} />
                    <span class="oth-msg-n">{who.name}</span>
                    <span class="oth-msg-t">{clockHHMM(m.created_at)}</span>
                  </div>
                )}
                <p class="oth-msg-b">{m.body}</p>
                {m.held && <span class="oth-held">Not delivered yet</span>}
              </div>
            );
          })}
        </div>
      </div>
      <div class="oth-foot">
        {stepOpen && (
          <div class="oth-step" role="menu">
            <div class="oth-step-t">Step in by writing to one of them</div>
            {[me, other].map((o) => (
              <button type="button" role="menuitem" class="oth-step-row" key={o.id} onClick={() => writeTo(o)}>
                <OwnerAvatarFor owner={o} size={26} />
                <span class="oth-step-l">Write to {o.name}</span>
                <ChevronRight size={16} aria-hidden="true" />
              </button>
            ))}
          </div>
        )}
        <button type="button" class="oth-pill" aria-expanded={stepOpen} onClick={() => setStepOpen(!stepOpen)}>
          <Lock size={14} aria-hidden="true" /> Read only
        </button>
      </div>
    </div>
  );
}

// OwnerThreadsSection — Overview's "Talking with other owners". Hidden while
// the owner has none: discovery is the chat's events, not an empty section.
export function OwnerThreadsSection({ ownerId, onOpen }) {
  const owners = useStore(ownersSlice).list || [];
  const [{ data }] = usePolled(() => fetchOwnerThreads(ownerId), [ownerId], !!ownerId);
  const threads = data || [];
  if (threads.length === 0) return null;
  return (
    <div class="ow-cgroup oth-list">
      <div class="oth-list-h">Talking with other owners</div>
      <div class="ow-cgroup-card">
        {threads.map((t) => {
          const other = ownerById(owners, t.other_id, t.other_name);
          const row = threadRowStatus(t);
          const last = t.last;
          const lastWho = last ? ownerById(owners, last.from_owner_id, last.from_owner_name).name : "";
          return (
            <button type="button" class="oth-row" key={t.id} onClick={() => onOpen(t.other_id, t.id)}>
              <OwnerAvatarFor owner={other} state={t.live ? "working" : "idle"} size={32} />
              <span class="oth-row-main">
                <span class="oth-row-top">
                  <span class="oth-row-title">
                    <span class="oth-row-n">{other.name}</span>
                    {t.subject && <span class="oth-row-subj"> · {t.subject}</span>}
                  </span>
                  <span class={`oth-row-s${row.tone ? ` is-${row.tone}` : ""}`}>{row.text}</span>
                </span>
                {last && <span class="oth-row-snip"><b>{lastWho}: </b>{last.body}</span>}
              </span>
            </button>
          );
        })}
      </div>
    </div>
  );
}

// OwnerNote — the chat's micro-event: "Wrote to ◉ Infra · Subject",
// "Message from ◉ PosRIM", or "Wrote to ◉◉ 2 owners" (a chooser, one row
// per conversation). Tapping opens that conversation beside the chat (a
// sheet on the phone).
export function OwnerNote({ block, sessionId, onOpen }) {
  const owners = useStore(ownersSlice).list || [];
  const [picking, setPicking] = useState(false);
  const list = (block.owners || []).map((o) => ({
    ...(o.ref ? ownerByRef(owners, o.ref) || { id: "", name: o.ref } : ownerById(owners, o.id, o.name)),
    threadId: o.threadId || 0,
    subject: o.subject || "",
  }));
  if (list.length === 0) return null;
  const faces = list.filter((o, i) => list.findIndex((x) => (x.id || x.name) === (o.id || o.name)) === i);
  const many = list.length > 1;
  // Several conversations with one owner name that owner: "◉ Infra · 2 conversations".
  const oneOwner = many && faces.length === 1;
  const count = oneOwner ? `${list.length} conversations` : `${faces.length} owners`;
  const label = block.direction === "in" ? "Message from" : "Wrote to";
  const open = (o) => { setPicking(false); if (o.id) onOpen?.(sessionId, o.id, o.threadId); };
  return (
    <div class="zl-note-wrap">
      {block.showTime ? <div class="zl-note-time">{clockHHMM(block.time)}</div> : null}
      <button type="button" class="zl-note" aria-expanded={many ? picking : undefined}
        onClick={() => (many ? setPicking(!picking) : open(list[0]))}>
        <span class="zl-note-l">{label}</span>
        <span class="zl-note-faces">{faces.map((o) => <OwnerAvatarFor owner={o} size={18} key={o.id || o.name} />)}</span>
        <span class="zl-note-who">{many && !oneOwner ? count : list[0].name}</span>
        {oneOwner && <span class="zl-note-subj">· {count}</span>}
        {!many && list[0].subject && <span class="zl-note-subj">· {list[0].subject}</span>}
        <ChevronRight size={14} class="zl-note-go" aria-hidden="true" />
      </button>
      {many && picking && (
        <div class="zl-note-pick" role="menu">
          <div class="oth-step-t">{label} {oneOwner ? `${list[0].name} · ${count}` : count}</div>
          {list.map((o) => (
            <button type="button" role="menuitem" class="oth-step-row" key={`${o.id || o.name}#${o.threadId}`} onClick={() => open(o)}>
              <OwnerAvatarFor owner={o} size={26} />
              <span class="oth-step-l">
                {o.name}
                {(o.subject || oneOwner) && <span class="oth-step-sub">{o.subject || "No subject"}</span>}
              </span>
              <ChevronRight size={16} aria-hidden="true" />
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
