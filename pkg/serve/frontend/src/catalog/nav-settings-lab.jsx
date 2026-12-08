import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import {
  Menu, ChevronLeft, ChevronRight, X, Search, Plus, Settings, Zap, ListChecks, Sparkles,
  Cpu, MessagesSquare, Smartphone, Info, Laptop, Tablet, Bell, Volume2, KeyRound, Phone,
  Check, Copy, Archive, PhoneCall, Pencil, Trash2, CircleGauge, QrCode, ArrowUpRight,
} from "lucide-preact";
import "./nav-settings-lab.css";

// nav-settings-lab — ?view=nav-and-settings. Design proposal for task #3061:
// one navigation rule for the phone and the desktop (place / page / sheet /
// viewer), one bottom-sheet chassis that always drags down, and Settings
// regrouped into four places. Nothing here is wired to production: the
// simulator owns its own state and fixtures so the owner can compare "today"
// with the proposal side by side before a line of the real screens changes.

/* ── Fixtures ──────────────────────────────────────────────────────────── */

const OWNERS = [
  { id: "moa", name: "Moa", hue: "#cba6f7", line: "2 working" },
  { id: "winerim", name: "Winerim", hue: "#fab387", line: "1 waits on you", wait: true },
];
const SESSIONS = [
  { id: "s1", name: "Nav & settings lab", project: "moa", state: "working" },
  { id: "s2", name: "Gemini ACP quota row", project: "moa", state: "idle" },
  { id: "s3", name: "Invoice export CSV", project: "winerim", state: "waits", note: "Permission" },
  { id: "s4", name: "Neon index review", project: "infra", state: "idle" },
];
const FORYOU = {
  waiting: [
    { id: "w1", kind: "Question", from: "Winerim · Invoice export CSV", text: "Ship the CSV with semicolons for the Spanish locale?", age: "4m" },
    { id: "w2", kind: "Permission", from: "Moa · Neon index review", text: "Run DROP INDEX on the staging replica", age: "12m" },
  ],
  news: [
    { id: "n1", from: "Moa", text: "PR #224 merged — sidebar long-press menus", age: "1h", unread: true },
    { id: "n2", from: "Winerim", text: "Nightly import recovered after the retry", age: "3h" },
    { id: "n3", from: "Infra", text: "Disk back to 79% after the cleanup", age: "5h" },
  ],
  requests: 13,
};
const EVENTS = [
  { id: "e1", source: "GitHub", title: "PR #226 · review requested", meta: "e-aleixandre/moa", age: "6m" },
  { id: "e2", source: "Sentry", title: "TypeError in invoice-export.ts:88", meta: "winerim-backend · 14 events", age: "22m" },
  { id: "e3", source: "Email", title: "Stripe: payout scheduled", meta: "billing@", age: "1h" },
];
const TASKS = [
  { group: "Waiting on you", rows: [
    { id: "t1", title: "Approve the v0.50 changelog", project: "moa", who: "Moa", age: "2h" },
  ] },
  { group: "Open", rows: [
    { id: "t2", title: "Unify bottom sheets behind one chassis", project: "moa", who: "You", age: "today" },
    { id: "t3", title: "Measure reconnect storms after deploy", project: "moa", who: "Moa", age: "1d" },
    { id: "t4", title: "Semicolon CSV for es-ES exports", project: "winerim", who: "Winerim", age: "2d" },
  ] },
];
const PROVIDERS = [
  { id: "anthropic", name: "Anthropic", hue: "#fab387", value: "2 accounts", meter: 41, meterLabel: "Week 41%" },
  { id: "openai", name: "OpenAI", hue: "#a6e3a1", value: "ChatGPT plan", meter: 12, meterLabel: "Week 12%" },
  { id: "xai", name: "Grok (xAI)", hue: "#89b4fa", value: "Sign in again", attention: true },
  { id: "antigravity", name: "Antigravity (Gemini)", hue: "#f9e2af", value: "Quota 62% left", readOnly: true },
];
const MODEL_ROLES = [
  { id: "summaries", label: "Summaries", hint: "Writes the summary when a chat compacts.", value: "Sonnet 5.5" },
  { id: "dream-read", label: "Dreaming · read", hint: "Reads what changed overnight.", value: "Haiku 5.5" },
  { id: "dream-org", label: "Dreaming · organize", hint: "Writes the book sheets.", value: "Opus 5.5" },
  { id: "calls", label: "Calls", hint: "Does the work during a call.", value: "Sonnet 5.5" },
  { id: "subagents", label: "Subagents may use", hint: "Anything else is refused.", value: "9 of 14" },
];
const MODELS = ["Opus 5.5", "Sonnet 5.5", "Haiku 5.5", "GPT-6.2", "Gemini 3 Pro"];
const DEVICES = [
  { id: "d1", name: "iPhone de Eduardo", icon: Smartphone, meta: "This device" },
  { id: "d2", name: "MacBook Pro", icon: Laptop, meta: "Seen 2 min ago" },
  { id: "d3", name: "iPad", icon: Tablet, meta: "Seen 3 days ago" },
];

// The four places Settings becomes. Each is a page of the Settings place:
// same head, same ‹, same grouped lists.
const SETTINGS_GROUPS = [
  { id: "providers", label: "Providers & Models", icon: Cpu, value: "3 connected · 1 to fix", attention: 1 },
  { id: "conversations", label: "Conversations", icon: MessagesSquare, value: "Compact at 160k" },
  { id: "voice", label: "Voice & Devices", icon: Phone, value: "Automatic · 3 devices" },
  { id: "about", label: "About moa", icon: Info, value: "v0.49.0" },
];
const SETTINGS_TITLES = {
  providers: "Providers & Models",
  conversations: "Conversations",
  voice: "Voice & Devices",
  about: "About moa",
  "model:summaries": "Summaries",
};

/* ── Small hooks ───────────────────────────────────────────────────────── */

function usePresence(open, ms = 280) {
  const [mounted, setMounted] = useState(open);
  const [leaving, setLeaving] = useState(false);
  useEffect(() => {
    if (open) {
      setMounted(true);
      setLeaving(false);
      return undefined;
    }
    if (!mounted) return undefined;
    setLeaving(true);
    const t = setTimeout(() => { setMounted(false); setLeaving(false); }, ms);
    return () => clearTimeout(t);
  }, [open]);
  return { mounted, leaving };
}

// The same thresholds as data/dismiss-gesture.js in production: the direction
// is decided at 10px, and a release closes past 25% (capped at 120px) or on a
// flick faster than 0.4 px/ms.
const DECIDE = 10;
export function shouldDismiss(distance, size, velocity) {
  return distance > Math.min(size * 0.25, 120) || velocity > 0.4;
}

