import { useEffect, useRef, useState } from "preact/hooks";
import {
  AlertTriangle, ArrowLeft, Check, ChevronDown, ChevronLeft, ChevronRight, Copy, Download,
  FileCode2, FileImage, FileText, Inbox, Info, Link, ListChecks, Loader2, MoreHorizontal, Moon,
  MousePointerClick, Monitor, PencilLine, PhoneCall, Plus, RotateCw, Scan, Search, Settings,
  Share2, Smartphone, Tablet, Send, WifiOff, X, Zap,
} from "lucide-preact";
import { OwnerAvatar } from "../components/Owners/OwnerAvatar.jsx";
import "./surfaces-polish-lab.css";

/* SurfacesPolishLab — design proposal for task #2940. Lab only: production
   (Sidebar, SessionDrawer, Artifacts*, LivePreview) is untouched.

   "Actual" is the REAL screen, embedded bare (?view=surfaces-actual) for the
   sidebar, the drawer and Artifacts; Live Preview's actual is production's own
   CSS and exported pieces (its dock is not exported).

   ?view=surfaces-polish &zone=drawer|artifacts|preview|desktop
                         &mode=compare|actual|proposal  &state=…  &bare=1 */

const readParam = (k, d) => new URLSearchParams(location.search).get(k) || d;

/* ── Fixtures ─────────────────────────────────────────────────────────── */
const OWNERS = [
  { id: "w", name: "Winerim", shape: "circle", color: "mint", tone: "deep", key: "winerim", waiting: 2, state: "idle" },
  { id: "m", name: "moa", shape: "circle", color: "lilac", tone: "deep", key: "moa", state: "working", working: 3 },
  { id: "i", name: "iRead", shape: "hexagon", color: "sky", tone: "deep", key: "iread", state: "idle", unread: 1 },
  { id: "t", name: "TPV Rim", shape: "diamond", color: "azure", tone: "deep", key: "tpvrim", state: "idle" },
];
const DORMANT = [
  { id: "c", name: "Carta digital", shape: "pill", color: "mint", tone: "deep", key: "carta", age: "9d" },
  { id: "l", name: "Landing", shape: "circle", color: "peach", tone: "deep", key: "landing", age: "12d" },
];
const ATTN = [
  { id: "a1", title: "Importar albaranes de Bodegas Torres", why: "Needs your answer", tone: "yellow", when: "4m", proj: "winerim" },
  { id: "a2", title: "deploy pulse api", why: "Needs your answer", tone: "yellow", when: "now", proj: "pulse-api" },
  { id: "a3", title: "Migrate sqlite", why: "Stopped with an error", tone: "red", when: "18m", proj: "migrate" },
];
const ACTIVE = [
  { id: "s1", title: "Fast mode on the status line", why: "Working", tone: "blue", when: "now", proj: "moa" },
  { id: "s2", title: "Tarifas de distribuidor", why: "Working", tone: "blue", when: "9m", proj: "winerim" },
  { id: "s3", title: "Etiquetas DO Rioja en el PDF", why: "Finished · unread", tone: "mauve", when: "1h", proj: "winerim" },
  { id: "s4", title: "Revisar el bundle del frontend", why: "", tone: "", when: "5h", proj: "moa" },
];

const ARTIFACTS = [
  { id: "f1", name: "propuesta-sidebar.md", title: "Sidebar proposal", kind: "md", size: "4 KB", when: "12m", day: "Today" },
  { id: "f2", name: "report.html", title: "Coverage report", kind: "html", size: "18 KB", when: "55m", day: "Today" },
  { id: "f3", name: "schema.sql", title: "Migration draft", kind: "code", size: "2 KB", when: "3h", day: "Today" },
  { id: "f4", name: "captura-drawer.png", title: "Drawer screenshot", kind: "img", size: "86 KB", when: "1d", day: "Yesterday", gone: true },
  { id: "f5", name: "notas.md", title: "Meeting notes", kind: "md", size: "1 KB", when: "2d", day: "Yesterday" },
];

/* ── Small shared pieces ──────────────────────────────────────────────── */
function Dot({ tone }) {
  return tone ? <span class={`sp-dot is-${tone}`} aria-hidden="true" /> : null;
}
function Face({ o, size = 32 }) {
  return (
    <OwnerAvatar shape={o.shape} color={o.color} tone={o.tone} seedKey={o.key} size={size}
      state={o.waiting ? "asks" : o.state === "working" ? "working" : o.unread ? "unread" : "idle"} />
  );
}

/* One grammar for an owner's state, in priority order: waiting > unread >
   working > nothing. One clause, one colour, one dot, same place on every row. */
function ownerSignal(o) {
  if (o.waiting) return { text: o.waiting === 1 ? "1 needs you" : `${o.waiting} need you`, tone: "yellow" };
  if (o.unread) return { text: "Finished · unread", tone: "mauve" };
  if (o.working) return { text: `${o.working} working`, tone: "blue" };
  if (o.state === "working") return { text: "Working", tone: "blue" };
  return null;
}

function Toast({ text }) {
  return text ? <div class="sp-toast" role="status">{text}</div> : null;
}
function useToast() {
  const [t, setT] = useState("");
  const timer = useRef(null);
  const say = (x) => { setT(x); clearTimeout(timer.current); timer.current = setTimeout(() => setT(""), 1800); };
  useEffect(() => () => clearTimeout(timer.current), []);
  return [t, say];
}

