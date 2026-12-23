import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { RememberedBlock } from "../RememberedSecrets/RememberedSecrets.jsx";
import { ArrowUp, ArrowUpRight, Check, ChevronRight, Info, KeyRound, MessageCircleQuestionMark, SquareTerminal, TriangleAlert, UserCheck, Hourglass } from "lucide-preact";
import { useStore } from "../../hooks/useStore.js";
import { forYouSlice, forgetForYouItem, forYouCaseId, isStopped, isWorking, isWaitingItem, loadForYou, markNewsRead, newsExcerpt, openForYouCase, orderWaiting } from "../../data/for-you.js";
import { forYouScopeIds, sessionForYouItem } from "../../data/for-you-session.js";
import { ownersSlice } from "../../data/owners.js";
import { ownerRows, ownerState } from "../../data/owners-model.js";
import { rosterSessions } from "../../data/roster.js";
import { navigate } from "../../data/router.js";
import { renderMarkdown } from "../../data/util/markdown.js";
import { resolvePermission, stopRun } from "../../data/session-actions.js";
import { silentSessions, silenceAge, silentMinutes } from "../../data/silence.js";
import { sessionTitle } from "../../data/util/format.js";
import { addToast } from "../../data/notifications.js";
import { openTaskSession } from "../Tasks/parts.jsx";
import { PlaceMenu } from "../PlaceMenu/PlaceMenu.jsx";
import { OwnerAvatarFor } from "../Owners/OwnerAvatar.jsx";
import { permissionText } from "../PermissionCard/PermissionCard.jsx";
import { permissionCommand, permissionKey } from "../PermissionCard/PermissionPrompt.jsx";
import { AskUserPrompt } from "../AskUserCard/AskUserPrompt.jsx";
import "./ForYou.css";
import { isTypingTarget, nextCursor, keysBlocked } from "./triage.js";
import { hasBlockingOverlay } from "../../data/overlays.js";
import { store } from "../../data/store.js";
import { Requests } from "./Requests.jsx";
import { RecurringWatch } from "../Tasks/ScheduledVisible.jsx";
import { QuestionCall, StopQuestionCall } from "./QuestionCall.jsx";
import { useFlip } from "../../hooks/useFlip.js";
import { keepUnits, caseFromRow, caseOf } from "../../data/decision-case.js";
import { CasePane, CaseStack, useCases } from "./ForYouCases.jsx";
import { CaseReview } from "../DecisionCase/CaseReview.jsx";
import { BackIcon } from "../Tasks/parts.jsx";
import { usePageEscape } from "../../hooks/usePageEscape.js";
import { useFreshPress } from "../../hooks/useFreshPress.js";
import { useMoreBelow } from "../../hooks/useMoreBelow.js";
import { useKeyboardBox } from "../../hooks/useKeyboardBox.js";

function age(since) {
  const t = Date.parse(since || "");
  if (!t) return "";
  const min = Math.floor(Math.max(0, Date.now() - t) / 60000);
  if (min < 1) return "now";
  if (min < 60) return `${min}m`;
  const h = Math.floor(min / 60);
  return h < 24 ? `${h}h` : `${Math.floor(h / 24)}d`;
}

// permissionLine — what the tool wants to do, in its own words: the command
// for a shell call, the path for a file tool, else the tool's name.
function permissionLine(item) {
  const a = item.args || {};
  return a.command || a.path || a.file_path || a.url || item.tool || "";
}

// title — the row is the question, not the session: what you would answer.
function title(item) {
  if (item.kind === "permission") return item.tool === "bash" ? "Run this command?" : `Allow ${item.tool || "this tool"}?`;
  if (item.kind === "secret") return item.label ? `Enter the ${item.label}` : "Enter a password";
  return keepUnits(item.questions?.[0]?.question || "Question");
}

// ClosedTitle — two permissions side by side must not read the same: folded,
// the row says the command or the path itself. A line never ends between a
// dash and its flag.
function ClosedTitle({ item }) {
  const line = item.kind === "permission" ? permissionLine(item) : "";
  if (!line || line === item.tool) return title(item);
  return <>{item.tool === "bash" ? "Run " : `Allow ${item.tool} `}<code class="fy-code">{line.replace(/(^|\s)(-+)(?=\w)/g, (_, gap, dashes) => gap + [...dashes].join("\u2060") + "\u2060")}</code></>;
}