// useDrag — one gesture engine for the three moves the proposal keeps: a sheet
// or viewer dragged DOWN, a page swiped from the LEFT edge, the drawer dragged
// LEFT. Touch goes through non-passive touch listeners (so the page does not
// scroll under a drag), the mouse through pointer events, so the owner can try
// it on a laptop too.
function useDrag(ref, { enabled = true, axis = "y", sign = 1, edge = 0, blocked, onMove, onRelease }) {
  const cb = useRef({});
  cb.current = { blocked, onMove, onRelease, axis, sign, edge, enabled };
  useEffect(() => {
    const el = ref.current;
    if (!el) return undefined;
    let start = null;
    let active = false;
    let samples = [];
    const along = (dx, dy) => (cb.current.axis === "y" ? dy : dx) * cb.current.sign;
    const cross = (dx, dy) => (cb.current.axis === "y" ? dx : dy);
    const begin = (x, y, target) => {
      start = null;
      active = false;
      if (!cb.current.enabled) return;
      if (cb.current.blocked?.(target)) return;
      if (cb.current.edge) {
        const r = el.getBoundingClientRect();
        if (x - r.left > cb.current.edge) return;
      }
      start = { x, y };
      samples = [{ t: performance.now(), v: 0 }];
    };
    const move = (x, y, e) => {
      if (!start) return;
      const dx = x - start.x;
      const dy = y - start.y;
      const a = along(dx, dy);
      if (!active) {
        if (Math.abs(dx) < DECIDE && Math.abs(dy) < DECIDE) {
          if (a > 0 && e.cancelable) e.preventDefault();
          return;
        }
        if (a > 0 && a >= Math.abs(cross(dx, dy))) active = true;
        else { start = null; return; }
      }
      if (e.cancelable) e.preventDefault();
      const d = Math.max(0, a);
      samples.push({ t: performance.now(), v: d });
      if (samples.length > 10) samples.shift();
      cb.current.onMove?.(d);
    };
    const end = () => {
      if (!start) return;
      const wasActive = active;
      start = null;
      active = false;
      if (!wasActive) return;
      const last = samples[samples.length - 1];
      const ref0 = samples.find((s) => last.t - s.t <= 100) || samples[0];
      const dt = Math.max(1, last.t - ref0.t);
      cb.current.onRelease?.(last.v, (last.v - ref0.v) / dt);
    };
    const ts = (e) => { if (e.touches.length === 1) begin(e.touches[0].clientX, e.touches[0].clientY, e.target); };
    const tm = (e) => move(e.touches[0].clientX, e.touches[0].clientY, e);
    const pd = (e) => {
      if (e.pointerType !== "mouse" || e.button !== 0) return;
      begin(e.clientX, e.clientY, e.target);
      const pm = (ev) => move(ev.clientX, ev.clientY, ev);
      const pu = () => { end(); window.removeEventListener("pointermove", pm); window.removeEventListener("pointerup", pu); };
      window.addEventListener("pointermove", pm);
      window.addEventListener("pointerup", pu);
    };
    el.addEventListener("touchstart", ts, { passive: true });
    el.addEventListener("touchmove", tm, { passive: false });
    el.addEventListener("touchend", end);
    el.addEventListener("touchcancel", end);
    el.addEventListener("pointerdown", pd);
    return () => {
      el.removeEventListener("touchstart", ts);
      el.removeEventListener("touchmove", tm);
      el.removeEventListener("touchend", end);
      el.removeEventListener("touchcancel", end);
      el.removeEventListener("pointerdown", pd);
    };
    // Rebound after every render: the element behind `ref` is keyed by the
    // place and page, so it changes on navigation. Nothing re-renders mid-drag
    // (the drag paints the DOM directly), so no gesture is cut short.
  });
}

// A drag must leave the content its own gestures: a scroller that is not at
// its top scrolls back first, and a focused field keeps its caret.
function sheetBlocked(target) {
  const field = target.closest?.("input, textarea, select");
  if (field && document.activeElement === field) return true;
  const scroller = target.closest?.("[data-scroll]");
  return !!(scroller && scroller.scrollTop > 0);
}

/* ── Atoms: the Studio line ────────────────────────────────────────────── */

function IconBtn({ label, onClick, children, dot = false, class: cls = "" }) {
  return (
    <button type="button" class={`nsl-ib ${cls}`} aria-label={label} title={label} onClick={onClick}>
      {children}
      {dot && <i class="nsl-ib-dot" aria-hidden="true" />}
    </button>
  );
}

// PlaceHead — the ONE head of every place and page, phone and desktop.
// lead: "menu" (☰, a place on the phone), "back" (‹, a page), or none.
function PlaceHead({ lead, onLead, leadDot = false, title, sub, actions, desktop = false }) {
  return (
    <header class={`nsl-head${desktop ? " is-desktop" : ""}`}>
      {lead === "menu" && <IconBtn label="Open the sidebar" onClick={onLead} dot={leadDot}><Menu size={20} /></IconBtn>}
      {lead === "back" && <IconBtn label="Back" onClick={onLead} class="is-back"><ChevronLeft size={22} /></IconBtn>}
      <div class={`nsl-head-t${lead ? "" : " is-flush"}`}>
        <span class="nsl-head-title">{title}</span>
        {sub && <span class="nsl-head-sub">{sub}</span>}
      </div>
      <div class="nsl-head-act">{actions}</div>
    </header>
  );
}

function Group({ label, children, foot }) {
  return (
    <section class="nsl-group">
      {label && <h3 class="nsl-group-k">{label}</h3>}
      <div class="nsl-card">{children}</div>
      {foot && <p class="nsl-group-foot">{foot}</p>}
    </section>
  );
}

function Row({ icon: Icon, iconHue, mono, label, hint, value, tone, chevron, onClick, control, meter, danger, accent }) {
  const Tag = onClick ? "button" : "div";
  return (
    <Tag type={onClick ? "button" : undefined} class={`nsl-row${onClick ? " is-tap" : ""}${danger ? " is-danger" : ""}${accent ? " is-accent" : ""}`} onClick={onClick}>
      {Icon && <span class="nsl-row-ico" style={iconHue ? { color: iconHue } : undefined}><Icon size={18} strokeWidth={1.7} /></span>}
      {mono && <span class="nsl-mono" style={{ "--hue": mono.hue }}>{mono.text}</span>}
      <span class="nsl-row-l">
        <span class="nsl-row-label">{label}</span>
        {hint && <span class="nsl-row-hint">{hint}</span>}
        {meter != null && <span class="nsl-meter" aria-hidden="true"><i style={{ width: `${meter}%` }} /></span>}
      </span>
      {value && <span class={`nsl-row-v${tone ? ` is-${tone}` : ""}`}>{value}</span>}
      {control}
      {chevron && <ChevronRight size={16} class="nsl-row-chev" />}
    </Tag>
  );
}

function Switch({ on, onChange, label }) {
  return (
    <button type="button" role="switch" aria-checked={on} aria-label={label} class={`nsl-sw${on ? " is-on" : ""}`} onClick={(e) => { e.stopPropagation(); onChange(!on); }}>
      <i />
    </button>
  );
}

function Count({ n, tone = "quiet" }) {
  if (!n) return null;
  return <span class={`nsl-count is-${tone}`}>{n}</span>;
}

function Dot({ state }) {
  return <i class={`nsl-dot is-${state}`} aria-hidden="true" />;
}

/* ── The unified sheet ─────────────────────────────────────────────────── */