/* ═══ 1 · SIDEBAR / DRAWER ═══════════════════════════════════════════════ */

function SectionHead({ label, n, open = true, onToggle, dot, right }) {
  return (
    <div class="sp-sec">
      <button type="button" class="sp-sec-main" onClick={onToggle} aria-expanded={onToggle ? open : undefined} disabled={!onToggle}>
        {onToggle && <ChevronDown size={14} class={`sp-chev${open ? "" : " is-shut"}`} />}
        <span class="sp-sec-label">{label}</span>
        {!open && <Dot tone={dot} />}
        <span class="sp-sec-n">{n}</span>
      </button>
      {right}
    </div>
  );
}

function SidebarP({ density = "phone", say, onLong }) {
  const [active, setActive] = useState("m");
  const [dormantOpen, setDormantOpen] = useState(false);
  const [order, setOrder] = useState("recent");
  const [orderMenu, setOrderMenu] = useState(false);
  const [door, setDoor] = useState("");
  const press = useRef(null);
  const longProps = (key) => ({
    onPointerDown: () => { press.current = setTimeout(() => { press.current = null; onLong?.(key); }, 450); },
    onPointerUp: () => clearTimeout(press.current),
    onPointerLeave: () => clearTimeout(press.current),
    onContextMenu: (e) => { e.preventDefault(); onLong?.(key); },
  });
  const Door = ({ id, Icon, label, n }) => (
    <button type="button" class={`sp-door${door === id ? " is-on" : ""}`} onClick={() => { setDoor(id); say?.(`Opens ${label}`); }}>
      <Icon size={16} />
      <span>{label}</span>
      {n > 0 && <b class="sp-door-n">{n}</b>}
    </button>
  );
  const row = (s) => (
    <button type="button" class="sp-srow" key={s.id} {...longProps(s.id)} onClick={() => say?.(`Opens “${s.title}”`)}>
      <span class="sp-srow-l1">
        <span class="sp-srow-title">{s.title}</span>
        <span class="sp-srow-when">{s.when}</span>
        <Dot tone={s.tone === "yellow" ? "yellow" : s.tone === "red" ? "red" : s.tone === "mauve" ? "mauve" : s.tone === "blue" ? "blue" : ""} />
      </span>
      <span class="sp-srow-l2">
        <span class={`sp-why is-${s.tone || "none"}`}>{s.why}</span>
        <span class="sp-proj">{s.proj}</span>
      </span>
    </button>
  );
  const sessions = [...ATTN, ...ACTIVE.slice(0, 3)];
  const byProject = {};
  [...ATTN, ...ACTIVE].forEach((s) => { (byProject[s.proj] = byProject[s.proj] || []).push(s); });
  return (
    <aside class={`sp-side is-${density}`}>
      <header class="sp-head">
        <span class="sp-word">moa</span>
        <span class="sp-grow" />
        <button type="button" class={`sp-ibtn${density === "desktop" ? " has-kbd" : ""}`} aria-label="Search" title="Search"><Search size={18} />{density === "desktop" && <kbd class="sp-kbd">⌘K</kbd>}</button>
        <button type="button" class="sp-ibtn is-primary" aria-label="New session" title="New session"><Plus size={19} /></button>
      </header>

      <nav class="sp-doors" aria-label="Places">
        <Door id="fy" Icon={Inbox} label="For you" n={3} />
        <Door id="ev" Icon={Zap} label="Events" n={2} />
        <Door id="tk" Icon={ListChecks} label="Tasks" n={0} />
      </nav>

      <div class="sp-scroll">
        <SectionHead label="Owners" n={OWNERS.length}
          right={<button type="button" class="sp-sec-add" aria-label="New owner" title="New owner" onClick={() => say?.("Opens New owner")}><Plus size={16} /></button>} />
        {OWNERS.map((o) => {
          const sig = ownerSignal(o);
          return (
            <button type="button" key={o.id} class={`sp-orow${active === o.id ? " is-current" : ""}${sig ? "" : " is-quiet"}`}
              {...longProps(o.id)} onClick={() => { setActive(o.id); say?.(`Opens ${o.name}`); }}>
              <Face o={o} />
              <span class="sp-orow-main">
                <span class="sp-orow-name">{o.name}</span>
                {sig && <span class={`sp-why is-${sig.tone}`}>{sig.text}</span>}
              </span>
              <Dot tone={sig?.tone} />
            </button>
          );
        })}
        <button type="button" class="sp-dormant" aria-expanded={dormantOpen} onClick={() => setDormantOpen(!dormantOpen)}>
          <Moon size={15} />
          <span>Dormant</span>
          <span class="sp-sec-n">{DORMANT.length}</span>
          <ChevronRight size={14} class={`sp-chev-r${dormantOpen ? " is-open" : ""}`} />
        </button>
        {dormantOpen && DORMANT.map((o) => (
          <button type="button" key={o.id} class="sp-orow is-quiet is-dormant" onClick={() => say?.(`Wakes ${o.name}`)}>
            <Face o={{ ...o, state: "saved" }} size={28} />
            <span class="sp-orow-main"><span class="sp-orow-name">{o.name}</span></span>
            <span class="sp-srow-when">{o.age}</span>
          </button>
        ))}

        <SectionHead label="Needs attention" n={ATTN.length} />
        {order === "recent" ? (
          <>
            {ATTN.map(row)}
            <SectionHead label="Active" n={ACTIVE.length}
              right={(
                <span class="sp-order">
                  <button type="button" class="sp-order-btn" aria-haspopup="menu" aria-expanded={orderMenu} onClick={() => setOrderMenu(!orderMenu)}>
                    {order === "recent" ? "Recent" : "By project"}<ChevronDown size={13} />
                  </button>
                  {orderMenu && (
                    <div class="sp-menu" role="menu">
                      {[["recent", "Recent"], ["project", "By project"]].map(([id, l]) => (
                        <button type="button" role="menuitemradio" aria-checked={order === id} key={id}
                          onClick={() => { setOrder(id); setOrderMenu(false); }}>
                          {l}{order === id && <Check size={15} />}
                        </button>
                      ))}
                    </div>
                  )}
                </span>
              )} />
            {sessions.slice(3).concat(ACTIVE.slice(3)).map(row)}
          </>
        ) : (
          <>
            {Object.entries(byProject).map(([p, list]) => (
              <div key={p}>
                <div class="sp-sec is-project"><span class="sp-sec-label">{p}</span><span class="sp-sec-n">{list.length}</span></div>
                {list.map(row)}
              </div>
            ))}
            <div class="sp-order-back">
              <button type="button" class="sp-order-btn" onClick={() => setOrder("recent")}>By project<ChevronDown size={13} /></button>
            </div>
          </>
        )}
        <SectionHead label="Saved" n={12} open={false} onToggle={() => {}} />
      </div>

      <footer class="sp-foot">
        <button type="button" class="sp-foot-btn"><Settings size={17} /><span>Settings</span></button>
        <span class="sp-grow" />
        <span class="sp-ver">v0.49.0</span>
      </footer>
    </aside>
  );
}