// joinItems puts each item next to who asked it: the session's title and the
// project owner it reports to, from the roster and the owners list.
export function joinItems(items, sessions, list) {
  // The rows the sidebar draws, so an owner has one face in both.
  const owners = ownerRows(list, sessions);
  const ownerBySession = new Map(owners.filter((o) => o.session_id).map((o) => [o.session_id, o]));
  const ownerById = new Map(owners.map((o) => [o.id, o]));
  return orderWaiting(items).map((item) => {
    const sess = sessions[item.session_id];
    // Its own conversation waits for the user, and that wins over anything
    // else about it, whatever the owners list says yet.
    const found = ownerBySession.get(item.session_id);
    const ownConv = found ? { ...found, session_state: "permission" } : null;
    const owner = ownConv || (sess?.ownerId ? ownerById.get(sess.ownerId) : null) || null;
    return {
      item,
      owner,
      ownConversation: !!ownConv,
      stopped: isStopped(item, sessions, owner),
      working: isWorking(item, sessions, owner),
      blocked: sess?.state === "permission",
      session: ownConv ? ownConv.name : (sess?.title || "A session"),
    };
  });
}

function useRows(scope) {
  const all = useStore((s) => forYouSlice(s).items);
  const items = useMemo(() => (scope ? all.filter((it) => scope.has(it.session_id)) : all), [all, scope]);
  const loaded = useStore((s) => forYouSlice(s).loaded);
  const sessions = useStore((s) => rosterSessions(s.sessions));
  const list = useStore((s) => ownersSlice(s).list);
  const rows = useMemo(() => joinItems(items, sessions, list), [items, sessions, list]);
  return { rows, loaded };
}

function KindIcon({ item }) {
  if (item.kind === "permission") return <SquareTerminal size={15} aria-hidden="true" />;
  if (item.kind === "secret") return <KeyRound size={15} aria-hidden="true" />;
  if (item.requires_tap) return <UserCheck size={15} aria-hidden="true" />;
  return <MessageCircleQuestionMark size={15} aria-hidden="true" />;
}

// onLeave: the host (the header's sheet) closes itself when an action takes
// the user to a conversation or to Tasks — also when it is the one already
// on screen, where nothing else would change and the sheet would stay over it.
function openConversation(sessionId, onLeave) {
  onLeave?.();
  navigate(null);
  openTaskSession(sessionId);
}

// PhoneCommand — what Allow approves, the same text as in the conversation's
// card: for a tool other than the shell, all it was given and not just a path.
function PhoneCommand({ item }) {
  const ref = useRef(null);
  useMoreBelow(ref);
  const { command, commandIsJSON } = permissionCommand(item, true);
  return <pre class="fy-cmd is-phone zl-data" ref={ref}>{permissionText(command || item.tool, commandIsJSON)}</pre>;
}

function PermissionAnswer({ item, phone, onDone }) {
  const [busy, setBusy] = useState(false);
  const { guard } = useFreshPress();
  const decide = (approved) => {
    setBusy(true);
    resolvePermission(item.session_id, item.id, approved)
      .then(() => onDone(approved ? "allowed" : "denied"))
      .catch(() => {
        setBusy(false);
        addToast({ title: "Could not answer the permission", detail: "Open the conversation and answer it there.", type: "error" });
      });
  };
  return (
    <div class="fy-perm" {...guard}>
      {phone ? <PhoneCommand item={item} /> : <pre class="fy-cmd zl-data">{permissionLine(item)}</pre>}
      <div class="fy-actions">
        <button type="button" class="fy-btn" disabled={busy} onClick={() => decide(false)}>Deny</button>
        <button type="button" class="fy-btn is-primary" disabled={busy} onClick={() => decide(true)}>Allow once</button>
      </div>
    </div>
  );
}

function Answer({ row, phone, onDone, onLeave }) {
  const { item } = row;
  if (item.kind === "question") {
    const ask = { id: item.id, questions: item.questions || [], async: !!item.async, requires_tap: !!item.requires_tap };
    return (
      <AskUserPrompt
        key={item.id}
        ask={ask}
        sessionId={item.session_id}
        compact
        onDone={onDone}
      />
    );
  }
  if (item.kind === "permission") {
    return <PermissionAnswer key={permissionKey({ ...item, tool_name: item.tool })} item={item} phone={phone} onDone={onDone} />;
  }
  return (
    <div class="fy-secret">
      {item.command && <pre class="fy-cmd zl-data">{item.command}</pre>}
      <div class="fy-actions">
        <button type="button" class={`fy-btn is-primary${phone ? " is-wide" : ""}`} onClick={() => openConversation(item.session_id, onLeave)}>
          <KeyRound size={15} aria-hidden="true" />Enter password
        </button>
      </div>
    </div>
  );
}