// LabSheet — the proposal's single chassis. On the phone: scrim, grabber, head
// (‹ when it shows a page, title, ✕) and a body that scrolls; the WHOLE sheet
// drags down to close. On the desktop the same head in a centred dialog.
// `chassis` reproduces what production does TODAY for the comparison:
//   "unified"   the proposal
//   "fakegrab"  a grabber that does not drag (palette, event decision)
//   "nograb"    a bottom sheet with no grabber and no drag (Settings, row actions)
//   "centered"  the generic <Sheet>: a centred modal on the phone (rewind, pairing…)
function LabSheet({ open, onClose, onBack, title, chassis = "unified", desktop = false, dragPreview = 0, children }) {
  const { mounted, leaving } = usePresence(open);
  const sheetRef = useRef(null);
  const scrimRef = useRef(null);
  const draggable = !desktop && chassis === "unified";

  const paint = (d, animate) => {
    const s = sheetRef.current;
    const v = scrimRef.current;
    if (!s) return;
    const h = s.offsetHeight || 1;
    s.style.transition = animate ? "transform 260ms cubic-bezier(.2,.8,.2,1)" : "none";
    s.style.transform = d ? `translateY(${d}px)` : "";
    if (v) {
      v.style.transition = animate ? "opacity 260ms ease" : "none";
      v.style.opacity = String(Math.max(0, 1 - d / h));
    }
  };
  useDrag(sheetRef, {
    enabled: draggable,
    axis: "y",
    sign: 1,
    blocked: sheetBlocked,
    onMove: (d) => paint(d, false),
    onRelease: (d, v) => {
      const h = sheetRef.current?.offsetHeight || 1;
      if (shouldDismiss(d, h, v)) {
        paint(h, true);
        setTimeout(() => onClose?.(), 240);
      } else {
        paint(0, true);
      }
    },
  });
  useLayoutEffect(() => {
    if (mounted && !leaving && sheetRef.current) {
      sheetRef.current.style.transform = dragPreview ? `translateY(${dragPreview}px)` : "";
      sheetRef.current.style.transition = "";
      if (scrimRef.current) {
        scrimRef.current.style.opacity = dragPreview ? String(1 - dragPreview / (sheetRef.current.offsetHeight || 1)) : "";
        scrimRef.current.style.transition = "";
      }
    }
  }, [mounted, leaving, open, dragPreview]);

  if (!mounted) return null;
  const cls = desktop ? "is-desktop" : `is-${chassis}`;
  const grab = !desktop && (chassis === "unified" || chassis === "fakegrab");
  return (
    <div class={`nsl-sheet-layer ${cls}${leaving ? " is-leaving" : ""}`}>
      <div class="nsl-scrim" ref={scrimRef} onClick={() => onClose?.()} />
      <div class="nsl-sheet" ref={sheetRef} role="dialog" aria-modal="true" aria-label={typeof title === "string" ? title : "Sheet"}>
        {grab && <span class="nsl-grab" aria-hidden="true" />}
        {(title || chassis !== "nograb") && (
          <div class="nsl-sheet-head">
            {onBack && <IconBtn label="Back" onClick={onBack} class="is-back"><ChevronLeft size={22} /></IconBtn>}
            <span class={`nsl-sheet-title${onBack ? "" : " is-root"}`}>{title}</span>
            <IconBtn label="Close" onClick={onClose}><X size={18} /></IconBtn>
          </div>
        )}
        <div class="nsl-sheet-body" data-scroll>{children}</div>
      </div>
    </div>
  );
}

/* ── Sheet contents ────────────────────────────────────────────────────── */

const SHEETS = {
  session: { title: "Nav & settings lab", today: "unified", where: "MobileSheet bare · MobileConversationScreen.jsx:398" },
  model: { title: "Model", today: "unified", where: "PickerSheet · MobileStatusLine.jsx:124" },
  actions: { title: "Invoice export CSV", today: "nograb", where: "generic Sheet (rs-sheet) · Sidebar.jsx:335" },
  palette: { title: "Search", today: "fakegrab", where: "CommandPalette.jsx:1325 (.grab without drag)" },
  decide: { title: "Route this event", today: "fakegrab", where: "InboxView.jsx:531 (.zi-grab without drag)" },
  rewind: { title: "Rewind", today: "centered", where: "generic Sheet · RewindTimeline.jsx:84" },
  foryou: { title: "For you · this session", today: "unified", where: "MobileSheet · SessionForYou.jsx:62" },
};

function SheetContent({ id, page, setPage, onClose }) {
  if (id === "session") {
    if (page === "model") return <SheetContent id="model" onClose={() => setPage(null)} />;
    if (page === "artifacts") {
      return (
        <div class="nsl-sheet-pad">
          <Group>
            {["ARQUITECTURA.md", "phone-settings-root.png", "nav-settings-lab.jsx"].map((f) => <Row key={f} label={f} hint="Today" chevron onClick={() => {}} />)}
          </Group>
        </div>
      );
    }
    if (page === "usage") {
      return (
        <div class="nsl-sheet-pad">
          <Group label="This session">
            <Row label="Context" value="61k of 200k" meter={31} />
            <Row label="Cache hit" value="97%" />
            <Row label="Spent" value="$1.84" />
          </Group>
        </div>
      );
    }
    return (
      <div class="nsl-sheet-pad">
        <Group>
          <Row icon={CircleGauge} label="Usage" value="61k · $1.84" chevron onClick={() => setPage("usage")} />
          <Row icon={Sparkles} label="Artifacts" value="3" chevron onClick={() => setPage("artifacts")} />
          <Row icon={Cpu} label="Model" value="Sonnet 5.5 · medium" chevron onClick={() => setPage("model")} />
        </Group>
        <Group>
          <Row icon={Pencil} label="Rename" onClick={onClose} />
          <Row icon={Copy} label="Copy ID" value="5a2e…91" onClick={onClose} />
          <Row icon={Archive} label="Close session" danger onClick={onClose} />
        </Group>
      </div>
    );
  }
  if (id === "model") {
    return (
      <div class="nsl-sheet-pad">
        <Group label="Anthropic">
          {["Opus 5.5", "Sonnet 5.5", "Haiku 5.5"].map((m) => (
            <Row key={m} label={m} control={m === "Sonnet 5.5" ? <Check size={18} class="nsl-check" /> : null} onClick={onClose} />
          ))}
        </Group>
        <Group label="Thinking">
          <div class="nsl-seg" role="radiogroup" aria-label="Thinking">
            {["low", "medium", "high"].map((t) => <button key={t} type="button" class={t === "medium" ? "is-on" : ""}>{t}</button>)}
          </div>
        </Group>
      </div>
    );
  }
  if (id === "actions") {
    return (
      <div class="nsl-sheet-pad">
        <Group>
          <Row icon={PhoneCall} label="Call" onClick={onClose} />
          <Row icon={Copy} label="Copy ID" onClick={onClose} />
          <Row icon={Archive} label="Close" onClick={onClose} />
          <Row icon={Trash2} label="Delete…" danger onClick={onClose} />
        </Group>
      </div>
    );
  }
  if (id === "palette") {
    return (
      <div class="nsl-sheet-pad">
        <label class="nsl-search">
          <Search size={16} />
          <input type="text" placeholder="Search sessions, projects, actions" readOnly aria-label="Search" />
        </label>
        <Group label="Recent">
          {SESSIONS.slice(0, 3).map((s) => <Row key={s.id} label={s.name} hint={s.project} onClick={onClose} />)}
        </Group>
      </div>
    );
  }
  if (id === "decide") {
    if (page === "confirm") {
      return (
        <div class="nsl-sheet-pad">
          <p class="nsl-lede">Winerim gets the Sentry error with its stack trace and starts on it now.</p>
          <div class="nsl-actions">
            <button type="button" class="nsl-btn is-primary" onClick={onClose}>Send to Winerim</button>
            <button type="button" class="nsl-btn is-quiet" onClick={() => setPage(null)}>Choose another</button>
          </div>
        </div>
      );
    }
    return (
      <div class="nsl-sheet-pad">
        <p class="nsl-lede">TypeError in invoice-export.ts:88 · 14 events</p>
        <Group label="Send to">
          {OWNERS.map((o) => <Row key={o.id} mono={{ hue: o.hue, text: o.name[0] }} label={o.name} hint={o.line} chevron onClick={() => setPage("confirm")} />)}
          <Row icon={Plus} label="A new session" chevron onClick={() => setPage("confirm")} />
        </Group>
        <Group>
          <Row label="Ignore" onClick={onClose} />
          <Row label="Ignore everything from Sentry" danger onClick={onClose} />
        </Group>
      </div>
    );
  }
  if (id === "rewind") {
    return (
      <div class="nsl-sheet-pad">
        <Group label="Your messages">
          {["Prepare the lab view", "Add the settings pages", "Take the captures"].map((t, i) => <Row key={t} label={t} value={`${3 - i}h`} onClick={onClose} />)}
        </Group>
      </div>
    );
  }
  if (id === "foryou") {
    return (
      <div class="nsl-sheet-pad">
        <Group label="Waiting on you">
          <Row label="Ship the CSV with semicolons?" hint="Question · 4m" chevron onClick={onClose} />
        </Group>
        <button type="button" class="nsl-link" onClick={onClose}>See everything in For you</button>
      </div>
    );
  }
  return null;
}