function ChatBackdrop() {
  return (
    <div class="sp-backdrop" aria-hidden="true">
      <div class="sp-bd-head"><i /><i class="is-wide" /><i /></div>
      <div class="sp-bd-msg is-user" /><div class="sp-bd-msg" /><div class="sp-bd-msg is-short" /><div class="sp-bd-tool" />
      <div class="sp-bd-compose" />
    </div>
  );
}

function ActionSheet({ target, onClose, say }) {
  if (!target) return null;
  const owner = OWNERS.find((o) => o.id === target);
  const items = owner
    ? [["Open", ArrowLeft], ["Call", PhoneCall], ["Close owner", X]]
    : [["Open", ArrowLeft], ["Close session", X]];
  return (
    <div class="sp-asheet-veil" onClick={onClose}>
      <div class="sp-asheet" onClick={(e) => e.stopPropagation()} role="menu">
        <p class="sp-asheet-title">{owner ? owner.name : "Session"}</p>
        {items.map(([l, I]) => (
          <button type="button" role="menuitem" key={l} onClick={() => { say(`${l}`); onClose(); }}><I size={17} />{l}</button>
        ))}
      </div>
    </div>
  );
}

function DrawerP() {
  const [toast, say] = useToast();
  const [sheet, setSheet] = useState(null);
  return (
    <div class="sp-phone">
      <ChatBackdrop />
      <div class="sp-veil" />
      <div class="sp-drawer"><SidebarP say={say} onLong={setSheet} /></div>
      <ActionSheet target={sheet} onClose={() => setSheet(null)} say={say} />
      <Toast text={toast} />
    </div>
  );
}

/* ═══ 2 · ARTIFACTS ══════════════════════════════════════════════════════ */

function KindGlyph({ kind, size = 18 }) {
  const I = kind === "html" ? FileCode2 : kind === "img" ? FileImage : kind === "code" ? FileCode2 : FileText;
  return <I size={size} aria-hidden="true" />;
}

function ArtifactBody({ a }) {
  if (a.gone) {
    return (
      <div class="sp-af-state" role="alert">
        <FileImage size={28} />
        <h2>This file moved</h2>
        <p>The source is gone, so there is nothing to show.</p>
        <button type="button" class="sp-btn is-primary"><Send size={15} />Ask the agent to send it again</button>
      </div>
    );
  }
  if (a.kind === "html") {
    return <div class="sp-af-html"><h4>Coverage</h4><p>pkg/serve 81%</p><p>pkg/owner 74%</p><p>pkg/book 69%</p></div>;
  }
  if (a.kind === "code") {
    return <pre class="sp-af-code">{"ALTER TABLE tasks\n  ADD COLUMN scheduled_at TEXT;\n\nCREATE INDEX idx_tasks_sched\n  ON tasks(scheduled_at);"}</pre>;
  }
  return (
    <article class="sp-af-md">
      <h1>{a.title}</h1>
      <p>One grammar for status: <b>waiting</b> beats <b>unread</b> beats <b>working</b>.</p>
      <h2>Rows</h2>
      <ul><li>Two lines at most</li><li>No folder name on owner rows</li><li>No <code>...</code> on every row</li></ul>
      <blockquote>Design for the thumb first.</blockquote>
      <p>Doors for For you, Events and Tasks share one strip under the head, so the foot keeps only Settings.</p>
    </article>
  );
}