// Row — one thing that waits. The project's face leads, then the question,
// then whose it is. Most sessions here are stopped, so a row only shows the
// exception, one still working; a screen reader hears both. A decision case opens as a page
// (onOpenCase); the rest answers in place.
export function Row({ row, open, phone, current, onToggle, onOpenCase, onLeave }) {
  const { item, owner } = row;
  const isCase = !!caseOf(item);
  const more = (item.questions?.length || 0) - 1;
  const done = (outcome) => {
    forgetForYouItem(item.id);
    if (outcome === "dismissed") addToast({ title: "Dismissed", detail: row.session, type: "info" });
  };
  return (
    <li class={`fy-row${isCase ? " is-case" : ""}${open ? " is-open" : ""}${current ? " is-current" : ""}`} data-item={item.id} data-flip={item.id}>
      <button type="button" class="fy-row-head" aria-expanded={isCase ? undefined : open} aria-current={current ? "true" : undefined} onClick={isCase ? () => onOpenCase?.(row) : onToggle}>
        <span class={`fy-ico is-${item.kind}`}>{owner ? <OwnerAvatarFor owner={owner} state={ownerState(owner)} size={28} /> : <KindIcon item={item} />}</span>
        <span class="fy-main">
          <span class={`fy-title${item.kind === "permission" && !open ? " is-line" : ""}`}>{open ? title(item) : <ClosedTitle item={item} />}</span>
          {!isCase && !open && item.questions?.[0]?.context && <span class="fy-ctx">{keepUnits(item.questions[0].context)}</span>}
          <span class="fy-meta">
            <span class="fy-mi fy-mi-who"><span class="fy-who">{owner ? owner.name : row.session}</span>{row.stopped && <span class="fy-sr">, stopped until you answer</span>}</span>
            {row.working && <span class="fy-mi">Still working</span>}
            <span class="fy-mi fy-age">{age(item.since)}</span>
            {more > 0 && <span class="fy-mi">+{more} question{more > 1 ? "s" : ""}</span>}
            {item.call_state && (!isCase || item.call_state !== "pending") && <span class="fy-mi"><QuestionCall item={item} /></span>}
            {item.requires_tap && !isCase && <span class="fy-mi">Only you can answer</span>}
          </span>
        </span>
        <ChevronRight size={16} class="fy-chev" aria-hidden="true" />
      </button>
      {!isCase && open && (
        <div class={`fy-body${(item.questions?.length || 0) === 1 ? " is-single" : ""}`}>
          <Answer row={row} phone={phone} onDone={done} onLeave={onLeave} />
          <StopQuestionCall item={item} />
          <button type="button" class="fy-open" onClick={() => openConversation(item.session_id, onLeave)}>
            Open conversation<ArrowUpRight size={14} aria-hidden="true" />
          </button>
        </div>
      )}
    </li>
  );
}

function whoOf(sessionId, sessions, owners) {
  const own = owners.find((o) => o.session_id === sessionId);
  if (own) return { owner: own, who: own.name };
  const sess = sessions[sessionId];
  const owner = sess?.ownerId ? owners.find((o) => o.id === sess.ownerId) : null;
  const title = sess?.title || "A session";
  return { owner, who: owner ? `${owner.name} · ${title}` : title };
}

const SWIPE_COMMIT = 72;
const SWIPE_MAX = 120;

// useSwipeToRead — a horizontal drag to the left on a phone row reads it, the
// way Linear's inbox does. The row follows the finger; vertical movement
// hands the gesture back to scrolling (the row sets touch-action: pan-y), and
// nothing happens unless the drag passes SWIPE_COMMIT.
function useSwipeToRead(enabled, onRead) {
  const [dx, setDx] = useState(0);
  const start = useRef(null);
  const reset = () => { start.current = null; setDx(0); };
  if (!enabled) return { dx: 0, bind: {} };
  return {
    dx,
    bind: {
      onTouchStart: (e) => {
        const t = e.touches[0];
        start.current = { x: t.clientX, y: t.clientY, horizontal: false };
      },
      onTouchMove: (e) => {
        const g = start.current;
        if (!g) return;
        const t = e.touches[0];
        const mx = t.clientX - g.x;
        const my = t.clientY - g.y;
        if (!g.horizontal) {
          if (Math.abs(my) > 10 && Math.abs(my) > Math.abs(mx)) { start.current = null; return; }
          if (Math.abs(mx) < 10 || Math.abs(mx) < Math.abs(my)) return;
          g.horizontal = true;
        }
        setDx(Math.max(-SWIPE_MAX, Math.min(0, mx)));
      },
      onTouchEnd: () => {
        const commit = start.current?.horizontal && dx <= -SWIPE_COMMIT;
        reset();
        if (commit) onRead();
      },
      onTouchCancel: reset,
    },
  };
}