const SHEET_PAGE_TITLES = { usage: "Usage", artifacts: "Artifacts", model: "Model", confirm: "Send to Winerim" };

/* ── Places ────────────────────────────────────────────────────────────── */

function ForYouBody({ desktop }) {
  return (
    <div class={`nsl-scroll${desktop ? " is-desktop" : ""}`} data-scroll>
      <Group label="Waiting on you">
        {FORYOU.waiting.map((w) => (
          <Row key={w.id} label={w.text} hint={`${w.kind} · ${w.from}`} value={w.age} tone="wait" chevron onClick={() => {}} />
        ))}
      </Group>
      <Group label="News">
        {FORYOU.news.map((n) => (
          <Row key={n.id} label={n.text} hint={n.from} value={n.age} tone={n.unread ? "accent" : null} />
        ))}
      </Group>
      <Group>
        <Row label={`Requests · ${FORYOU.requests}`} hint="moa 6 · winerim 5 · infra 2" chevron onClick={() => {}} />
      </Group>
    </div>
  );
}

function EventsBody({ desktop, onDecide }) {
  return (
    <div class={`nsl-scroll${desktop ? " is-desktop" : ""}`} data-scroll>
      <Group label="New · 3">
        {EVENTS.map((e) => (
          <Row key={e.id} icon={Zap} iconHue="var(--zl-peach)" label={e.title} hint={`${e.source} · ${e.meta}`} value={e.age} chevron onClick={() => onDecide(e)} />
        ))}
      </Group>
      <p class="nsl-note">Tap an event to send it to an owner or a new session.</p>
    </div>
  );
}

function TasksBody({ desktop, onOpen }) {
  return (
    <div class={`nsl-scroll${desktop ? " is-desktop" : ""}`} data-scroll>
      <div class="nsl-chips" role="group" aria-label="Filter">
        <button type="button" class="is-on">All</button><button type="button">moa</button><button type="button">winerim</button>
      </div>
      {TASKS.map((g) => (
        <Group key={g.group} label={g.group}>
          {g.rows.map((t) => <Row key={t.id} label={t.title} hint={`${t.project} · ${t.who}`} value={t.age} tone={g.group === "Waiting on you" ? "wait" : null} chevron onClick={() => onOpen(t)} />)}
        </Group>
      ))}
    </div>
  );
}

function TaskDetail({ desktop }) {
  const t = TASKS[1].rows[0];
  return (
    <div class={`nsl-scroll${desktop ? " is-desktop" : ""}`} data-scroll>
      <h2 class="nsl-h2">{t.title}</h2>
      <p class="nsl-note is-left">moa · created by you today</p>
      <Group>
        <Row label="Status" value="Open" chevron onClick={() => {}} />
        <Row label="Assigned to" value="Moa" chevron onClick={() => {}} />
        <Row label="Due" value="Fri 11 Dec" chevron onClick={() => {}} />
      </Group>
      <Group label="Details">
        <p class="nsl-card-text">Every phone sheet uses the MobileSheet chassis: grabber, drag down from anywhere, ✕, ‹ for pages.</p>
      </Group>
    </div>
  );
}

function ConversationBody({ onTitle, onModel, onForYou }) {
  return (
    <>
      <div class="nsl-scroll nsl-chat" data-scroll>
        <div class="nsl-msg is-user">Can you put the nav proposal in the Lab before we touch production?</div>
        <div class="nsl-msg">Yes. One rule: the sidebar opens <b>places</b>, a place opens <b>pages</b>, and everything that acts on what you are looking at is a <b>sheet</b> that drags down.</div>
        <div class="nsl-tool"><Dot state="working" /> Writing nav-settings-lab.jsx</div>
      </div>
      <div class="nsl-composer">
        <div class="nsl-status">
          <button type="button" onClick={onModel}>Sonnet 5.5 · medium</button>
          <span>61k</span>
        </div>
        <div class="nsl-input">Message moa…</div>
      </div>
    </>
  );
}

/* ── Settings (the new taxonomy) ───────────────────────────────────────── */

function useSettingsState() {
  const [sw, setSw] = useState({ sound: true, push: true, owners: true, sessions: true, subagents: false });
  return [sw, (k, v) => setSw((s) => ({ ...s, [k]: v }))];
}

function SettingsRoot({ go }) {
  return (
    <>
      <button type="button" class="nsl-banner" onClick={() => go("providers")}>
        <span class="nsl-banner-dot" aria-hidden="true" />
        <span class="nsl-banner-t"><b>Grok needs you to sign in again.</b> Calls and chats on Grok fail until you do.</span>
        <span class="nsl-banner-a">Fix</span>
      </button>
      <Group>
        {SETTINGS_GROUPS.slice(0, 3).map((g) => (
          <Row key={g.id} icon={g.icon} label={g.label} value={g.value} tone={g.attention ? "wait" : null} chevron onClick={() => go(g.id)} />
        ))}
      </Group>
      <Group>
        <Row icon={Info} label="About moa" value="v0.49.0" chevron onClick={() => go("about")} />
      </Group>
    </>
  );
}

function ProvidersPage({ go }) {
  return (
    <>
      <Group label="Sign-ins" foot="Each chat uses the first account with quota left.">
        {PROVIDERS.map((p) => (
          <Row
            key={p.id}
            mono={{ hue: p.hue, text: p.name[0] }}
            label={p.name}
            hint={p.meterLabel || (p.readOnly ? "Read only" : null)}
            meter={p.meter}
            value={p.value}
            tone={p.attention ? "wait" : null}
            chevron
            onClick={() => {}}
          />
        ))}
        <Row icon={Plus} label="Add an API key" accent onClick={() => {}} />
      </Group>
      <Group label="Models by role" foot="Chats pick their own model. These are the ones moa uses on its own.">
        {MODEL_ROLES.map((r) => <Row key={r.id} label={r.label} hint={r.hint} value={r.value} chevron onClick={() => go("model:summaries")} />)}
      </Group>
    </>
  );
}

function ModelPickPage() {
  const [pick, setPick] = useState("Sonnet 5.5");
  return (
    <Group foot="Used when a chat compacts. A faster model keeps compaction short.">
      {MODELS.map((m) => <Row key={m} label={m} onClick={() => setPick(m)} control={pick === m ? <Check size={18} class="nsl-check" /> : null} />)}
    </Group>
  );
}

function VoicePage({ sw, set }) {
  return (
    <>
      <Group label="Calls">
        <Row label="Call with" value="Automatic" chevron onClick={() => {}} />
        <Row label="If the plan fails" value="Ask first" chevron onClick={() => {}} />
        <Row label="Owners may call" value="09:00–22:00" chevron onClick={() => {}} />
        <Row label="Recent calls" value="4 today" chevron onClick={() => {}} />
      </Group>
      <Group label="This iPhone">
        <Row icon={Volume2} label="Sound" hint="A chime when a session needs you." control={<Switch on={sw.sound} onChange={(v) => set("sound", v)} label="Sound" />} />
        <Row icon={Bell} label="Notifications" hint="Questions, permissions and failures." control={<Switch on={sw.push} onChange={(v) => set("push", v)} label="Notifications on this iPhone" />} />
        <Row icon={KeyRound} label="Saved passwords" value="3" chevron onClick={() => {}} />
      </Group>
      <Group label="Paired devices">
        {DEVICES.map((d) => <Row key={d.id} icon={d.icon} label={d.name} hint={d.meta} chevron onClick={() => {}} />)}
        <Row icon={QrCode} label="Pair a device" accent onClick={() => {}} />
      </Group>
    </>
  );
}