function ArtifactsP({ initial = "list", device = "mobile" }) {
  const [view, setView] = useState(initial === "reader" ? "reader" : "list");
  const [cur, setCur] = useState(0);
  const [menu, setMenu] = useState(false);
  const [notes, setNotes] = useState(initial === "reader" ? 2 : 0);
  const [q, setQ] = useState("");
  const [toast, say] = useToast();
  const desktop = device === "desktop";
  const items = initial === "empty" ? [] : ARTIFACTS;
  const a = ARTIFACTS[cur];
  const open = (i) => { setCur(i); setView("reader"); setMenu(false); };
  const hits = items.filter((x) => `${x.title} ${x.name}`.toLowerCase().includes(q.trim().toLowerCase()));
  const days = [...new Set(hits.map((x) => x.day))];

  if (initial === "error") {
    return (
      <div class={`sp-af${desktop ? " is-desktop" : ""}`}>
        <header class="sp-af-head"><span class="sp-af-title">Artifacts</span><span class="sp-grow" /><button type="button" class="sp-ibtn" aria-label="Close"><X size={18} /></button></header>
        <div class="sp-af-state" role="alert">
          <AlertTriangle size={28} />
          <h2>Couldn’t load artifacts</h2>
          <p>Check the connection, then try again.</p>
          <button type="button" class="sp-btn is-primary"><RotateCw size={15} />Retry</button>
        </div>
      </div>
    );
  }
  if (view === "list") {
    return (
      <div class={`sp-af${desktop ? " is-desktop" : ""}`}>
        <header class="sp-af-head">
          <span class="sp-af-title">Artifacts{items.length > 0 && <span class="sp-count">{items.length}</span>}</span>
          <span class="sp-grow" />
          <button type="button" class="sp-ibtn" aria-label="Close artifacts"><X size={18} /></button>
        </header>
        {items.length === 0 ? (
          <div class="sp-af-state">
            <FileText size={28} />
            <h2>No artifacts yet</h2>
            <p>Files the agent sends you land here.</p>
            <button type="button" class="sp-btn is-primary"><PencilLine size={15} />Ask for a file</button>
          </div>
        ) : (
          <>
            <label class="sp-search">
              <Search size={16} />
              <input type="search" placeholder="Search by title or file" value={q} onInput={(e) => setQ(e.currentTarget.value)} aria-label="Search artifacts" />
              {q && <button type="button" class="sp-clear" aria-label="Clear search" onClick={() => setQ("")}><X size={14} /></button>}
            </label>
            <div class="sp-af-scroll">
              {hits.length === 0 && (
                <div class="sp-af-state is-inline"><h2>No matches</h2><button type="button" class="sp-btn" onClick={() => setQ("")}>Show all</button></div>
              )}
              {days.map((d) => (
                <section key={d}>
                  <h3 class="sp-day">{d}<span class="sp-sec-n">{hits.filter((x) => x.day === d).length}</span></h3>
                  {hits.filter((x) => x.day === d).map((x) => (
                    <button type="button" class={`sp-arow${x.gone ? " is-gone" : ""}`} key={x.id} onClick={() => open(ARTIFACTS.indexOf(x))}>
                      <span class="sp-thumb"><KindGlyph kind={x.kind} /></span>
                      <span class="sp-arow-main">
                        <span class="sp-arow-title">{x.title}</span>
                        <span class="sp-arow-meta">{x.gone ? "Source moved" : `${x.name} · ${x.size}`}</span>
                      </span>
                      <span class="sp-srow-when">{x.when}</span>
                    </button>
                  ))}
                </section>
              ))}
            </div>
          </>
        )}
        <Toast text={toast} />
      </div>
    );
  }
  return (
    <div class={`sp-af${desktop ? " is-desktop" : ""}`}>
      <header class="sp-af-head is-reader">
        <button type="button" class="sp-ibtn" aria-label="Back to artifacts" onClick={() => setView("list")}><ArrowLeft size={19} /></button>
        <span class="sp-af-heading">
          <span class="sp-af-title">{a.title}</span>
          <span class="sp-af-sub">{a.name} · {a.size} · {a.when} ago</span>
        </span>
        <button type="button" class="sp-ibtn" aria-label="Share" disabled={a.gone} onClick={() => say("Share sheet opens")}><Share2 size={18} /></button>
        <span class="sp-pos">
          <button type="button" class="sp-ibtn" aria-label="More" aria-expanded={menu} onClick={() => setMenu(!menu)}><MoreHorizontal size={19} /></button>
          {menu && (
            <div class="sp-menu is-right" role="menu">
              <button type="button" role="menuitem" onClick={() => { setMenu(false); say("Saved to Downloads"); }}><Download size={16} />Download</button>
              <button type="button" role="menuitem" onClick={() => { setMenu(false); say("File name copied"); }}><Copy size={16} />Copy file name</button>
              {a.kind === "html" && <button type="button" role="menuitem" onClick={() => setMenu(false)}><Info size={16} />External resources</button>}
              <button type="button" role="menuitem" onClick={() => setView("list")}><X size={16} />Close file</button>
            </div>
          )}
        </span>
      </header>
      <div class="sp-af-doc"><ArtifactBody a={a} /></div>
      {!a.gone && (
        <div class="sp-af-dock">
          <div class="sp-pager" role="group" aria-label="Files">
            <button type="button" class="sp-ibtn" aria-label="Previous file" disabled={cur === 0} onClick={() => open(cur - 1)}><ChevronLeft size={18} /></button>
            <output>{cur + 1} / {ARTIFACTS.length}</output>
            <button type="button" class="sp-ibtn" aria-label="Next file" disabled={cur === ARTIFACTS.length - 1} onClick={() => open(cur + 1)}><ChevronRight size={18} /></button>
          </div>
          <span class="sp-grow" />
          {notes > 0 && <button type="button" class="sp-btn is-primary" onClick={() => { setNotes(0); say("Notes sent to the agent"); }}><Send size={15} />Send {notes} {notes === 1 ? "note" : "notes"}</button>}
          <button type="button" class={`sp-btn${notes > 0 ? "" : " is-primary"}`} onClick={() => setNotes(notes + 1)}><PencilLine size={15} />Annotate</button>
        </div>
      )}
      <Toast text={toast} />
    </div>
  );
}