const NEWS_ICON = { done: Check, deployed: ArrowUp, problem: TriangleAlert, info: Info };

// A news item without a session is moa's own (a restart's summary): it names
// the conversations in its body and has none to open.
export function NewsRow({ n, open, phone, onToggle, onLeave }) {
  const sessions = useStore((s) => rosterSessions(s.sessions));
  const owners = useStore((s) => ownersSlice(s).list);
  const { owner, who } = n.session_id ? whoOf(n.session_id, sessions, owners) : { owner: null, who: "moa" };
  const Icon = NEWS_ICON[n.kind] || Info;
  const swipe = useSwipeToRead(phone && !n.read_at && !open, () => markNewsRead([n]));
  return (
    <li
      class={`fy-row fy-news is-${n.kind}${open ? " is-open" : ""}${n.read_at ? " is-read" : " is-unread"}${swipe.dx < 0 ? " is-swiping" : ""}`}
      data-news={n.id}
      {...swipe.bind}
    >
      {swipe.dx < 0 && <span class="fy-swipe-hint" aria-hidden="true" style={{ width: `${-swipe.dx}px` }}><Check size={15} />Read</span>}
      <button type="button" class="fy-row-head" aria-expanded={open} onClick={onToggle} style={swipe.dx < 0 ? { transform: `translateX(${swipe.dx}px)` } : undefined}>
        <span class={`fy-ico is-news-${n.kind}`}><Icon size={15} aria-hidden="true" /></span>
        <span class="fy-main">
          <span class="fy-title">{n.title}</span>
          {!open && n.body && <span class="fy-ctx">{newsExcerpt(n.body)}</span>}
          <span class="fy-meta">
            <span class="fy-mi fy-mi-who">
              {owner && <OwnerAvatarFor owner={owner} size={16} />}
              <span class="fy-who">{who}</span>
            </span>
            <span class="fy-mi fy-age zl-data">{age(n.updated)}</span>
          </span>
        </span>
        {!n.read_at && <span class="fy-unread" aria-label="Unread" />}
        <ChevronRight size={16} class="fy-chev" aria-hidden="true" />
      </button>
      {open && (
        <div class="fy-body">
          {n.body && <div class="fy-news-body zl-prose" dangerouslySetInnerHTML={{ __html: renderMarkdown(n.body) }} />}
          {n.session_id && (
            <button type="button" class="fy-open" onClick={() => openConversation(n.session_id, onLeave)}>
              Open conversation<ArrowUpRight size={14} aria-hidden="true" />
            </button>
          )}
        </div>
      )}
    </li>
  );
}

// News — what sessions chose to tell the user. Opening an item reads it,
// which archives it; it stays in place until the screen is left, so it does
// not jump away under the finger.
function News({ phone, scope, keep, onLeave }) {
  const allNews = useStore((s) => forYouSlice(s).news);
  const news = useMemo(() => {
    const inScope = scope ? allNews.filter((n) => scope.has(n.session_id)) : allNews;
    return keep ? inScope.filter(keep) : inScope;
  }, [allNews, scope, keep]);
  const [openId, setOpenId] = useState(null);
  const [kept] = useState(() => new Set());
  // In one session's sheet the read News are the point of opening it with
  // nothing new, so they start unfolded when nothing else is shown.
  const [earlier, setEarlier] = useState(() => !!scope && !news.some((n) => !n.read_at));
  for (const n of news) if (!n.read_at) kept.add(n.id);
  const fresh = news.filter((n) => kept.has(n.id));
  const old = news.filter((n) => !kept.has(n.id));
  const unread = news.filter((n) => !n.read_at).length;
  if (news.length === 0) return null;
  const toggle = (n) => {
    if (!n.read_at) markNewsRead([n]);
    setOpenId(openId === n.id ? null : n.id);
  };
  // Only read News: no heading over nothing, just the fold to find them.
  if (fresh.length === 0) {
    return (
      <section class="fy-sec fy-news-old">
        <button type="button" class="fy-earlier" aria-expanded={earlier} onClick={() => setEarlier(!earlier)}>
          Earlier news · {old.length}<ChevronRight size={14} class={earlier ? "is-open" : ""} aria-hidden="true" />
        </button>
        {earlier && (
          <ul class="fy-list">
            {old.map((n) => <NewsRow key={n.id} n={n} phone={phone} onLeave={onLeave} open={openId === n.id} onToggle={() => toggle(n)} />)}
          </ul>
        )}
      </section>
    );
  }
  return (
    <section class="fy-sec">
      <div class="fy-sec-head">
        <span class="fy-sec-t">News{unread > 0 && <span class="fy-sec-new"> · {unread} new</span>}</span>
        {unread > 0 && <button type="button" class="fy-sec-act" onClick={() => markNewsRead(news.filter((n) => !n.read_at))}>Mark all read</button>}
      </div>
      <ul class="fy-list">
        {fresh.map((n) => <NewsRow key={n.id} n={n} phone={phone} onLeave={onLeave} open={openId === n.id} onToggle={() => toggle(n)} />)}
      </ul>
      {old.length > 0 && (
        <>
          <button type="button" class="fy-earlier" aria-expanded={earlier} onClick={() => setEarlier(!earlier)}>
            Earlier · {old.length}<ChevronRight size={14} class={earlier ? "is-open" : ""} aria-hidden="true" />
          </button>
          {earlier && (
            <ul class="fy-list">
              {old.map((n) => <NewsRow key={n.id} n={n} phone={phone} onLeave={onLeave} open={openId === n.id} onToggle={() => toggle(n)} />)}
            </ul>
          )}
        </>
      )}
    </section>
  );
}