function ConversationsPage({ sw, set }) {
  return (
    <>
      <Group label="Compaction">
        <Row label="Compact at" value="160k tokens" chevron onClick={() => {}} />
        <Row label="Before the limit" value="Tell the agent" chevron onClick={() => {}} />
      </Group>
      <Group label="Keep ready" foot="Keeps idle chats warm so the next message is cheaper. Today: $0.42 spent · $3.10 saved.">
        <Row label="Owners" control={<Switch on={sw.owners} onChange={(v) => set("owners", v)} label="Keep owners ready" />} />
        <Row label="Sessions" control={<Switch on={sw.sessions} onChange={(v) => set("sessions", v)} label="Keep sessions ready" />} />
        <Row label="Subagents waiting on a tool" control={<Switch on={sw.subagents} onChange={(v) => set("subagents", v)} label="Keep subagents ready" />} />
      </Group>
    </>
  );
}

function AboutPage() {
  return (
    <>
      <Group>
        <Row label="Version" value="v0.49.0-212-g71b1e18d" />
        <Row label="Latest release" value="v0.49.0" />
        <Row icon={ArrowUpRight} label="Release notes" accent onClick={() => {}} />
      </Group>
    </>
  );
}

function SettingsPage({ page, go }) {
  const [sw, set] = useSettingsState();
  if (!page) return <SettingsRoot go={go} />;
  if (page === "providers") return <ProvidersPage go={go} />;
  if (page === "model:summaries") return <ModelPickPage />;
  if (page === "voice") return <VoicePage sw={sw} set={set} />;
  if (page === "conversations") return <ConversationsPage sw={sw} set={set} />;
  return <AboutPage />;
}

// Settings TODAY (GlobalSettings.jsx:1338-1481): one list of eight sections
// in one sheet. Reproduced for the comparison only.
function SettingsToday() {
  const sec = (k, rows) => (
    <div class="nsl-old-sec"><span class="nsl-old-k">{k}</span>{rows.map(([l, v]) => <div class="nsl-old-row" key={l}><span>{l}</span><em>{v}</em></div>)}</div>
  );
  return (
    <div class="nsl-old">
      {sec("Context", [["Before compacting", "160k"], ["Before the limit", "Tell the agent"], ["Summarize with", "Sonnet 5.5"]])}
      {sec("Notifications", [["Sound", "On"], ["On this device", "On"]])}
      {sec("Voice", [["Calls", "Automatic"]])}
      {sec("Subagents", [["Models they may use", "9 of 14"]])}
      {sec("Dreaming", [["Read with", "Haiku 5.5"], ["Organize with", "Opus 5.5"]])}
      {sec("Cache keep-alive", [["Owners", "On"], ["Sessions", "On"], ["Subagents", "Off"], ["Spent today", "$0.42"], ["Saved today", "$3.10"]])}
      {sec("Access", [["Providers", "1 to fix"], ["Devices", "3"], ["Saved passwords", "3"]])}
    </div>
  );
}

/* ── The sidebar (one component, two densities) ───────────────────────── */

function Doors({ place, onPlace }) {
  const door = (id, Icon, label, n, tone) => (
    <button type="button" class={place === id ? "is-on" : ""} aria-current={place === id ? "page" : undefined} onClick={() => onPlace(id)}>
      <Icon size={15} strokeWidth={1.8} />{label}<Count n={n} tone={tone} />
    </button>
  );
  return (
    <nav class="nsl-doors" aria-label="Places">
      {door("foryou", Sparkles, "For you", 2, "wait")}
      {door("events", Zap, "Events", 3, "wait")}
      {door("tasks", ListChecks, "Tasks", 5, "quiet")}
    </nav>
  );
}

function SideList({ place, active, onSession, onLongPress, desktop, eventsInline }) {
  const holdRef = useRef(null);
  const press = (s) => ({
    onPointerDown: () => { holdRef.current = setTimeout(() => { holdRef.current = "fired"; onLongPress?.(s); }, 450); },
    onPointerUp: () => { if (holdRef.current !== "fired") clearTimeout(holdRef.current); },
    onPointerLeave: () => { if (holdRef.current !== "fired") clearTimeout(holdRef.current); },
    onClick: (e) => { if (holdRef.current === "fired") { holdRef.current = null; e.preventDefault(); return; } onSession(s); },
  });
  if (eventsInline) {
    return (
      <div class="nsl-side-list" data-scroll>
        <div class="nsl-side-k">Events · inline in the sidebar today</div>
        {EVENTS.map((e) => <div key={e.id} class="nsl-side-row"><Zap size={14} /><span class="nsl-side-n">{e.title}</span></div>)}
      </div>
    );
  }
  return (
    <div class="nsl-side-list" data-scroll>
      <div class="nsl-side-k">Owners</div>
      {OWNERS.map((o) => (
        <button type="button" key={o.id} class="nsl-side-row is-owner" {...press(o)}>
          <span class="nsl-face" style={{ "--hue": o.hue }}>{o.name[0]}</span>
          <span class="nsl-side-n">{o.name}<em class={o.wait ? "is-wait" : ""}>{o.line}</em></span>
        </button>
      ))}
      <div class="nsl-side-k">Sessions</div>
      {SESSIONS.map((s) => (
        <button type="button" key={s.id} class={`nsl-side-row${place === "conversation" && active === s.id ? " is-on" : ""}`} {...press(s)}>
          <Dot state={s.state} />
          <span class="nsl-side-n">{s.name}<em class={s.state === "waits" ? "is-wait" : ""}>{s.state === "waits" ? "Waits on you" : s.project}</em></span>
        </button>
      ))}
      {!desktop && <p class="nsl-side-hint">Hold a row for its actions.</p>}
    </div>
  );
}

function SidebarBody({ place, active, onPlace, onSession, onSearch, onLongPress, desktop, eventsInline }) {
  return (
    <div class={`nsl-side${desktop ? " is-desktop" : ""}`}>
      <div class="nsl-side-head">
        <span class="nsl-side-title">moa</span>
        <IconBtn label="Search" onClick={onSearch}><Search size={18} /></IconBtn>
        <IconBtn label="New session" onClick={onSearch}><Plus size={18} /></IconBtn>
      </div>
      <Doors place={place} onPlace={onPlace} />
      <SideList place={place} active={active} onSession={onSession} onLongPress={onLongPress} desktop={desktop} eventsInline={eventsInline} />
      <div class="nsl-side-foot">
        <button type="button" class={`nsl-side-set${place === "settings" ? " is-on" : ""}`} onClick={() => onPlace("settings")}>
          <Settings size={16} /> Settings <i class="nsl-ib-dot is-inline" aria-hidden="true" />
        </button>
        <span class="nsl-side-ver">v0.49.0</span>
      </div>
    </div>
  );
}

/* ── Phone simulator ───────────────────────────────────────────────────── */

const PLACE_TITLES = { foryou: "For you", events: "Events", tasks: "Tasks", settings: "Settings" };

function parsePath(path) {
  return path ? path.split("/").filter(Boolean) : [];
}