function ArtifactsPhone({ initial }) {
  return (
    <div class="sp-phone"><ChatBackdrop /><div class="sp-veil is-strong" /><div class="sp-full"><ArtifactsP initial={initial} /></div></div>
  );
}

/* ═══ 3 · LIVE PREVIEW ═══════════════════════════════════════════════════ */

const WIDTHS = [["390", "Phone", Smartphone], ["768", "Tablet", Tablet], ["1280", "Desktop", Monitor], ["fit", "Fit", Scan]];

function FakeApp({ inspecting, picked, onPick }) {
  const bit = (id, children, cls = "") => (
    <div class={`sp-fa-bit ${cls}${inspecting ? " is-pickable" : ""}${picked === id ? " is-picked" : ""}`}
      onClick={inspecting ? () => onPick(id) : undefined}>{children}{picked === id && <i class="sp-fa-tag">button.checkout</i>}</div>
  );
  return (
    <div class="sp-fa">
      <div class="sp-fa-nav"><b>Tienda</b><span>Cart (2)</span></div>
      {bit("hero", <><h4>Spring wines</h4><p>Free delivery over 60 €</p></>, "is-hero")}
      <div class="sp-fa-grid"><div /><div /></div>
      {bit("btn", <>Checkout · 84,00 €</>, "is-btn")}
    </div>
  );
}