function useMinuteClock() {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 30000);
    return () => clearInterval(t);
  }, []);
  return now;
}

// Radar — runs that have gone quiet. The server says which (data/silence.js);
// this only names them and offers the two things worth doing: look, or stop.
// It is a prompt, not a verdict: a long silent build looks the same.
function Radar({ quiet, phone, onLeave }) {
  const sessions = useStore((s) => rosterSessions(s.sessions));
  const owners = useStore((s) => ownersSlice(s).list);
  const now = useMinuteClock();
  const [stopping, setStopping] = useState(null);
  if (quiet.length === 0) return null;
  const stop = (sess) => {
    setStopping(sess.id);
    stopRun(sess.id)
      .then(() => addToast({ title: "Stopped", detail: sessionTitle(sess), type: "info" }))
      .catch(() => addToast({ title: "Could not stop the run", detail: "Open the conversation and stop it there.", type: "error" }))
      .finally(() => setStopping(null));
  };
  return (
    <section class="fy-sec fy-radar">
      <div class="fy-sec-head">
        <span class="fy-sec-t">No activity</span>
        <span class="fy-sum">{quiet.length} running quietly</span>
      </div>
      <ul class="fy-list">
        {quiet.map((sess) => {
          const { owner, who } = whoOf(sess.id, sessions, owners);
          return (
            <li class="fy-row fy-quiet" key={sess.id} data-quiet={sess.id}>
              <div class="fy-row-head fy-quiet-head">
                <span class="fy-ico is-quiet"><Hourglass size={15} aria-hidden="true" /></span>
                <span class="fy-main">
                  <span class="fy-title">{who === owner?.name ? who : sessionTitle(sess)}</span>
                  <span class="fy-meta">
                    {owner && (
                      <span class="fy-mi fy-mi-who">
                        <OwnerAvatarFor owner={owner} size={16} />
                        <span class="fy-who">{owner.name}</span>
                      </span>
                    )}
                    <span class="fy-mi fy-block">No activity for {silenceAge(silentMinutes(sess, now) || 1)}</span>
                  </span>
                </span>
              </div>
              <div class={`fy-quiet-acts${phone ? " is-phone" : ""}`}>
                <button type="button" class="fy-btn" onClick={() => openConversation(sess.id, onLeave)}>Open</button>
                <button type="button" class="fy-btn is-danger" disabled={stopping === sess.id} onClick={() => stop(sess)}>Stop run</button>
              </div>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

// OwnerChips — the quick filter over what asks for you: one chip per owner
// that has something now, and only when there is more than one to tell apart.
function OwnerChips({ chips, value, onChange, phone }) {
  return (
    <div class={`fy-chips${phone ? " is-phone" : ""}`} role="group" aria-label="Filter by owner">
      <button type="button" class={`fy-fchip${value === null ? " is-on" : ""}`} aria-pressed={value === null} onClick={() => onChange(null)}>All</button>
      {chips.map(({ owner, n }) => (
        <button type="button" key={owner.id} class={`fy-fchip${value === owner.id ? " is-on" : ""}`} aria-pressed={value === owner.id} onClick={() => onChange(value === owner.id ? null : owner.id)}>
          <OwnerAvatarFor owner={owner} size={16} />
          <span class="fy-fchip-name">{owner.name}</span>
          {n > 0 && <span class="fy-fchip-n zl-data">{n}</span>}
        </button>
      ))}
    </div>
  );
}

// useTriageKeys — j/k walk the rows, Enter opens one, e reads a news item.
// The cursor is an attribute on the row, not state: moving it must not
// re-render a list that did not change. Keys typed into any field belong to
// the field.
function useTriageKeys(enabled, news, onCursor, shown) {
  const placeRef = useRef(null);
  const newsRef = useRef(news);
  newsRef.current = news;
  const cursorRef = useRef(onCursor);
  cursorRef.current = onCursor;
  useEffect(() => {
    if (!enabled) return undefined;
    let cursor = null;
    const rows = () => [...document.querySelectorAll(".fy-col li.fy-row")];
    const idOf = (el) => el.dataset.item || el.dataset.news || el.dataset.quiet || null;
    const place = (el) => {
      document.querySelectorAll(".fy-row[data-cursor]").forEach((r) => r.removeAttribute("data-cursor"));
      if (!el) { cursor = null; return; }
      el.setAttribute("data-cursor", "");
      // The button that brought the user here still has the focus, and Enter
      // would press it again instead of opening the row.
      if (document.activeElement?.tagName === "BUTTON") document.activeElement.blur();
      cursor = idOf(el);
      el.scrollIntoView({ block: "nearest" });
      cursorRef.current?.(cursor);
    };
    placeRef.current = (id) => { if (cursor && cursor !== id) place(rows().find((el) => idOf(el) === id) || null); };
    const current = (list) => list.findIndex((el) => idOf(el) === cursor);
    const onKey = (e) => {
      if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || e.isComposing) return;
      const t = e.target;
      if (isTypingTarget(t) || keysBlocked(hasBlockingOverlay(), store.get().paletteOpen)) return;
      const list = rows();
      if (e.key === "j" || e.key === "k") {
        if (list.length === 0) return;
        const at = current(list);
        place(list[nextCursor(e.key, at, list.length)]);
        e.preventDefault();
      } else if (e.key === "Enter" && cursor && !t?.closest?.("button, a, summary")) {
        const el = list[current(list)];
        (el?.dataset.quiet ? el.querySelector(".fy-quiet-acts .fy-btn") : el?.querySelector(".fy-row-head"))?.click();
        e.preventDefault();
      } else if (e.key === "e" && cursor) {
        const at = current(list);
        const el = list[at];
        const n = el?.dataset.news && newsRef.current.find((x) => x.id === el.dataset.news);
        if (!n || n.read_at) return;
        markNewsRead([n]);
        if (list[at + 1]) place(list[at + 1]);
        e.preventDefault();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => { window.removeEventListener("keydown", onKey); placeRef.current = null; place(null); };
  }, [enabled]);
  // A case opened with the pointer takes the cursor with it.
  useEffect(() => { if (shown) placeRef.current?.(shown); }, [shown]);
}

// List — the whole For you, or with `scope` (a Set of session ids) one
// conversation's share of it: the same rows and News, filtered, never a copy.
// What asks or stops a session first, then News, then the agents' requests
// folded under one line. Nothing opens by itself: it is read at a glance.
// `onReturn` reopens the host (the header's sheet) when the user comes back
// from Tasks.
function List({ phone, scope, openItem = null, keys, cases, onOpenAll, onLeave, onReturn }) {
  const { rows: scopedRows, loaded } = useRows(scope);
  const allNews = useStore((s) => forYouSlice(s).news);
  const sessions = useStore((s) => rosterSessions(s.sessions));
  const owners = useStore((s) => ownersSlice(s).list);
  const [filter, setFilter] = useState(null);
  const [openId, setOpenId] = useState(openItem);
  const caseId = useStore(forYouCaseId);
  useEffect(() => { loadForYou(); }, []);
  const scopedNews = useMemo(() => (scope ? allNews.filter((n) => scope.has(n.session_id)) : allNews), [allNews, scope]);
  const quietAll = useMemo(() => silentSessions(sessions).filter((s) => !scope || scope.has(s.id)), [sessions, scope]);

  const ownerIdOf = (sessionId) => (sessionId ? whoOf(sessionId, sessions, owners).owner?.id || "" : "");
  // One chip per owner with something now: a question, a permission, an unread
  // news item or a quiet run; its number is what waits, so the chips add up
  // to "Waiting on you". Only worth drawing when there is more than one.
  const chips = useMemo(() => {
    if (scope) return [];
    const count = new Map();
    const add = (sessionId, waits) => {
      const id = ownerIdOf(sessionId);
      if (id) count.set(id, (count.get(id) || 0) + (waits ? 1 : 0));
    };
    for (const r of scopedRows) add(r.item.session_id, isWaitingItem(r.item));
    for (const n of scopedNews) if (!n.read_at) add(n.session_id);
    for (const q of quietAll) add(q.id);
    return owners.filter((o) => count.has(o.id)).map((owner) => ({ owner, n: count.get(owner.id) }));
  }, [scope, scopedRows, scopedNews, quietAll, owners, sessions]);
  const active = chips.length > 1 && chips.some((c) => c.owner.id === filter) ? filter : null;
  // A filter whose owner left the chips is dropped, not remembered: it would
  // reapply by itself when that owner came back.
  useEffect(() => { if (filter !== null && active === null) setFilter(null); }, [filter, active]);
  const matches = (sessionId) => !active || ownerIdOf(sessionId) === active;

  const rows = useMemo(() => scopedRows.filter((r) => matches(r.item.session_id)), [scopedRows, active, sessions, owners]);
  const keep = useMemo(() => (active ? (n) => matches(n.session_id) : null), [active, sessions, owners]);
  const news = useMemo(() => (keep ? scopedNews.filter(keep) : scopedNews), [scopedNews, keep]);
  const quiet = useMemo(() => quietAll.filter((q) => matches(q.id)), [quietAll, active, sessions, owners]);
  // With a case open beside the list, the cursor turns its pages: landing on
  // another case shows it.
  useTriageKeys(!!keys && !phone && !scope, news, (id) => { if (caseId && id !== caseId && cases?.byId(id)) cases.open(id); }, caseId);

  const waiting = rows
    .filter((r) => isWaitingItem(r.item))
    .sort((a, b) => Number(b.stopped) - Number(a.stopped));
  const reviewable = waiting.filter((r) => !!caseOf(r.item));
  const openCase = (row) => {
    if (cases) { setOpenId(null); cases.open(row.item.id); return; }
    onLeave?.();
    openForYouCase(row.item.id);
  };
  const requests = rows.filter((r) => !isWaitingItem(r.item));
  const upToDate = loaded && waiting.length === 0 && requests.length === 0 && quiet.length === 0 && !news.some((n) => !n.read_at);
  // A row that is answered lets the ones under it close the gap.
  const flip = useFlip([waiting.map((r) => r.item.id).join(), openId]);
  return (
    <div class="fy-flow" ref={flip}>
      <RememberedBlock onLeave={onLeave} />
      {chips.length > 1 && <OwnerChips chips={chips} value={active} onChange={setFilter} phone={phone} />}
      {!loaded && <ListSkeleton />}
      {waiting.length > 0 && (
        <section class="fy-sec">
          <div class="fy-sec-head">
            <span class="fy-sec-t">Waiting on you <span class="fy-sec-n">{waiting.length}</span></span>
            {cases && reviewable.length > 1 && (
              <button type="button" class="fy-review" data-act="review" onClick={() => cases.startReview(reviewable.map(caseFromRow))}>One by one</button>
            )}
          </div>
          <ul class="fy-list">
            {waiting.map((r) => (
              <Row
                key={r.item.id}
                row={r}
                phone={phone}
                onLeave={onLeave}
                current={!!caseId && (r.item.id === caseId || !!r.item.replaces?.includes(caseId))}
                open={openId === r.item.id}
                onToggle={() => setOpenId(openId === r.item.id ? null : r.item.id)}
                onOpenCase={openCase}
              />
            ))}
          </ul>
        </section>
      )}
      <div class="fy-rest" data-flip="rest">
        <Radar quiet={quiet} phone={phone} onLeave={onLeave} />
        {!scope && <RecurringWatch phone={phone} />}
        {upToDate && <div class="fy-empty"><Check size={20} aria-hidden="true" />{scope ? "Nothing is waiting on you here." : "You are up to date."}</div>}
        {scope && upToDate && news.length === 0 && onOpenAll && (
          <button type="button" class="fy-open fy-all" onClick={onOpenAll}>See everything in For you<ArrowUpRight size={14} aria-hidden="true" /></button>
        )}
        <News phone={phone} scope={scope} keep={keep} onLeave={onLeave} />
        <Requests rows={requests} phone={phone} openId={openId} setOpenId={setOpenId} onLeave={onLeave} onReturn={onReturn} />
      </div>
    </div>
  );
}

// ListSkeleton — the shape of the list while the first read is on its way.
function ListSkeleton() {
  return (
    <div class="fy-skel" role="status" aria-label="Loading">
      {[72, 88, 60, 80].map((w, i) => (
        <div class="fy-skel-row" key={i}><i class="is-face" /><span><i style={{ width: `${w}%` }} /><i class="is-meta" /></span></div>
      ))}
    </div>
  );
}

// useForYouCases — the cases of the whole For you, for the place that hosts
// them, and how many things wait in all.
function useForYouCases() {
  const { rows } = useRows(null);
  const waiting = useMemo(() => rows.filter((r) => isWaitingItem(r.item)), [rows]);
  return { cases: useCases(waiting, { age: agoOf, openConversation }), waiting: waiting.length };
}
const agoOf = (since) => { const a = age(since); return a && a !== "now" ? `${a} ago` : a; };

// The case reads beside the list where both fit; narrower, it takes the area.
const SPLIT = "(min-width: 1120px)";
function useWide() {
  const [wide, setWide] = useState(() => globalThis.matchMedia?.(SPLIT).matches ?? true);
  useEffect(() => {
    const q = globalThis.matchMedia?.(SPLIT);
    if (!q) return undefined;
    const sync = () => setWide(q.matches);
    q.addEventListener("change", sync);
    return () => q.removeEventListener("change", sync);
  }, []);
  return wide;
}

// ForYouScreen — the desktop's middle zone: the list, and beside it the
// decision being read. Without decisions it is only the list, centred; once
// there were some the two columns stay for the visit, so answering the last
// one does not move everything.
export function ForYouScreen() {
  const { cases, waiting } = useForYouCases();
  const wide = useWide();
  const had = useRef(false);
  if (cases.cases.length > 0) had.current = true;
  const split = wide && had.current;
  usePageEscape(!!cases.review, cases.endReview);
  if (cases.review) {
    return (
      <main class="conversation-main fy-main" aria-label="One by one">
        <CaseReview cases={cases.review} live={cases.byId} actions={cases.actions} waiting={waiting} onSettled={forgetForYouItem} onExit={cases.endReview} />
      </main>
    );
  }
  const alone = !wide && !!cases.known;
  return (
    <main class={`conversation-main fy-main${split ? " is-split" : ""}`} aria-label="For you">
      <header class="zl-desk-head is-place fy-head">
        {alone && <button type="button" class="zi-back fy-back" onClick={cases.close} aria-label="Back to For you"><BackIcon /></button>}
        <span class="zl-crumb-title">For you</span>
        {!alone && <span class="fy-keys" aria-hidden="true"><span><kbd>J</kbd><kbd>K</kbd> move</span><span><kbd>↵</kbd> open</span><span><kbd>E</kbd> read</span></span>}
      </header>
      <div class="fy-cols">
        <div class="fy-scroll" hidden={alone}><div class="fy-col"><List keys cases={cases} /></div></div>
        {(split || alone) && <CasePane store={cases} shortcuts />}
      </div>
    </main>
  );
}

// MobileForYouView — the phone's For you place: ☰ opens the drawer, a case is
// a page over it.
export function MobileForYouView() {
  const { cases, waiting } = useForYouCases();
  const page = useRef(null);
  useKeyboardBox(page);
  return (
    <div class="minbox is-place" role="main" aria-label="For you" tabIndex={-1}>
      <CaseStack store={cases} waiting={waiting}>
        <div class="zi-inbox is-phone fy-phone" ref={page}>
          <div class="zi-head">
            <PlaceMenu />
            <span class="zi-title">For you</span>
          </div>
          <div class="fy-scroll"><List phone cases={cases} /></div>
        </div>
      </CaseStack>
    </div>
  );
}

// SessionForYouList — the body of the header's sheet: what ONE conversation
// (and, for an owner, its sessions) waits on the user for, plus its News.
export function SessionForYouList({ sessionId, phone, onOpenAll, onLeave, onReturn }) {
  const sessions = useStore((s) => rosterSessions(s.sessions));
  const owners = useStore((s) => ownersSlice(s).list);
  const scope = useMemo(() => forYouScopeIds(sessionId, sessions, owners), [sessionId, sessions, owners]);
  const openItem = useStore(sessionForYouItem);
  return <List phone={phone} scope={scope} openItem={openItem} onOpenAll={onOpenAll} onLeave={onLeave} onReturn={onReturn} />;
}