export function PhoneSim({ mode = "proposal", lead = "menu", initial = {} }) {
  const today = mode === "today";
  const [place, setPlace] = useState(initial.place || "conversation");
  const [pages, setPages] = useState({ settings: parsePath(initial.settings), tasks: parsePath(initial.tasks) });
  const [drawer, setDrawer] = useState(!!initial.drawer);
  const [sheet, setSheet] = useState(initial.sheet ? { id: initial.sheet, page: initial.sheetPage || null } : null);
  const [enter, setEnter] = useState(0);
  const [pushedFrom, setPushedFrom] = useState(today && initial.place && initial.place !== "conversation");
  const pageRef = useRef(null);
  const drawerRef = useRef(null);
  const screenRef = useRef(null);

  // The parent can reset the simulator (mode switch) by remounting it.
  const stack = pages[place] || [];
  const top = stack[stack.length - 1] || null;
  const pushPage = (p) => setPages((s) => ({ ...s, [place]: [...(s[place] || []), p] }));
  const popPage = () => setPages((s) => ({ ...s, [place]: (s[place] || []).slice(0, -1) }));

  const goPlace = (p) => {
    if (today) {
      // Today: the drawer runs its whole exit FIRST (SessionDrawer onClosed),
      // then the next thing starts — two motions, and Settings is a sheet.
      setDrawer(false);
      setTimeout(() => {
        if (p === "settings") { setSheet({ id: "settings-today", page: null }); return; }
        setPlace(p);
        setPushedFrom(true);
        setEnter((k) => k + 1);
      }, 300);
      return;
    }
    // Proposal: the place is swapped UNDER the drawer and the drawer slides
    // away revealing it — one motion, the same for all four doors.
    setPlace(p);
    setEnter((k) => k + 1);
    setDrawer(false);
  };
  const goSession = () => { setPlace("conversation"); setPushedFrom(false); setEnter((k) => k + 1); setDrawer(false); };
  const openSheet = (id, page = null) => setSheet({ id, page });

  // Escape: one step, top layer first.
  useEffect(() => {
    const onKey = (e) => {
      if (e.key !== "Escape" || screenRef.current?.dataset.active !== "1") return;
      if (sheet) { sheet.page ? setSheet({ ...sheet, page: null }) : setSheet(null); return; }
      if (drawer) { setDrawer(false); return; }
      if (top) popPage();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  });

  // Page: edge swipe back. Drawer: drag left to close.
  useDrag(pageRef, {
    enabled: !!top,
    axis: "x", sign: 1, edge: 28,
    onMove: (d) => { const el = pageRef.current; if (el) { el.style.transition = "none"; el.style.transform = `translateX(${d}px)`; } },
    onRelease: (d, v) => {
      const el = pageRef.current;
      const w = el?.offsetWidth || 390;
      if (!el) return;
      el.style.transition = "transform 240ms cubic-bezier(.2,.8,.2,1)";
      if (d > w * 0.33 || v > 0.4) { el.style.transform = `translateX(${w}px)`; setTimeout(() => { el.style.transform = ""; el.style.transition = ""; popPage(); }, 230); }
      else el.style.transform = "";
    },
  });
  useDrag(drawerRef, {
    enabled: drawer,
    axis: "x", sign: -1,
    onMove: (d) => { const el = drawerRef.current?.querySelector(".nsl-drawer"); if (el) { el.style.transition = "none"; el.style.transform = `translateX(${-d}px)`; } },
    onRelease: (d, v) => {
      const el = drawerRef.current?.querySelector(".nsl-drawer");
      if (!el) return;
      el.style.transition = "";
      el.style.transform = "";
      if (shouldDismiss(d, el.offsetWidth, v)) setDrawer(false);
    },
  });

  const placeLead = top ? "back" : place === "conversation" ? "menu" : today || lead === "back" ? "back" : "menu";
  const isPush = !!top || (today && pushedFrom && place !== "conversation");
  const onLead = () => {
    if (top) return popPage();
    if (placeLead === "menu") return setDrawer(true);
    // ‹ on a place root (today, or the "back" variant): to the conversation.
    setPlace("conversation"); setPushedFrom(false);
  };

  let head;
  let body;
  if (place === "conversation") {
    head = (
      <PlaceHead
        lead="menu" leadDot onLead={() => setDrawer(true)}
        title={<button type="button" class="nsl-title-btn" onClick={() => openSheet("session")}>Nav &amp; settings lab</button>}
        sub="moa · working"
        actions={<button type="button" class="nsl-cap is-wait" onClick={() => openSheet("foryou")} aria-label="For you in this session, 1 waiting"><Sparkles size={14} />1</button>}
      />
    );
    body = <ConversationBody onTitle={() => openSheet("session")} onModel={() => openSheet("model")} />;
  } else if (place === "foryou") {
    head = <PlaceHead lead={placeLead} onLead={onLead} title="For you" actions={<button type="button" class="nsl-textbtn">Mark all read</button>} />;
    body = <ForYouBody />;
  } else if (place === "events") {
    head = <PlaceHead lead={placeLead} onLead={onLead} title="Events" />;
    body = <EventsBody onDecide={() => openSheet("decide")} />;
  } else if (place === "tasks") {
    head = top
      ? <PlaceHead lead="back" onLead={popPage} title="Task" actions={<IconBtn label="More"><span class="nsl-more">⋯</span></IconBtn>} />
      : <PlaceHead lead={placeLead} onLead={onLead} title="Tasks" actions={<IconBtn label="New task"><Plus size={20} /></IconBtn>} />;
    body = top ? <TaskDetail /> : <TasksBody onOpen={() => pushPage("t2")} />;
  } else if (place === "settings") {
    head = top
      ? <PlaceHead lead="back" onLead={popPage} title={SETTINGS_TITLES[top]} />
      : <PlaceHead lead={placeLead} onLead={onLead} title="Settings" />;
    body = <div class="nsl-scroll" data-scroll><SettingsPage page={top} go={pushPage} /></div>;
  }

  const sheetMeta = sheet && (sheet.id === "settings-today" ? { title: "Settings", today: "nograb" } : SHEETS[sheet.id]);
  const chassis = today && sheetMeta ? sheetMeta.today : "unified";
  const sheetTitle = sheet && (sheet.page ? SHEET_PAGE_TITLES[sheet.page] : sheetMeta?.title);

  return (
    <div
      class={`nsl-phone${today ? " is-today" : ""}`}
      ref={screenRef}
      onPointerDown={() => { document.querySelectorAll("[data-active]").forEach((n) => { n.dataset.active = "0"; }); screenRef.current.dataset.active = "1"; }}
      data-active="0"
    >
      <div class="nsl-status-bar" aria-hidden="true"><span>9:41</span><span class="nsl-sb-r">● ● ▮</span></div>
      <div class="nsl-screen">
        <div
          key={`${place}-${enter}-${top || "root"}`}
          ref={pageRef}
          class={`nsl-place${isPush ? " is-push" : enter ? " is-enter" : ""}`}
        >
          {head}
          {body}
        </div>
        <PhoneDrawer refEl={drawerRef} open={drawer} onClose={() => setDrawer(false)}>
          <SidebarBody
            place={place}
            active="s1"
            onPlace={goPlace}
            onSession={goSession}
            onSearch={() => { setDrawer(false); setTimeout(() => openSheet("palette"), today ? 300 : 0); }}
            onLongPress={() => openSheet("actions")}
          />
        </PhoneDrawer>
        <LabSheet
          open={!!sheet}
          onClose={() => setSheet(null)}
          onBack={sheet?.page ? () => setSheet({ ...sheet, page: null }) : null}
          title={sheetTitle}
          chassis={chassis}
          dragPreview={initial.drag || 0}
        >
          {sheet?.id === "settings-today"
            ? <SettingsToday />
            : sheet && <SheetContent id={sheet.id} page={sheet.page} setPage={(p) => setSheet({ ...sheet, page: p })} onClose={() => setSheet(null)} />}
        </LabSheet>
      </div>
      <div class="nsl-home" aria-hidden="true" />
    </div>
  );
}

function PhoneDrawer({ open, onClose, refEl, children }) {
  const { mounted, leaving } = usePresence(open, 300);
  if (!mounted) return null;
  return (
    <div class={`nsl-drawer-layer${leaving ? " is-leaving" : ""}`} ref={refEl}>
      <div class="nsl-scrim" onClick={onClose} />
      <div class="nsl-drawer" role="dialog" aria-label="Sidebar">{children}</div>
    </div>
  );
}

/* ── Desktop simulator ─────────────────────────────────────────────────── */

export function DesktopSim({ mode = "proposal", initial = {} }) {
  const today = mode === "today";
  // Today, Events and Settings are not places on the desktop: Events fills
  // the sidebar's list and Settings is a modal over the conversation.
  const todayOverlay = today && (initial.place === "events" || initial.place === "settings");
  const [place, setPlace] = useState(todayOverlay ? "conversation" : initial.place || "conversation");
  const [eventsInline, setEventsInline] = useState(today && initial.place === "events");
  const [settingsModal, setSettingsModal] = useState(today && initial.place === "settings");
  const [setPageId, setSetPageId] = useState(initial.settings || "providers");
  const [sub, setSub] = useState(null);
  const [sheet, setSheet] = useState(initial.sheet ? { id: initial.sheet, page: initial.sheetPage || null } : null);
  const [taskOpen, setTaskOpen] = useState(!!initial.tasks);
  const [enter, setEnter] = useState(0);
  const rootRef = useRef(null);
  const prevPlace = useRef("conversation");

  const goPlace = (p) => {
    if (today) {
      if (p === "events") { setEventsInline((v) => !v); return; }
      if (p === "settings") { setSettingsModal(true); return; }
      setEventsInline(false);
    }
    if (p !== place) prevPlace.current = place;
    setPlace(p);
    setEnter((k) => k + 1);
  };
  useEffect(() => {
    const onKey = (e) => {
      if (e.key !== "Escape" || rootRef.current?.dataset.active !== "1") return;
      if (sheet) { sheet.page ? setSheet({ ...sheet, page: null }) : setSheet(null); return; }
      if (settingsModal) { setSettingsModal(false); return; }
      if (sub) { setSub(null); return; }
      if (taskOpen) { setTaskOpen(false); return; }
      if (place !== "conversation") { setPlace(prevPlace.current); setEnter((k) => k + 1); }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  });

  let main;
  if (place === "conversation") {
    main = (
      <>
        <PlaceHead
          desktop
          title={<button type="button" class="nsl-title-btn" onClick={() => setSheet({ id: "session", page: null })}>Nav &amp; settings lab</button>}
          sub="moa · working"
          actions={<button type="button" class="nsl-cap is-wait" onClick={() => setSheet({ id: "foryou", page: null })}><Sparkles size={14} />1</button>}
        />
        <div class="nsl-desk-col"><ConversationBody onModel={() => setSheet({ id: "model", page: null })} /></div>
      </>
    );
  } else if (place === "foryou") {
    main = <><PlaceHead desktop title="For you" actions={<button type="button" class="nsl-textbtn">Mark all read</button>} /><div class="nsl-desk-col"><ForYouBody desktop /></div></>;
  } else if (place === "events") {
    main = <><PlaceHead desktop title="Events" /><div class="nsl-desk-col"><EventsBody desktop onDecide={() => setSheet({ id: "decide", page: null })} /></div></>;
  } else if (place === "tasks") {
    main = (
      <>
        <PlaceHead desktop title="Tasks" actions={<IconBtn label="New task"><Plus size={18} /></IconBtn>} />
        <div class="nsl-desk-split">
          <div class="nsl-desk-pane"><TasksBody desktop onOpen={() => setTaskOpen(true)} /></div>
          <div class="nsl-desk-pane is-detail">
            {taskOpen ? <TaskDetail desktop /> : <p class="nsl-note">Choose a task.</p>}
          </div>
        </div>
      </>
    );
  } else if (place === "settings") {
    const page = sub || setPageId;
    main = (
      <>
        <PlaceHead
          desktop
          lead={sub ? "back" : null}
          onLead={() => setSub(null)}
          title={sub ? SETTINGS_TITLES[sub] : "Settings"}
          sub={sub ? SETTINGS_TITLES[setPageId] : null}
        />
        <div class="nsl-set-desk">
          <nav class="nsl-set-nav" aria-label="Settings">
            {SETTINGS_GROUPS.map((g) => (
              <button type="button" key={g.id} class={setPageId === g.id ? "is-on" : ""} onClick={() => { setSetPageId(g.id); setSub(null); }}>
                <g.icon size={16} strokeWidth={1.8} />{g.label}{g.attention ? <i class="nsl-ib-dot is-inline is-wait" /> : null}
              </button>
            ))}
          </nav>
          <div class="nsl-set-content" data-scroll>
            {!sub && setPageId === "providers" && (
              <button type="button" class="nsl-banner" onClick={() => {}}>
                <span class="nsl-banner-dot" aria-hidden="true" />
                <span class="nsl-banner-t"><b>Grok needs you to sign in again.</b> Calls and chats on Grok fail until you do.</span>
                <span class="nsl-banner-a">Sign in</span>
              </button>
            )}
            <SettingsPage page={page} go={(p) => setSub(p)} />
          </div>
        </div>
      </>
    );
  }

  const sheetMeta = sheet && SHEETS[sheet.id];
  return (
    <div
      class={`nsl-desk${today ? " is-today" : ""}`}
      ref={rootRef}
      data-active="0"
      onPointerDown={() => { document.querySelectorAll("[data-active]").forEach((n) => { n.dataset.active = "0"; }); rootRef.current.dataset.active = "1"; }}
    >
      <aside class="nsl-desk-side">
        <SidebarBody
          desktop
          place={today && eventsInline ? "events" : place}
          active="s1"
          onPlace={goPlace}
          onSession={() => { setPlace("conversation"); setEnter((k) => k + 1); }}
          onSearch={() => setSheet({ id: "palette", page: null })}
          onLongPress={() => setSheet({ id: "actions", page: null })}
          eventsInline={today && eventsInline}
        />
      </aside>
      <main class="nsl-desk-main" key={`${place}-${enter}`}>{main}</main>
      {settingsModal && (
        <div class="nsl-sheet-layer is-desktop">
          <div class="nsl-scrim" onClick={() => setSettingsModal(false)} />
          <div class="nsl-sheet is-narrow" role="dialog" aria-label="Settings">
            <div class="nsl-sheet-head"><span class="nsl-sheet-title is-root">Settings</span><IconBtn label="Close" onClick={() => setSettingsModal(false)}><X size={18} /></IconBtn></div>
            <div class="nsl-sheet-body" data-scroll><SettingsToday /></div>
          </div>
        </div>
      )}
      <LabSheet
        desktop
        open={!!sheet}
        onClose={() => setSheet(null)}
        onBack={sheet?.page ? () => setSheet({ ...sheet, page: null }) : null}
        title={sheet && (sheet.page ? SHEET_PAGE_TITLES[sheet.page] : sheetMeta?.title)}
      >
        {sheet && <SheetContent id={sheet.id} page={sheet.page} setPage={(p) => setSheet({ ...sheet, page: p })} onClose={() => setSheet(null)} />}
      </LabSheet>
    </div>
  );
}

/* ── Lab page ──────────────────────────────────────────────────────────── */

const SCENARIOS = [
  { id: "nav", label: "1 · Navigation" },
  { id: "sheet", label: "2 · Bottom sheet" },
  { id: "settings", label: "3 · Settings" },
];

const NOTES = {
  nav: [
    ["Place", "For you, Events, Tasks, Settings and each conversation. From the sidebar, always the same way: the place appears under the drawer and the drawer slides away. One motion, never a sheet."],
    ["Head", "☰ on a place, ‹ on a page. Title on the left, at most two actions on the right. The same 52px head on every screen."],
    ["Page", "What you open inside a place (a task, a Settings group) slides in from the right. ‹, Esc and a swipe from the left edge all go back one step."],
    ["Today", "Switch to Today: the drawer closes first and then a screen slides in, or a sheet rises (Settings). Two motions and two kinds of target for the same row of doors."],
  ],
  sheet: [
    ["Sheet", "Acts on what is on screen: the session, a row, the model, a search, an event. Always from the bottom, always the same chassis."],
    ["Gesture", "Drag down from anywhere on the sheet: grabber, head or content (content only when scrolled to the top). Closes past 25% or 120px, or on a flick. Scrim tap and ✕ also close."],
    ["Pages", "A step inside a sheet is a page of that sheet (‹ in its head), never a second sheet on top (decisions/hojas-en-movil)."],
    ["Today", "In Today, Search and Route this event show a grabber that does not drag, the row actions have no grabber, and Rewind is a centred modal."],
  ],
  settings: [
    ["Root", "Four groups instead of eight sections in one list. Problems first, as a banner with the fix."],
    ["Providers & Models", "Sign-ins with their quota, and every model moa uses on its own in one list (summaries, dreaming, calls, subagents). Today they are spread over four sections."],
    ["Voice & Devices", "Calls, this iPhone (sound, notifications, saved passwords) and paired devices."],
    ["Desktop", "Settings is a place, not a modal: groups on the left, the group on the right, Esc goes back."],
  ],
};

function SheetLauncher({ onOpen }) {
  return (
    <div class="nsl-launch">
      {Object.entries(SHEETS).map(([id, m]) => (
        <button type="button" key={id} onClick={() => onOpen(id)}>
          <b>{m.title}</b>
          <span>{m.where}</span>
          <em class={`is-${m.today}`}>{m.today === "unified" ? "drags today" : "no drag today"}</em>
        </button>
      ))}
    </div>
  );
}

function useParams() {
  const p = typeof location !== "undefined" ? new URLSearchParams(location.search) : new URLSearchParams();
  return {
    device: p.get("device"),
    mode: p.get("mode") || "proposal",
    lead: p.get("lead") || "menu",
    scenario: p.get("scenario") || "nav",
    place: p.get("place") || undefined,
    settings: p.get("settings") || undefined,
    tasks: p.get("tasks") || undefined,
    sheet: p.get("sheet") || undefined,
    sheetPage: p.get("sheetPage") || undefined,
    drawer: p.get("drawer") === "1",
    drag: Number(p.get("drag") || 0),
  };
}

export function NavSettingsLab() {
  const params = useParams();
  useEffect(() => {
    document.documentElement.classList.add("nsl-doc");
    return () => document.documentElement.classList.remove("nsl-doc");
  }, []);

  // ?device=phone|desktop: the device alone at its real size, for captures.
  if (params.device === "phone") {
    return <div class="nsl-solo is-phone"><PhoneSim mode={params.mode} lead={params.lead} initial={params} /></div>;
  }
  if (params.device === "desktop") {
    return <div class="nsl-solo is-desktop"><DesktopSim mode={params.mode} initial={{ ...params, settings: params.settings }} /></div>;
  }
  return <LabPage initial={params} />;
}

function LabPage({ initial }) {
  const [scenario, setScenario] = useState(initial.scenario);
  const [mode, setMode] = useState(initial.mode);
  const [lead, setLead] = useState(initial.lead);
  const [seed, setSeed] = useState(0);
  const [phoneInit, setPhoneInit] = useState({});
  const [deskInit, setDeskInit] = useState({});

  const pick = (s) => {
    setScenario(s);
    setSeed((k) => k + 1);
    if (s === "settings") { setPhoneInit({ place: "settings" }); setDeskInit({ place: "settings" }); }
    else if (s === "sheet") { setPhoneInit({}); setDeskInit({}); }
    else { setPhoneInit({ drawer: true }); setDeskInit({}); }
  };
  useEffect(() => { pick(initial.scenario); }, []);

  const [deskScale, setDeskScale] = useState(1);
  const deskWrap = useRef(null);
  useLayoutEffect(() => {
    const fit = () => setDeskScale(Math.min(1, (deskWrap.current?.clientWidth || 1280) / 1280));
    fit();
    addEventListener("resize", fit);
    return () => removeEventListener("resize", fit);
  }, []);

  const openSheet = (id) => { setPhoneInit({ sheet: id }); setSeed((k) => k + 1); };

  return (
    <div class="nsl-lab">
      <header class="nsl-lab-head">
        <div>
          <p class="nsl-lab-eyebrow">Lab · task #3061 · proposal, not production</p>
          <h1>One navigation, one sheet, one Settings</h1>
        </div>
        <div class="nsl-lab-ctl">
          <div class="nsl-seg is-lab" role="tablist" aria-label="Scenario">
            {SCENARIOS.map((s) => <button type="button" key={s.id} class={scenario === s.id ? "is-on" : ""} onClick={() => pick(s.id)}>{s.label}</button>)}
          </div>
          <div class="nsl-seg is-lab" role="radiogroup" aria-label="Version">
            <button type="button" class={mode === "proposal" ? "is-on" : ""} onClick={() => { setMode("proposal"); setSeed((k) => k + 1); }}>Proposal</button>
            <button type="button" class={mode === "today" ? "is-on" : ""} onClick={() => { setMode("today"); setSeed((k) => k + 1); }}>Today</button>
          </div>
          {mode === "proposal" && scenario === "nav" && (
            <div class="nsl-seg is-lab" role="radiogroup" aria-label="Place head on the phone">
              <button type="button" class={lead === "menu" ? "is-on" : ""} onClick={() => setLead("menu")}>☰ on places</button>
              <button type="button" class={lead === "back" ? "is-on" : ""} onClick={() => setLead("back")}>‹ to the chat</button>
            </div>
          )}
        </div>
      </header>

      <div class="nsl-lab-row">
        <div class="nsl-lab-phone">
          <PhoneSim key={`p-${seed}-${mode}`} mode={mode} lead={lead} initial={phoneInit} />
          <p class="nsl-lab-cap">Phone · 390 × 844 · {mode === "today" ? "as it works today" : "proposal"}</p>
        </div>
        <div class="nsl-lab-notes">
          {NOTES[scenario].map(([k, t]) => (
            <div class="nsl-lab-note" key={k}><b>{k}</b><p>{t}</p></div>
          ))}
          {scenario === "sheet" && <SheetLauncher onOpen={openSheet} />}
          <p class="nsl-lab-try">Try it: drag a sheet down, swipe from the left edge of a page, drag the drawer left, Esc on the desktop.</p>
        </div>
      </div>

      <div class="nsl-lab-desk" ref={deskWrap}>
        <p class="nsl-lab-cap">Desktop · 1280 × 800 · {mode === "today" ? "as it works today" : "proposal"}</p>
        <div class="nsl-lab-desk-stage" style={{ height: `${800 * deskScale}px` }}>
          <div class="nsl-lab-desk-frame" style={{ transform: `scale(${deskScale})` }}>
            <DesktopSim key={`d-${seed}-${mode}`} mode={mode} initial={deskInit} />
          </div>
        </div>
      </div>
    </div>
  );
}