function PreviewP({ initial = "loaded", device = "mobile" }) {
  const [state, setState] = useState(initial);
  const [inspect, setInspect] = useState(initial === "inspect");
  const [picked, setPicked] = useState(initial === "inspect" ? "btn" : "");
  const [menu, setMenu] = useState(false);
  const [width, setWidth] = useState("fit");
  const [writing, setWriting] = useState(false);
  const [toast, say] = useToast();
  const [url, setUrl] = useState("localhost:5173");
  const timer = useRef(null);
  useEffect(() => () => clearTimeout(timer.current), []);
  const reload = () => { setState("loading"); clearTimeout(timer.current); timer.current = setTimeout(() => setState("loaded"), 1100); };
  const desktop = device === "desktop";
  const live = state === "loaded" || state === "inspect";
  const status = state === "loading" ? { t: "amber", txt: "Connecting…" }
    : state === "offline" ? { t: "red", txt: "Not answering" } : { t: "green", txt: "Live" };

  const closeBtn = <button type="button" class="sp-ibtn is-quiet" aria-label="Close preview"><X size={18} /></button>;
  const widthMenu = (
    <div class="sp-menu is-up" role="menu">
      <button type="button" role="menuitem" onClick={() => { setMenu(false); say("URL field opens"); setState("setup"); }}><Link size={16} />Change URL</button>
      <p class="sp-menu-label">Width</p>
      {WIDTHS.map(([v, l, I]) => (
        <button type="button" role="menuitemradio" aria-checked={width === v} key={v} onClick={() => { setWidth(v); setMenu(false); }}>
          <I size={16} />{l}{v !== "fit" && <span class="sp-menu-n">{v}</span>}{width === v && <Check size={15} class="sp-menu-check" />}
        </button>
      ))}
    </div>
  );

  return (
    <div class={`sp-lp${desktop ? " is-desktop" : ""}`}>
      {desktop && (
        <div class="sp-lp-rail">
          <button type="button" class="sp-ibtn is-sm" aria-label="Back"><ArrowLeft size={16} /></button>
          <button type="button" class="sp-addr" onClick={() => setState("setup")}><i class={`sp-live is-${status.t}`} />{url}<span class="sp-addr-st">{status.txt}</span></button>
          <button type="button" class="sp-ibtn is-sm" aria-label="Reload" onClick={reload}><RotateCw size={15} /></button>
          <span class="sp-grow" />
          <div class="sp-widths" role="radiogroup" aria-label="Width">
            {WIDTHS.map(([v, l, I]) => (
              <button type="button" role="radio" aria-checked={width === v} key={v} class={width === v ? "is-on" : ""} onClick={() => setWidth(v)} title={l}><I size={15} /></button>
            ))}
          </div>
          <button type="button" class={`sp-chip${inspect ? " is-on" : ""}`} title="Inspect — point at an element" aria-label="Inspect" aria-pressed={inspect} onClick={() => { setInspect(!inspect); setPicked(""); }}><MousePointerClick size={15} /></button>
          <span class="sp-sep" />
          {closeBtn}
        </div>
      )}
      <div class="sp-lp-stage">
        {live && <div class={`sp-lp-app${width !== "fit" && desktop ? ` w-${width}` : ""}`}><FakeApp inspecting={inspect} picked={picked} onPick={(id) => setPicked(id)} /></div>}
        {state === "loading" && <div class="sp-lp-app is-dim"><FakeApp /></div>}
        {state === "loading" && <div class="sp-lp-center"><Loader2 size={18} class="spin" /><span>Opening {url}</span></div>}
        {state === "offline" && (
          <>
            <div class="sp-lp-app is-dim"><FakeApp /></div>
            <div class="sp-lp-card is-bad" role="alert">
              <WifiOff size={22} />
              <h2>{url} stopped answering</h2>
              <p>Start the dev server again, or point to another address.</p>
              <div class="sp-lp-actions"><button type="button" class="sp-btn is-primary" onClick={reload}><RotateCw size={15} />Try again</button><button type="button" class="sp-btn" onClick={() => setState("setup")}>Change URL</button></div>
            </div>
          </>
        )}
        {state === "error" && (
          <div class="sp-lp-card is-bad" role="alert">
            <AlertTriangle size={22} />
            <h2>The preview didn’t start</h2>
            <p>Moa can’t reach this device’s port 8481. Make it reachable, then try again.</p>
            <div class="sp-lp-actions"><button type="button" class="sp-btn is-primary" onClick={reload}><RotateCw size={15} />Try again</button><button type="button" class="sp-btn" onClick={() => setState("setup")}>Change URL</button></div>
          </div>
        )}
        {state === "setup" && (
          <div class="sp-lp-card">
            <h2>Open your app</h2>
            <div class="sp-lp-field">
              <input type="url" inputMode="url" value={url} onInput={(e) => setUrl(e.currentTarget.value)} aria-label="Preview URL" placeholder="localhost:5173" />
              <button type="button" class="sp-btn is-primary" onClick={reload}>Open</button>
            </div>
            <div class="sp-recent"><span>Recent</span><button type="button" onClick={() => setUrl("localhost:5173")}>localhost:5173</button><button type="button" onClick={() => setUrl("localhost:3000")}>localhost:3000</button></div>
            <button type="button" class="sp-linkbtn" onClick={() => setState("loaded")}>Cancel</button>
          </div>
        )}

        {!desktop && (
          <>
            <button type="button" class="sp-pill" onClick={() => setState("setup")} aria-label={`${url}, ${status.txt}. Change URL`}>
              <i class={`sp-live is-${status.t}`} />{url}<span class="sp-addr-st">{state === "setup" || state === "error" ? "—" : status.txt}</span>
            </button>
            {live && (
              <div class={`sp-dock${inspect ? " is-inspect" : ""}`} role="toolbar" aria-label="Preview controls">
                <button type="button" class="sp-ibtn" aria-label="Back"><ArrowLeft size={18} /></button>
                <button type="button" class="sp-ibtn" aria-label="Reload" onClick={reload}><RotateCw size={17} /></button>
                <span class="sp-pos">
                  <button type="button" class="sp-ibtn" aria-label="Width and address" aria-expanded={menu} onClick={() => setMenu(!menu)}><MoreHorizontal size={19} /></button>
                  {menu && widthMenu}
                </span>
                <span class="sp-sep" />
                <button type="button" class={`sp-ibtn${inspect ? " is-on" : ""}`} aria-pressed={inspect} aria-label="Inspect" onClick={() => { setInspect(!inspect); setPicked(""); }}><MousePointerClick size={18} /></button>
                {inspect && !picked
                  ? <span class="sp-hint">Tap an element<button type="button" onClick={() => setInspect(false)}>Done</button></span>
                  : <button type="button" class="sp-btn is-primary sp-write" onClick={() => setWriting(true)}><PencilLine size={15} />{picked ? "About this" : "Write"}</button>}
                <span class="sp-sep" />
                {closeBtn}
              </div>
            )}
          </>
        )}
        {desktop && live && <button type="button" class="sp-btn is-primary sp-write-d" onClick={() => setWriting(true)}><PencilLine size={15} />{picked ? "Write about this" : "Write to Moa"}</button>}

        {writing && (
          <div class="sp-compose" role="dialog" aria-label="Message the agent">
            <div class="sp-compose-head">{picked ? <span class="sp-ref"><MousePointerClick size={13} />button.checkout</span> : <span class="sp-ref">No element selected</span>}<button type="button" class="sp-ibtn is-sm" aria-label="Close" onClick={() => setWriting(false)}><X size={16} /></button></div>
            <textarea rows={2} placeholder="What should change here?" aria-label="Message" />
            <button type="button" class="sp-btn is-primary" onClick={() => { setWriting(false); setPicked(""); setInspect(false); say("Sent to Moa"); }}><Send size={15} />Send</button>
          </div>
        )}
      </div>
      <Toast text={toast} />
    </div>
  );
}

function PreviewPhone({ initial }) {
  return <div class="sp-phone is-flat"><div class="sp-full"><PreviewP initial={initial} /></div></div>;
}

/* "Actual" Live Preview: production's own sheet and exported pieces, plus its
   dock markup (the dock itself is not exported, so it is reproduced with the
   production class names). */
import { PreviewURLSetup, PreviewErrorBanner, PreviewLoading } from "../components/LivePreview/PreviewSetup.jsx";
import "../components/LivePreview/LivePreview.css";
import { GripVertical, MoreHorizontal as More } from "lucide-preact";

function PreviewActual({ initial }) {
  const live = initial === "loaded" || initial === "inspect" || initial === "offline";
  return (
    <div class="sp-phone is-flat sp-actual-lp">
      <div class="live-preview-sheet" style={{ position: "absolute", inset: 0 }}>
        {!live && <div class="live-preview-bar is-compact"><span class="live-preview-title">Live preview</span><span class="live-preview-bar-spring" /><button type="button" class="zl-desk-act live-preview-act" aria-label="Close preview"><X size={16} /></button></div>}
        <div class={`live-preview-stage is-idle${live ? " is-loaded" : ""} dock-at-bottom`}>
          {live && initial !== "offline" && <div class="sp-lp-app"><FakeApp /></div>}
          {initial === "offline" && <span class="sp-blank-note">Dev server stopped: the frame goes blank, nothing says why</span>}
          {initial === "setup" && <PreviewURLSetup value="localhost:5173" onInput={() => {}} onCommit={() => {}} onCancel={() => {}} canCancel recent={["localhost:3000"]} />}
          {initial === "error" && <PreviewErrorBanner message="Make http://100.106.132.36:8481 reachable from this device, then try again." onRetry={() => {}} onChangeURL={() => {}} />}
          {initial === "loading" && <PreviewLoading url="http://localhost:5173" />}
          {live && (
            <div class="live-preview-dock at-bottom" role="toolbar" aria-label="Preview controls">
              <button type="button" class="live-preview-dock-grip" aria-label="Move controls"><GripVertical size={16} /></button>
              <button type="button" class="zl-desk-act live-preview-act" aria-label="Close preview"><X size={16} /></button>
              <button type="button" class="zl-desk-act live-preview-act" aria-label="Back in preview"><ArrowLeft size={16} /></button>
              <button type="button" class="zl-desk-act live-preview-act" aria-label="Preview options"><More size={18} /></button>
              <span class="live-preview-bar-sep" />
              <button type="button" class={`zl-desk-act live-preview-act${initial === "inspect" ? " is-on" : ""}`} aria-label="Inspect"><MousePointerClick size={16} /></button>
              {initial === "inspect"
                ? <span class="live-preview-dock-hint" role="status">Tap an element</span>
                : <button type="button" class="live-preview-dock-write"><PencilLine size={14} />Write to Moa</button>}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

/* ═══ 4 · DESKTOP ════════════════════════════════════════════════════════ */

function DesktopP({ right }) {
  const [toast, say] = useToast();
  const [tab, setTab] = useState(right);
  return (
    <div class="sp-desk">
      <div class="sp-desk-side"><SidebarP density="desktop" say={say} /></div>
      <div class="sp-desk-main">
        <div class="sp-desk-head"><b>Fast mode on the status line</b><span class="sp-grow" /><span class="sp-ver">Opus · yolo · 41%</span></div>
        <div class="sp-desk-chat"><div class="sp-bd-msg is-user" /><div class="sp-bd-msg" /><div class="sp-bd-msg is-short" /><div class="sp-bd-tool" /></div>
        <div class="sp-bd-compose is-desk" />
      </div>
      <div class="sp-desk-right">
        <div class="sp-desk-tabs" role="tablist">
          {[["artifacts", "Artifacts"], ["preview", "Live preview"]].map(([k, l]) => (
            <button type="button" role="tab" aria-selected={tab === k} key={k} class={tab === k ? "is-on" : ""} onClick={() => setTab(k)}>{l}</button>
          ))}
        </div>
        <div class="sp-desk-panel">
          {tab === "artifacts" ? <ArtifactsP initial="reader" device="desktop" /> : <PreviewP initial="loaded" device="desktop" />}
        </div>
      </div>
      <Toast text={toast} />
    </div>
  );
}

/* ═══ LAB FRAME ══════════════════════════════════════════════════════════ */

const ZONES = [
  { id: "drawer", label: "Sidebar / Drawer", states: [] },
  { id: "artifacts", label: "Artifacts", states: [["list", "List"], ["reader", "Reader"], ["empty", "Empty"], ["error", "Error"]] },
  { id: "preview", label: "Live Preview", states: [["loaded", "Loaded"], ["inspect", "Inspecting"], ["loading", "Loading"], ["offline", "Server stopped"], ["error", "Didn’t start"], ["setup", "URL"]] },
  { id: "desktop", label: "Desktop", states: [["artifacts", "Artifacts"], ["preview", "Live preview"]] },
];

function actualSrc(zone, state, device) {
  const af = zone === "artifacts" && (state === "empty" || state === "error") ? `&af=${state}` : "";
  const surface = zone === "drawer" ? "drawer" : zone === "artifacts" ? (state === "reader" ? "reader" : "artifacts") : zone === "desktop" ? "artifacts" : "";
  const owner = zone === "drawer" ? "&owner=1" : "";
  return `?view=surfaces-actual&device=${device}&surface=${surface}${af}${owner}`;
}

function Frame({ w, h, children, scale = 1 }) {
  return (
    <div class="sp-fit" style={{ width: `${w * scale}px`, height: `${h * scale}px` }}>
      <div style={{ width: `${w}px`, height: `${h}px`, transform: `scale(${scale})`, transformOrigin: "0 0" }}>{children}</div>
    </div>
  );
}

function ActualFrame({ zone, state, device }) {
  if (zone === "preview" && device === "mobile") return <PreviewActual initial={state} />;
  const mobile = device === "mobile";
  return (
    <iframe class={`sp-iframe${mobile ? " is-phone" : " is-desk"}`} title="Actual" src={actualSrc(zone, state, mobile ? "mobile" : "desktop")} />
  );
}

function Proposal({ zone, state, device }) {
  if (device === "desktop") {
    return <div class="sp-desk-wrap"><DesktopP right={zone === "preview" ? "preview" : "artifacts"} key={`${zone}`} /></div>;
  }
  if (zone === "drawer") return <DrawerP />;
  if (zone === "artifacts") return <ArtifactsPhone initial={state} key={state} />;
  return <PreviewPhone initial={state} key={state} />;
}

const NOTES = {
  drawer: [
    "Head: one row, two identical 44px icon buttons (search, new). The Recent / By project switch left the head: it sits on the Active heading, where it acts.",
    "Doors: For you, Events and Tasks share one strip under the head. The foot keeps only Settings and the version.",
    "Owner rows: two lines at most. The folder name is gone from the row (it lives in the owner sheet).",
    "One status grammar: waiting (amber) beats unread (mauve) beats working (blue); one clause and one dot in the same place on every row. Idle owners are a single line.",
    "No ⋯ on every row: long-press (or the owner sheet) opens the actions. + New owner is a + on the Owners heading; Dormant is one quiet row.",
  ],
  artifacts: [
    "Reader head: today it shows the file name cut to “propues…” between two arrows and “1 of 5”. Proposed: back, the title with file · size · age, Share, ⋯. Prev/next move to a bottom pager in thumb reach.",
    "Share and Download are two different things now (native sheet vs. save); today one button says “Download or share”.",
    "List: search always visible, no per-row share button, thumb + title + file · size.",
    "Annotate and Send notes live in the bottom dock; sending says what it does and how many notes.",
    "Empty, error and moved-source states each have a next action (ask for a file / Retry / ask the agent to send it again).",
  ],
  preview: [
    "Always-visible address pill with a live status (Live · Connecting · Not answering); tap it to change the URL.",
    "Dock: back, reload, ⋯ (address + width), inspect, Write; Close is set apart at the far end so it is not next to Back.",
    "Reload is one tap, not two inside a menu. The width menu shows the current width.",
    "A stopped dev server now has a state and two actions; today the frame just goes blank.",
    "Write is one short word; after an Inspect pick it reads “About this” and the message head names the element.",
  ],
  desktop: [
    "Same sidebar grammar at 272px, plus the ⌘K hint on search.",
    "The right zone is one panel with two tabs (Artifacts · Live preview): never two surfaces stacked.",
    "Reader and preview rails reuse the phone's actions, so the logic behind each button is the same on both.",
    "Live Preview rail: address with status, reload, widths, Inspect, and Close set apart.",
  ],
};

export function SurfacesPolishLab() {
  const bare = readParam("bare", "") === "1";
  const [zone, setZone] = useState(readParam("zone", "drawer"));
  const [mode, setMode] = useState(readParam("mode", "compare"));
  const z = ZONES.find((x) => x.id === zone) || ZONES[0];
  const [state, setState] = useState(readParam("state", z.states[0]?.[0] || ""));
  const [device, setDevice] = useState(readParam("device", zone === "desktop" ? "desktop" : "mobile"));
  useEffect(() => { document.documentElement.classList.remove("mobile-locked"); }, []);
  const pickZone = (id) => {
    const nz = ZONES.find((x) => x.id === id);
    setZone(id); setState(nz.states[0]?.[0] || "");
    setDevice(id === "desktop" ? "desktop" : "mobile");
  };
  const desktop = device === "desktop";
  const actualEl = <ActualFrame zone={zone} state={state} device={device} />;
  const proposalEl = <Proposal zone={zone} state={state} device={device} />;

  if (bare) {
    return <div class={`sp-stage is-bare${desktop ? " is-desktop" : ""}`}>{mode === "actual" ? actualEl : proposalEl}</div>;
  }
  return (
    <div class="sp-stage">
      <div class="sp-bar">
        <span class="sp-bar-title">Surfaces polish <i>#2940 · proposal</i></span>
        <div class="sp-seg" role="tablist">
          {ZONES.map((x) => <button type="button" role="tab" aria-selected={zone === x.id} class={zone === x.id ? "is-on" : ""} key={x.id} onClick={() => pickZone(x.id)}>{x.label}</button>)}
        </div>
        <div class="sp-seg">
          {[["compare", "Actual vs Proposal"], ["actual", "Actual"], ["proposal", "Proposal"]].map(([k, l]) => <button type="button" class={mode === k ? "is-on" : ""} key={k} onClick={() => setMode(k)}>{l}</button>)}
        </div>
        {zone !== "desktop" && (
          <div class="sp-seg">
            {[["mobile", "390×844"], ["desktop", "Desktop"]].map(([k, l]) => <button type="button" class={device === k ? "is-on" : ""} key={k} onClick={() => setDevice(k)}>{l}</button>)}
          </div>
        )}
      </div>
      {z.states.length > 0 && (
        <div class="sp-states">
          {z.states.map(([k, l]) => <button type="button" class={state === k ? "is-on" : ""} key={k} onClick={() => setState(k)}>{l}</button>)}
        </div>
      )}
      <div class={`sp-canvas${desktop ? " is-desktop" : ""}`}>
        {(mode === "compare" || mode === "actual") && (
          <div class="sp-col"><h2 class="sp-col-h is-actual">Actual</h2>{actualEl}</div>
        )}
        {(mode === "compare" || mode === "proposal") && (
          <div class="sp-col"><h2 class="sp-col-h">Proposal</h2>{proposalEl}</div>
        )}
      </div>
      <ul class="sp-notes">{NOTES[zone].map((n) => <li key={n}>{n}</li>)}</ul>
    </div>
  );
}
