import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import {
  BookOpen, CheckSquare, ChevronDown, ChevronLeft, ChevronRight, Clock,
  Copy, Cpu, FileStack, Flag, Inbox, Layers, Monitor, Pencil, Plug,
  Plus, Search, Settings, SlidersHorizontal, Smartphone, Sparkles, X,
} from "lucide-preact";
import {
  AVATAR_COLORS, AVATAR_SHAPES, AVATAR_TONES, OwnerAvatar,
} from "../components/Owners/OwnerAvatar.jsx";
import { OwnerFace, faceBodyColor } from "../components/Owners/OwnerFace.jsx";
import "./owner-sheet-lab.css";

/* OwnerSheetLab — interactive design proposal for task #2928:
   1. THIS OWNER sheet (SessionPanel root)
   2. Overview subsection
   3. Edit owner subsection
   4. CommandPalette (Proposal #6: contextual verbs + jump to milestones)

   Production components (SessionPanel, Owners, CommandPalette) are untouched.
   Supports URL params for direct inspection & visual QA:
     ?view=owner-sheet&device=mobile|desktop&screen=sheet|overview|edit|palette&mode=proposal|current|compare&bare=1 */

const INITIAL_OWNER = {
  id: "own-moa",
  name: "Moa",
  dir: "~/dev/",
  base: "moa",
  codebase_key: "moa",
  shape: "squircle",
  color: "peach",
  tone: "deep",
  callLevel: "ask",
  canSendTo: ["own-winerim", "own-iread"],
  tokens: "142k",
  spend: "$1.84",
  contextPct: 42,
  cachePct: 98,
};

const OTHER_OWNERS = [
  { id: "own-winerim", name: "Winerim", shape: "circle", color: "mauve", tone: "deep", codebase_key: "winerim" },
  { id: "own-iread", name: "iRead", shape: "hexagon", color: "sky", tone: "deep", codebase_key: "iread" },
  { id: "own-infra", name: "Infra", shape: "diamond", color: "azure", tone: "deep", codebase_key: "infra" },
  { id: "own-landing", name: "Landing", shape: "pill", color: "mint", tone: "deep", codebase_key: "landing" },
];

const CHILD_SESSIONS = [
  {
    id: "s-1",
    group: "attention",
    title: "Fix mobile sheet dismiss gesture on nested scroll",
    state: "permission",
    brief: "Needs you — bash: go test ./pkg/serve/...",
    briefTone: "yellow",
    when: "2m",
  },
  {
    id: "s-2",
    group: "running",
    title: "Owner sheet & CommandPalette Lab proposal",
    state: "running",
    brief: "Building interactive views in catalog/owner-sheet-lab.jsx",
    briefTone: "neutral",
    when: "4m",
  },
  {
    id: "s-3",
    group: "running",
    title: "Book freshness check against verified_commit",
    state: "running",
    brief: "Running unit tests for pkg/book/search.go",
    briefTone: "neutral",
    when: "11m",
  },
  {
    id: "s-4",
    group: "idle",
    title: "Quote in chat: selection highlight on iOS Safari",
    state: "idle",
    unseen: true,
    brief: "Finished · 2 files changed, ready for QA",
    briefTone: "mauve",
    when: "38m",
  },
  {
    id: "s-5",
    group: "idle",
    title: "Trim prefix tokens in deferred built-in tools",
    state: "idle",
    brief: "Saved draft · -2.1k tokens measured",
    briefTone: "neutral",
    when: "2h",
  },
  {
    id: "s-6",
    group: "idle",
    title: "Audit flaky TestReviewRevocationIsASendBoundary",
    state: "idle",
    brief: "Idle · Waiting for trace log",
    briefTone: "neutral",
    when: "5h",
  },
];

const MILESTONES = [
  { id: "m-1", kind: "user", label: "You", text: "Revisa la hoja THIS OWNER en móvil y monta propuesta en el Lab", when: "21:08" },
  { id: "m-2", kind: "verify", label: "Verify", text: "check-fields: ok (104 files, 12 exceptions)", when: "21:14" },
  { id: "m-3", kind: "user", label: "You", text: "Integra también la propuesta #6 en CommandPalette", when: "21:19" },
  { id: "m-4", kind: "error", label: "Error", text: "esbuild: unresolved import ../Owners/OwnerFace", when: "21:22" },
  { id: "m-5", kind: "compact", label: "Compact", text: "Context compacted 78% → 34% (saved 61k tokens)", when: "21:27" },
  { id: "m-6", kind: "verify", label: "Verify", text: "Playwright visual QA: 5/5 captures passed", when: "21:31" },
];

const RECENT_ITEMS = [
  { id: "r-1", kind: "owner", name: "Moa", sub: "~/dev/moa", shape: "squircle", color: "peach", tone: "deep", when: "now" },
  { id: "r-2", kind: "session", name: "Fix mobile sheet dismiss gesture", sub: "moa · needs you", dot: "yellow", when: "2m" },
  { id: "r-3", kind: "owner", name: "Winerim", sub: "~/dev/winerim", shape: "circle", color: "mauve", tone: "deep", when: "8m" },
  { id: "r-4", kind: "session", name: "Book freshness against verified_commit", sub: "moa · running", dot: "blue", when: "11m" },
  { id: "r-5", kind: "session", name: "Quote in chat on iOS Safari", sub: "moa · unread", dot: "mauve", when: "38m" },
];

const CALL_HELP = {
  never: "This owner will never ask to call you.",
  ask: "Shows a quiet request in For you before ringing.",
  ring: "Can ring your phone directly when blocked.",
};

function readParam(key, fallback) {
  if (typeof location === "undefined") return fallback;
  return new URLSearchParams(location.search).get(key) || fallback;
}

/* ── Backdrop Mockups (Phone Chat & Desktop Shell) ───────────────────────── */

function PhoneBackdrop({ owner }) {
  return (
    <div class="osl-backdrop-chat" aria-hidden="true">
      <div class="osl-status-bar">
        <span>21:34</span>
        <span>5G · 88%</span>
      </div>
      <div class="osl-chat-head">
        <OwnerAvatar shape={owner.shape} color={owner.color} tone={owner.tone} seedKey={owner.codebase_key} size={28} />
        <div>
          <div class="osl-chat-head-name">{owner.name}</div>
          <div class="osl-chat-head-sub">{owner.dir}{owner.base}</div>
        </div>
      </div>
      <div class="osl-chat-lines">
        <div class="osl-chat-msg is-user">
          Revisa la hoja THIS OWNER en móvil, Overview, Edit owner y CommandPalette en el Lab.
        </div>
        <div class="osl-chat-msg">
          He inspeccionado SessionPanel, Owners, EditOwner y CommandPalette. En móvil las 6 tarjetas separadas consumen demasiada altura…
        </div>
      </div>
    </div>
  );
}

/* ── 1. THIS OWNER SHEET ─────────────────────────────────────────────────── */

function ThisOwnerCurrent({ owner, onGo, onToast }) {
  return (
    <>
      <div class="osl-cur-head">
        <OwnerAvatar shape={owner.shape} color={owner.color} tone={owner.tone} seedKey={owner.codebase_key} size={24} />
        <span class="osl-cur-eyebrow">This owner</span>
        <button type="button" class="osl-icon-btn is-raised" aria-label="Close" onClick={() => onToast("Close sheet")}>
          <X size={16} />
        </button>
      </div>
      <div class="osl-cur-body">
        <div class="osl-cur-id">
          <div class="osl-cur-id-name">{owner.name}</div>
          <div class="osl-cur-id-path">
            <span style={{ color: "var(--zl-t4)" }}>{owner.dir}</span>{owner.base}
          </div>
        </div>
        <dl class="osl-cur-facts">
          <div class="osl-cur-fact">
            <dt>Tokens</dt>
            <dd>{owner.tokens}</dd>
          </div>
          <div class="osl-cur-fact">
            <dt>Spend</dt>
            <dd>{owner.spend}</dd>
          </div>
        </dl>
        <div class="osl-cur-cards">
          <button type="button" class="osl-cur-card" onClick={() => onToast("Open Tasks")}>
            <CheckSquare size={15} style={{ color: "var(--zl-t3)" }} />
            <span>Tasks</span>
            <span class="osl-cur-card-v">2 open · 1 for you</span>
            <ChevronRight size={13} style={{ color: "var(--zl-t4)" }} />
          </button>
          <button type="button" class="osl-cur-card" onClick={() => onGo("overview")}>
            <Layers size={15} style={{ color: "var(--zl-t3)" }} />
            <span>Overview</span>
            <ChevronRight size={13} style={{ marginLeft: "auto", color: "var(--zl-t4)" }} />
          </button>
          <button type="button" class="osl-cur-card" onClick={() => onToast("Open Book")}>
            <BookOpen size={15} style={{ color: "var(--zl-t3)" }} />
            <span>Book</span>
            <ChevronRight size={13} style={{ marginLeft: "auto", color: "var(--zl-t4)" }} />
          </button>
          <button type="button" class="osl-cur-card" onClick={() => onToast("Open Usage")}>
            <Clock size={15} style={{ color: "var(--zl-t3)" }} />
            <span>Usage</span>
            <span class="osl-cur-card-v">{owner.contextPct}% ctx</span>
            <ChevronRight size={13} style={{ color: "var(--zl-t4)" }} />
          </button>
          <button type="button" class="osl-cur-card" onClick={() => onToast("Open MCP")}>
            <Plug size={15} style={{ color: "var(--zl-t3)" }} />
            <span>MCP</span>
            <span class="osl-cur-card-v">3 ready</span>
            <ChevronRight size={13} style={{ color: "var(--zl-t4)" }} />
          </button>
          <button type="button" class="osl-cur-card" onClick={() => onToast("Open Artifacts")}>
            <FileStack size={15} style={{ color: "var(--zl-t3)" }} />
            <span>Artifacts</span>
            <span class="osl-cur-card-v">6 files</span>
            <ChevronRight size={13} style={{ color: "var(--zl-t4)" }} />
          </button>
        </div>
      </div>
    </>
  );
}

function ThisOwnerProposal({ owner, onGo, onToast }) {
  return (
    <>
      <div class="osl-p-head">
        <OwnerAvatar shape={owner.shape} color={owner.color} tone={owner.tone} seedKey={owner.codebase_key} size={38} />
        <div class="osl-p-head-id">
          <div class="osl-p-head-row">
            <span class="osl-p-name">{owner.name}</span>
            <span class="osl-p-role">Owner</span>
          </div>
          <div class="osl-p-path">{owner.dir}<b>{owner.base}</b></div>
        </div>
        <div class="osl-p-head-acts">
          <button
            type="button"
            class="osl-icon-btn"
            aria-label="Edit owner"
            title="Edit owner"
            onClick={() => onGo("edit")}
          >
            <Pencil size={15} />
          </button>
          <button type="button" class="osl-icon-btn is-raised" aria-label="Close" onClick={() => onToast("Close sheet")}>
            <X size={16} />
          </button>
        </div>
      </div>

      {/* Studio: numbers live directly under the head, quiet and compact */}
      <div class="osl-stats" aria-label="Owner telemetry">
        <div class="osl-stat">
          <span class="osl-stat-k">Tokens</span>
          <span class="osl-stat-v is-ok">{owner.tokens}</span>
        </div>
        <div class="osl-stat">
          <span class="osl-stat-k">Spend</span>
          <span class="osl-stat-v">{owner.spend}</span>
        </div>
        <div class="osl-stat">
          <span class="osl-stat-k">Context</span>
          <span class="osl-stat-v">{owner.contextPct}%</span>
        </div>
      </div>

      <div class="osl-body">
        <div class="osl-section-label"><span>Workspace</span></div>
        <div class="osl-group">
          <button type="button" class="osl-row" onClick={() => onGo("overview")}>
            <span class="osl-row-ico"><Layers size={15} /></span>
            <span class="osl-row-t">Overview</span>
            <span class="osl-row-v is-attn">
              <span class="osl-dot is-yellow" aria-hidden="true" />
              1 waiting · 2 running
            </span>
            <ChevronRight size={14} class="osl-row-chev" />
          </button>
          <button type="button" class="osl-row" onClick={() => onToast("Open Tasks")}>
            <span class="osl-row-ico"><CheckSquare size={15} /></span>
            <span class="osl-row-t">Tasks</span>
            <span class="osl-row-v">2 open · 1 for you</span>
            <ChevronRight size={14} class="osl-row-chev" />
          </button>
          <button type="button" class="osl-row" onClick={() => onToast("Open Book")}>
            <span class="osl-row-ico"><BookOpen size={15} /></span>
            <span class="osl-row-t">Book</span>
            <span class="osl-row-v">18 files</span>
            <ChevronRight size={14} class="osl-row-chev" />
          </button>
        </div>

        <div class="osl-section-label"><span>Session</span></div>
        <div class="osl-group">
          <button type="button" class="osl-row" onClick={() => onToast("Open Usage")}>
            <span class="osl-row-ico"><Clock size={15} /></span>
            <span class="osl-row-t">Usage</span>
            <span class="osl-row-v">{owner.cachePct}% cache</span>
            <ChevronRight size={14} class="osl-row-chev" />
          </button>
          <button type="button" class="osl-row" onClick={() => onToast("Open MCP")}>
            <span class="osl-row-ico"><Plug size={15} /></span>
            <span class="osl-row-t">MCP</span>
            <span class="osl-row-v is-good">
              <span class="osl-dot is-green" aria-hidden="true" />
              3 ready
            </span>
            <ChevronRight size={14} class="osl-row-chev" />
          </button>
          <button type="button" class="osl-row" onClick={() => onToast("Open Artifacts")}>
            <span class="osl-row-ico"><FileStack size={15} /></span>
            <span class="osl-row-t">Artifacts</span>
            <span class="osl-row-v">6 files</span>
            <ChevronRight size={14} class="osl-row-chev" />
          </button>
        </div>
      </div>
    </>
  );
}

/* ── 2. OVERVIEW SUBSECTION ──────────────────────────────────────────────── */

function OverviewCurrent({ onGo, onToast }) {
  return (
    <>
      <div class="osl-sub-head" style={{ borderBottom: "none" }}>
        <button type="button" class="osl-icon-btn" aria-label="Back" onClick={() => onGo("sheet")}>
          <ChevronLeft size={18} />
        </button>
        <span class="osl-sub-title">Overview</span>
        <button type="button" class="osl-icon-btn is-raised" aria-label="Close" onClick={() => onToast("Close sheet")}>
          <X size={16} />
        </button>
      </div>
      <div class="osl-body" style={{ paddingTop: "6px" }}>
        <button
          type="button"
          class="osl-head-action"
          style={{ marginBottom: "14px" }}
          onClick={() => onGo("edit")}
        >
          Edit owner
        </button>
        <div style={{ fontSize: "16px", fontWeight: 600, marginBottom: "14px" }}>
          <span style={{ color: "var(--blue)" }}>2 running</span>
          <span style={{ color: "var(--zl-t4)", margin: "0 6px" }}>·</span>
          <span style={{ color: "var(--zl-yellow)" }}>1 waiting</span>
        </div>
        {["attention", "running", "idle"].map((grp) => {
          const rows = CHILD_SESSIONS.filter((s) => s.group === grp);
          const label = grp === "attention" ? "Needs you" : grp === "running" ? "Running" : "Idle";
          return (
            <div key={grp} style={{ marginBottom: "12px" }}>
              <div class="osl-section-label">
                <span style={grp === "attention" ? { color: "var(--zl-t1)" } : undefined}>{label}</span>
                {grp === "attention"
                  ? <span class="osl-pal-badge">{rows.length}</span>
                  : <span class="osl-mono">{rows.length}</span>}
              </div>
              {rows.map((s) => (
                <button
                  key={s.id}
                  type="button"
                  class="osl-sess-row"
                  style={{ borderRadius: "10px" }}
                  onClick={() => onToast(`Open "${s.title}"`)}
                >
                  <span class={`osl-dot osl-sess-dot is-${s.state === "permission" ? "yellow" : s.state === "running" ? "blue" : s.unseen ? "mauve" : "muted"}`} />
                  <div class="osl-sess-main">
                    <div class="osl-sess-top">
                      <span class="osl-sess-title">{s.title}</span>
                      <span class="osl-sess-when">{s.when}</span>
                    </div>
                    <div class={`osl-sess-brief ${s.briefTone === "yellow" ? "is-yellow" : s.briefTone === "mauve" ? "is-mauve" : ""}`}>
                      {s.brief}
                    </div>
                  </div>
                </button>
              ))}
            </div>
          );
        })}
      </div>
    </>
  );
}

function OverviewProposal({ onGo, onToast }) {
  const [filter, setFilter] = useState("all");
  const [showIdle, setShowIdle] = useState(false);

  const attention = CHILD_SESSIONS.filter((s) => s.group === "attention");
  const running = CHILD_SESSIONS.filter((s) => s.group === "running");
  const idle = CHILD_SESSIONS.filter((s) => s.group === "idle");

  const showAttn = filter === "all" || filter === "attention";
  const showRun = filter === "all" || filter === "running";
  const showIdleSection = filter === "all" || filter === "idle";
  const idleExpanded = filter === "idle" || showIdle;

  return (
    <>
      <div class="osl-sub-head">
        <button type="button" class="osl-icon-btn" aria-label="Back to owner" onClick={() => onGo("sheet")}>
          <ChevronLeft size={18} />
        </button>
        <span class="osl-sub-title">Overview</span>
        <button type="button" class="osl-head-action" onClick={() => onGo("edit")}>
          <Pencil size={13} />
          Edit
        </button>
        <button type="button" class="osl-icon-btn is-raised" aria-label="Close" onClick={() => onToast("Close sheet")}>
          <X size={16} />
        </button>
      </div>

      <div class="osl-body">
        <div class="osl-filter-bar" role="tablist" aria-label="Filter sessions">
          <button
            type="button"
            class={`osl-pill-btn${filter === "all" ? " is-on" : ""}`}
            onClick={() => setFilter("all")}
          >
            All · {CHILD_SESSIONS.length}
          </button>
          <button
            type="button"
            class={`osl-pill-btn is-attn${filter === "attention" ? " is-on" : ""}`}
            onClick={() => setFilter(filter === "attention" ? "all" : "attention")}
          >
            <span class="osl-dot is-yellow" aria-hidden="true" />
            {attention.length} waiting
          </button>
          <button
            type="button"
            class={`osl-pill-btn${filter === "running" ? " is-on" : ""}`}
            onClick={() => setFilter(filter === "running" ? "all" : "running")}
          >
            <span class="osl-dot is-blue" aria-hidden="true" />
            {running.length} running
          </button>
          <button
            type="button"
            class={`osl-pill-btn${filter === "idle" ? " is-on" : ""}`}
            onClick={() => setFilter(filter === "idle" ? "all" : "idle")}
          >
            {idle.length} idle
          </button>
        </div>

        {showAttn && (
          <>
            <div class="osl-section-label">
              <span style={{ color: "var(--zl-t1)" }}>Needs you</span>
              <span class="osl-pal-badge">{attention.length}</span>
            </div>
            <div class="osl-sess-group is-attn">
              {attention.map((s) => (
                <button key={s.id} type="button" class="osl-sess-row" onClick={() => onToast(`Open "${s.title}"`)}>
                  <span class="osl-dot osl-sess-dot is-yellow" />
                  <div class="osl-sess-main">
                    <div class="osl-sess-top">
                      <span class="osl-sess-title">{s.title}</span>
                      <span class="osl-sess-when">{s.when}</span>
                    </div>
                    <div class="osl-sess-brief is-yellow">{s.brief}</div>
                  </div>
                </button>
              ))}
            </div>
          </>
        )}

        {showRun && (
          <>
            <div class="osl-section-label">
              <span>Running</span>
              <span class="osl-mono">{running.length}</span>
            </div>
            <div class="osl-sess-group">
              {running.map((s) => (
                <button key={s.id} type="button" class="osl-sess-row" onClick={() => onToast(`Open "${s.title}"`)}>
                  <span class="osl-dot osl-sess-dot is-blue" />
                  <div class="osl-sess-main">
                    <div class="osl-sess-top">
                      <span class="osl-sess-title">{s.title}</span>
                      <span class="osl-sess-when">{s.when}</span>
                    </div>
                    <div class="osl-sess-brief">{s.brief}</div>
                  </div>
                </button>
              ))}
            </div>
          </>
        )}

        {showIdleSection && (
          <>
            {filter === "all" ? (
              <button type="button" class="osl-disclosure" onClick={() => setShowIdle((v) => !v)}>
                <span>Idle &amp; finished · {idle.length} (1 unread)</span>
                <ChevronDown size={15} style={{ transform: idleExpanded ? "rotate(180deg)" : "none", transition: "transform 160ms ease" }} />
              </button>
            ) : (
              <div class="osl-section-label">
                <span>Idle &amp; finished</span>
                <span class="osl-mono">{idle.length}</span>
              </div>
            )}
            {idleExpanded && (
              <div class="osl-sess-group">
                {idle.map((s) => (
                  <button key={s.id} type="button" class="osl-sess-row" onClick={() => onToast(`Open "${s.title}"`)}>
                    <span class={`osl-dot osl-sess-dot is-${s.unseen ? "mauve" : "muted"}`} />
                    <div class="osl-sess-main">
                      <div class="osl-sess-top">
                        <span class="osl-sess-title">{s.title}</span>
                        <span class="osl-sess-when">{s.when}</span>
                      </div>
                      <div class={`osl-sess-brief ${s.briefTone === "mauve" ? "is-mauve" : ""}`}>{s.brief}</div>
                    </div>
                  </button>
                ))}
              </div>
            )}
          </>
        )}
      </div>
    </>
  );
}

/* ── 3. EDIT OWNER SUBSECTION ────────────────────────────────────────────── */

function EditOwnerCurrent({ owner, onChangeOwner, onGo, onToast }) {
  const [name, setName] = useState(owner.name);
  return (
    <>
      <div class="osl-sub-head" style={{ borderBottom: "none" }}>
        <button type="button" class="osl-icon-btn" aria-label="Back to Overview" onClick={() => onGo("overview")}>
          <ChevronLeft size={18} />
        </button>
        <span class="osl-sub-title">Edit owner</span>
        <button type="button" class="osl-icon-btn is-raised" aria-label="Close" onClick={() => onToast("Close sheet")}>
          <X size={16} />
        </button>
      </div>
      <div class="osl-edit-body">
        <div style={{ display: "flex", flexDirection: "column", alignItems: "center", gap: "8px", padding: "6px 0" }}>
          <OwnerAvatar shape={owner.shape} color={owner.color} tone={owner.tone} seedKey={owner.codebase_key} size={64} />
          <span style={{ fontSize: "16px", fontWeight: 600 }}>{name || "Owner"}</span>
        </div>
        <div>
          <div class="osl-field-lbl" style={{ marginBottom: "6px" }}>Shape</div>
          <div class="osl-shape-grid">
            {AVATAR_SHAPES.map((s) => (
              <button
                key={s}
                type="button"
                class={`osl-swatch${owner.shape === s ? " is-on" : ""}`}
                onClick={() => onChangeOwner({ ...owner, shape: s })}
              >
                <OwnerFace shape={s} color={owner.color} tone={owner.tone} seedKey={owner.codebase_key} muted={owner.shape !== s} gaze={[0, 0]} size={30} />
              </button>
            ))}
          </div>
        </div>
        <div>
          <div class="osl-field-lbl" style={{ marginBottom: "6px" }}>Colour</div>
          <div class="osl-color-row">
            {AVATAR_COLORS.map((c) => (
              <button
                key={c.id}
                type="button"
                class={`osl-swatch${owner.color === c.id ? " is-on" : ""}`}
                onClick={() => onChangeOwner({ ...owner, color: c.id })}
              >
                <span class="osl-color-dot" style={{ "--sw-c": faceBodyColor(c.id, owner.tone) }} />
              </button>
            ))}
          </div>
        </div>
        <div>
          <div class="osl-field-lbl" style={{ marginBottom: "6px" }}>Tone</div>
          <div class="osl-color-row" style={{ justifyContent: "flex-start", gap: "8px" }}>
            {AVATAR_TONES.map((t) => (
              <button
                key={t}
                type="button"
                class={`osl-swatch${owner.tone === t ? " is-on" : ""}`}
                onClick={() => onChangeOwner({ ...owner, tone: t })}
              >
                <span class="osl-color-dot" style={{ "--sw-c": faceBodyColor(owner.color, t) }} />
              </button>
            ))}
          </div>
        </div>
        <label style={{ display: "flex", flexDirection: "column", gap: "6px" }}>
          <span class="osl-field-lbl">Name</span>
          <input
            type="text"
            class="osl-input"
            value={name}
            onInput={(e) => setName(e.currentTarget.value)}
            aria-label="Owner name"
          />
        </label>
        <button
          type="button"
          class="osl-btn-primary"
          onClick={() => {
            onChangeOwner({ ...owner, name: name.trim() || owner.name });
            onToast("Saved changes");
            onGo("overview");
          }}
        >
          Save changes
        </button>
      </div>
    </>
  );
}

function EditOwnerProposal({ owner, onChangeOwner, onGo, onToast }) {
  const [draft, setDraft] = useState({
    name: owner.name,
    shape: owner.shape,
    color: owner.color,
    tone: owner.tone,
    canSendTo: owner.canSendTo,
  });
  const [pickTab, setPickTab] = useState("shape"); // "shape" | "color"
  const [addingTarget, setAddingTarget] = useState(false);

  const dirty = draft.name.trim() !== owner.name
    || draft.shape !== owner.shape
    || draft.color !== owner.color
    || draft.tone !== owner.tone
    || draft.canSendTo.join(",") !== owner.canSendTo.join(",");

  const targets = OTHER_OWNERS.filter((o) => draft.canSendTo.includes(o.id));
  const candidates = OTHER_OWNERS.filter((o) => !draft.canSendTo.includes(o.id));

  return (
    <>
      <div class="osl-sub-head">
        <button type="button" class="osl-icon-btn" aria-label="Back to Overview" onClick={() => onGo("overview")}>
          <ChevronLeft size={18} />
        </button>
        <span class="osl-sub-title">Edit owner</span>
        <button type="button" class="osl-icon-btn is-raised" aria-label="Close" onClick={() => onToast("Close sheet")}>
          <X size={16} />
        </button>
      </div>

      <div class="osl-edit-body">
        {/* Identity header: Avatar + Name immediately reachable at the top */}
        <div class="osl-id-card">
          <div class="osl-id-avatar-wrap">
            <OwnerAvatar
              shape={draft.shape}
              color={draft.color}
              tone={draft.tone}
              seedKey={owner.codebase_key}
              size={44}
              follow
            />
          </div>
          <label class="osl-id-name-col">
            <span class="osl-field-lbl">Name</span>
            <input
              type="text"
              class="osl-input"
              value={draft.name}
              onInput={(e) => setDraft({ ...draft, name: e.currentTarget.value })}
              aria-label="Owner name"
            />
          </label>
        </div>

        {/* Compact Appearance card: tabbed Shape / Colour & Tone */}
        <div class="osl-card">
          <div class="osl-card-head">
            <span class="osl-field-lbl">Appearance</span>
            <div class="osl-tabs-sm" role="tablist" aria-label="Appearance attribute">
              <button
                type="button"
                class={`osl-tab-sm${pickTab === "shape" ? " is-on" : ""}`}
                onClick={() => setPickTab("shape")}
              >
                Shape
              </button>
              <button
                type="button"
                class={`osl-tab-sm${pickTab === "color" ? " is-on" : ""}`}
                onClick={() => setPickTab("color")}
              >
                Colour &amp; tone
              </button>
            </div>
          </div>

          {pickTab === "shape" ? (
            <div class="osl-shape-grid" role="radiogroup" aria-label="Avatar shape">
              {AVATAR_SHAPES.map((s) => (
                <button
                  key={s}
                  type="button"
                  role="radio"
                  aria-checked={draft.shape === s}
                  aria-label={s}
                  class={`osl-swatch${draft.shape === s ? " is-on" : ""}`}
                  onClick={() => setDraft({ ...draft, shape: s })}
                >
                  <OwnerFace
                    shape={s}
                    color={draft.color}
                    tone={draft.tone}
                    seedKey={owner.codebase_key}
                    muted={draft.shape !== s}
                    gaze={[0, 0]}
                    size={28}
                  />
                </button>
              ))}
            </div>
          ) : (
            <>
              <div class="osl-color-row" role="radiogroup" aria-label="Avatar colour">
                {AVATAR_COLORS.map((c) => (
                  <button
                    key={c.id}
                    type="button"
                    role="radio"
                    aria-checked={draft.color === c.id}
                    aria-label={c.id}
                    class={`osl-swatch${draft.color === c.id ? " is-on" : ""}`}
                    onClick={() => setDraft({ ...draft, color: c.id })}
                  >
                    <span class="osl-color-dot" style={{ "--sw-c": faceBodyColor(c.id, draft.tone) }} />
                  </button>
                ))}
              </div>
              <div class="osl-tone-row" role="radiogroup" aria-label="Avatar tone">
                {AVATAR_TONES.map((t) => (
                  <button
                    key={t}
                    type="button"
                    role="radio"
                    aria-checked={draft.tone === t}
                    class={`osl-tone-btn${draft.tone === t ? " is-on" : ""}`}
                    onClick={() => setDraft({ ...draft, tone: t })}
                  >
                    <span class="osl-color-dot" style={{ width: "14px", height: "14px", "--sw-c": faceBodyColor(draft.color, t) }} />
                    {t}
                  </button>
                ))}
              </div>
            </>
          )}
        </div>

        {/* Can send tasks to: compact chips */}
        <div class="osl-card">
          <div class="osl-card-head">
            <span class="osl-field-lbl">Can send tasks to</span>
            <span class="osl-card-meta">{targets.length} allowed</span>
          </div>
          <div class="osl-chips">
            {targets.map((o) => (
              <span class="osl-chip" key={o.id}>
                <OwnerAvatar shape={o.shape} color={o.color} tone={o.tone} seedKey={o.codebase_key} size={20} />
                <span>{o.name}</span>
                <button
                  type="button"
                  class="osl-chip-x"
                  aria-label={`Remove ${o.name}`}
                  onClick={() => setDraft({ ...draft, canSendTo: draft.canSendTo.filter((id) => id !== o.id) })}
                >
                  <X size={13} />
                </button>
              </span>
            ))}
            {candidates.length > 0 && (
              <button type="button" class="osl-chip-add" onClick={() => setAddingTarget((v) => !v)}>
                {addingTarget ? <X size={13} /> : <Plus size={13} />}
                {addingTarget ? "Done" : "Add"}
              </button>
            )}
          </div>
          {addingTarget && candidates.length > 0 && (
            <div class="osl-chips" style={{ paddingTop: "4px", borderTop: "1px solid var(--zl-line)" }}>
              {candidates.map((o) => (
                <button
                  key={o.id}
                  type="button"
                  class="osl-chip-add"
                  style={{ borderStyle: "solid", borderColor: "var(--zl-line-2)" }}
                  onClick={() => setDraft({ ...draft, canSendTo: [...draft.canSendTo, o.id] })}
                >
                  <OwnerAvatar shape={o.shape} color={o.color} tone={o.tone} seedKey={o.codebase_key} size={18} />
                  <span>{o.name}</span>
                  <Plus size={12} />
                </button>
              ))}
            </div>
          )}
        </div>

        {/* Calls from this owner: explicitly labeled "Applies immediately" */}
        <div class="osl-card">
          <div class="osl-card-head">
            <span class="osl-field-lbl">Calls from this owner</span>
            <span class="osl-card-meta">Applies immediately</span>
          </div>
          <div class="osl-call-seg" role="radiogroup" aria-label="Calls from this owner">
            {[
              { id: "never", label: "Never" },
              { id: "ask", label: "Ask first" },
              { id: "ring", label: "Ring" },
            ].map((opt) => (
              <button
                key={opt.id}
                type="button"
                role="radio"
                aria-checked={owner.callLevel === opt.id}
                class={`osl-call-opt${owner.callLevel === opt.id ? " is-on" : ""}`}
                onClick={() => {
                  onChangeOwner({ ...owner, callLevel: opt.id });
                  onToast(`Calls set to "${opt.label}"`);
                }}
              >
                {opt.label}
              </button>
            ))}
          </div>
          <p class="osl-hint">{CALL_HELP[owner.callLevel]}</p>
        </div>
      </div>

      {/* Sticky thumb-reachable save footer */}
      <div class="osl-sticky-foot">
        {dirty && (
          <button
            type="button"
            class="osl-btn-ghost"
            onClick={() => setDraft({
              name: owner.name,
              shape: owner.shape,
              color: owner.color,
              tone: owner.tone,
              canSendTo: owner.canSendTo,
            })}
          >
            Reset
          </button>
        )}
        <button
          type="button"
          class="osl-btn-primary"
          disabled={!dirty || !draft.name.trim()}
          onClick={() => {
            onChangeOwner({
              ...owner,
              name: draft.name.trim(),
              shape: draft.shape,
              color: draft.color,
              tone: draft.tone,
              canSendTo: draft.canSendTo,
            });
            onToast("Owner updated");
            onGo("overview");
          }}
        >
          {dirty ? "Save changes" : "Saved"}
        </button>
      </div>
    </>
  );
}

/* ── 4. COMMAND PALETTE (§6 Contextual Verbs + Milestones) ───────────────── */

function PaletteCurrent({ isMobile, onToast }) {
  const [q, setQ] = useState("");
  const filtered = RECENT_ITEMS.filter((r) => !q || r.name.toLowerCase().includes(q.toLowerCase()));
  return (
    <>
      <div class="osl-pal-in-row">
        <Search size={16} style={{ color: "var(--zl-t4)", flex: "none" }} />
        <input
          type="text"
          class="osl-pal-input"
          placeholder="Search sessions…"
          value={q}
          onInput={(e) => setQ(e.currentTarget.value)}
          aria-label="Search sessions"
        />
      </div>
      <div class="osl-pal-list">
        <div class="osl-pal-grp">Recent</div>
        {filtered.map((r, i) => (
          <button
            key={r.id}
            type="button"
            class={`osl-pal-row${i === 0 ? " is-sel" : ""}`}
            onClick={() => onToast(`Open ${r.name}`)}
          >
            {r.kind === "owner" ? (
              <OwnerAvatar shape={r.shape} color={r.color} tone={r.tone} seedKey={r.name} size={22} />
            ) : (
              <span class={`osl-dot is-${r.dot}`} style={{ margin: "0 7px" }} />
            )}
            <span class="osl-pal-name">{r.name}</span>
            <span class="osl-pal-meta">{r.when}</span>
          </button>
        ))}
        <div class="osl-pal-grp">Actions</div>
        <button type="button" class="osl-pal-row" onClick={() => onToast("New session")}>
          <span class="osl-pal-ico"><Plus size={14} /></span>
          <span class="osl-pal-name">New session</span>
          {!isMobile && <span class="osl-pal-kbd">⌘N</span>}
        </button>
        <button type="button" class="osl-pal-row" onClick={() => onToast("Pair phone")}>
          <span class="osl-pal-ico"><Smartphone size={14} /></span>
          <span class="osl-pal-name">Pair phone</span>
        </button>
      </div>
      {!isMobile && (
        <div class="osl-pal-foot">
          <span>{filtered.length} sessions · 2 actions</span>
          <div class="osl-pal-foot-hints">
            <span>↵ Open</span>
            <span>Esc Close</span>
          </div>
        </div>
      )}
    </>
  );
}

function PaletteProposal({ owner, isMobile, onGo, onToast }) {
  const [query, setQuery] = useState("");
  const [scope, setScope] = useState("all"); // "all" | "context" | "sessions"
  const [step, setStep] = useState("root"); // "root" | "milestones"
  const [sel, setSel] = useState(0);
  const inputRef = useRef(null);

  const contextVerbs = useMemo(() => [
    { id: "v-overview", label: "Open Overview", meta: "1 waiting · 2 running", attn: true, icon: Layers, run: () => onGo("overview") },
    { id: "v-tasks", label: "Open Tasks", meta: "2 open · 1 for you", icon: CheckSquare, run: () => onToast("Opened Tasks for Moa") },
    { id: "v-book", label: "Open Book", meta: "PROJECT.md", icon: BookOpen, run: () => onToast("Opened Moa Book") },
    { id: "v-milestones", label: "Jump to milestone…", meta: `${MILESTONES.length} milestones`, icon: Flag, run: () => { setStep("milestones"); setQuery(""); setSel(0); } },
    { id: "v-model", label: "Change model", meta: "Opus 4 · medium", icon: Cpu, run: () => onToast("Model selector opened") },
    { id: "v-compact", label: "Compact context", meta: `${owner.contextPct}% · ${owner.tokens}`, icon: Sparkles, run: () => onToast("Compacting context…") },
    { id: "v-edit", label: "Edit owner", meta: "Name, face, calls", icon: Pencil, run: () => onGo("edit") },
    { id: "v-copy", label: "Copy session ID", meta: "s_moa_owner", icon: Copy, run: () => onToast("Copied s_moa_owner") },
  ], [owner, onGo, onToast]);

  const goToVerbs = useMemo(() => [
    { id: "g-foryou", label: "For you", badge: "3", icon: Inbox, run: () => onToast("Navigated to For you") },
    { id: "g-tasks", label: "All tasks", meta: "12 open", icon: CheckSquare, run: () => onToast("Navigated to All tasks") },
    { id: "g-new", label: "New session", kbd: "⌘N", icon: Plus, run: () => onToast("New session flow") },
    { id: "g-settings", label: "Settings", icon: Settings, run: () => onToast("Opened Settings") },
  ], [onToast]);

  const q = query.trim().toLowerCase();

  const flatRows = useMemo(() => {
    if (step === "milestones") {
      return MILESTONES.filter((m) => !q || m.text.toLowerCase().includes(q) || m.label.toLowerCase().includes(q))
        .map((m) => ({ kind: "milestone", ...m }));
    }
    const out = [];
    const match = (s) => !q || s.toLowerCase().includes(q);
    if (scope === "all" || scope === "context") {
      const hits = contextVerbs.filter((v) => match(v.label) || (v.meta && match(v.meta)));
      // Without a query, keep the root list scannable (top 5 contextual verbs)
      const shown = q || scope === "context" ? hits : hits.slice(0, 5);
      if (shown.length) {
        out.push({ kind: "group", label: `This owner · ${owner.name}` });
        for (const v of shown) out.push({ kind: "verb", ...v });
      }
    }
    if (scope === "all") {
      const hits = goToVerbs.filter((v) => match(v.label));
      if (hits.length) {
        out.push({ kind: "group", label: "Go to" });
        for (const v of hits) out.push({ kind: "verb", ...v });
      }
    }
    if (scope === "all" || scope === "sessions") {
      const hits = RECENT_ITEMS.filter((r) => match(r.name) || match(r.sub));
      if (hits.length) {
        out.push({ kind: "group", label: q ? "Sessions & owners" : "Recent" });
        for (const r of hits) out.push({ kind: "recent", ...r });
      }
    }
    return out;
  }, [step, q, scope, contextVerbs, goToVerbs, owner.name]);

  const selectable = useMemo(() => flatRows.filter((r) => r.kind !== "group"), [flatRows]);
  useEffect(() => {
    if (sel >= selectable.length) setSel(Math.max(0, selectable.length - 1));
  }, [selectable.length, sel]);

  const onKeyDown = (e) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setSel((i) => (selectable.length ? (i + 1) % selectable.length : 0));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setSel((i) => (selectable.length ? (i - 1 + selectable.length) % selectable.length : 0));
    } else if (e.key === "Enter" && selectable[sel]) {
      e.preventDefault();
      const item = selectable[sel];
      if (item.kind === "verb") item.run();
      else if (item.kind === "milestone") onToast(`Jumped to ${item.label} (${item.when})`);
      else if (item.kind === "recent") onToast(`Opened ${item.name}`);
    } else if (e.key === "Escape" && step === "milestones") {
      e.preventDefault();
      setStep("root");
      setQuery("");
      setSel(0);
    }
  };

  let idxCounter = -1;

  return (
    <>
      {/* Context strip: anchors contextual verbs to the active owner/session */}
      <div class="osl-pal-ctx">
        {step === "milestones" ? (
          <>
            <button
              type="button"
              class="osl-pal-ctx-back"
              onClick={() => { setStep("root"); setQuery(""); setSel(0); inputRef.current?.focus(); }}
            >
              <ChevronLeft size={13} />
              Back
            </button>
            <span class="osl-pal-ctx-name">Jump to milestone</span>
            <span class="osl-pal-ctx-path" style={{ marginLeft: "auto" }}>{owner.name}</span>
          </>
        ) : (
          <>
            <OwnerAvatar shape={owner.shape} color={owner.color} tone={owner.tone} seedKey={owner.codebase_key} size={18} />
            <span class="osl-pal-ctx-name">{owner.name}</span>
            <span class="osl-pal-ctx-path">{owner.dir}{owner.base}</span>
            <span class="osl-mono" style={{ marginLeft: "auto", color: "var(--zl-t4)" }}>{owner.contextPct}% ctx</span>
          </>
        )}
      </div>

      <div class="osl-pal-in-row">
        <Search size={16} style={{ color: "var(--zl-t4)", flex: "none" }} />
        <input
          ref={inputRef}
          type="text"
          class="osl-pal-input"
          placeholder={step === "milestones" ? "Filter milestones…" : "Run a command or jump to session…"}
          value={query}
          onInput={(e) => { setQuery(e.currentTarget.value); setSel(0); }}
          onKeyDown={onKeyDown}
          aria-label="Command palette search"
        />
        {query && (
          <button
            type="button"
            class="osl-icon-btn"
            style={{ width: "28px", height: "28px" }}
            aria-label="Clear search"
            onClick={() => { setQuery(""); setSel(0); inputRef.current?.focus(); }}
          >
            <X size={14} />
          </button>
        )}
      </div>

      {/* Quick one-thumb scope pills on mobile */}
      {isMobile && step === "root" && (
        <div class="osl-pal-pills" role="tablist" aria-label="Palette scope">
          {[
            { id: "all", label: "All" },
            { id: "context", label: `This owner (${contextVerbs.length})` },
            { id: "sessions", label: "Sessions" },
          ].map((tab) => (
            <button
              key={tab.id}
              type="button"
              class={`osl-pill-btn${scope === tab.id ? " is-on" : ""}`}
              onClick={() => { setScope(tab.id); setSel(0); }}
            >
              {tab.label}
            </button>
          ))}
        </div>
      )}

      <div class="osl-pal-list">
        {flatRows.map((row) => {
          if (row.kind === "group") {
            return <div class="osl-pal-grp" key={`g-${row.label}`}>{row.label}</div>;
          }
          idxCounter += 1;
          const myIdx = idxCounter;
          const isSel = myIdx === sel;

          if (row.kind === "milestone") {
            return (
              <button
                key={row.id}
                type="button"
                class={`osl-pal-row${isSel ? " is-sel" : ""}`}
                onMouseEnter={() => setSel(myIdx)}
                onClick={() => onToast(`Jumped to ${row.label} (${row.when})`)}
              >
                <span class={`osl-ms-tag is-${row.kind === "milestone" ? row.id.includes("1") || row.id.includes("3") ? "user" : row.id.includes("4") ? "error" : row.id.includes("5") ? "compact" : "verify" : "user"}`}>
                  {row.label}
                </span>
                <span class="osl-pal-name">{row.text}</span>
                <span class="osl-pal-meta">{row.when}</span>
              </button>
            );
          }

          if (row.kind === "verb") {
            const Icon = row.icon;
            return (
              <button
                key={row.id}
                type="button"
                class={`osl-pal-row${isSel ? " is-sel" : ""}`}
                onMouseEnter={() => setSel(myIdx)}
                onClick={row.run}
              >
                <span class="osl-pal-ico"><Icon size={14} /></span>
                <span class="osl-pal-name">{row.label}</span>
                {row.badge && <span class="osl-pal-badge">{row.badge}</span>}
                {row.meta && <span class={`osl-pal-meta${row.attn ? " is-attn" : ""}`}>{row.meta}</span>}
                {!isMobile && row.kbd && <span class="osl-pal-kbd">{row.kbd}</span>}
              </button>
            );
          }

          return (
            <button
              key={row.id}
              type="button"
              class={`osl-pal-row${isSel ? " is-sel" : ""}`}
              onMouseEnter={() => setSel(myIdx)}
              onClick={() => onToast(`Opened ${row.name}`)}
            >
              {row.kind === "recent" && row.shape ? (
                <OwnerAvatar shape={row.shape} color={row.color} tone={row.tone} seedKey={row.name} size={22} />
              ) : (
                <span class={`osl-dot is-${row.dot || "muted"}`} style={{ margin: "0 7px" }} />
              )}
              <span class="osl-pal-name">{row.name}</span>
              <span class="osl-pal-meta">{row.when}</span>
            </button>
          );
        })}
        {selectable.length === 0 && (
          <div style={{ padding: "24px 12px", textAlign: "center", color: "var(--zl-t4)", fontSize: "13px" }}>
            No command or session matches “{query}”
          </div>
        )}
      </div>

      {!isMobile && (
        <div class="osl-pal-foot">
          <span>{selectable.length} items</span>
          <div class="osl-pal-foot-hints">
            <span>↑↓ Navigate</span>
            <span>↵ Run</span>
            <span>Esc {step === "milestones" ? "Back" : "Close"}</span>
          </div>
        </div>
      )}
    </>
  );
}

/* ── Phone & Desktop Frames ──────────────────────────────────────────────── */

function PhoneView({ owner, onChangeOwner, screen, variant, onGo, onToast }) {
  const isProposal = variant === "proposal";
  const isPalette = screen === "palette";
  const sheetClass = isPalette
    ? (isProposal ? "osl-msheet is-palette" : "osl-msheet is-current-palette")
    : (screen === "edit" || screen === "overview" ? "osl-msheet is-tall" : "osl-msheet");

  return (
    <div class="osl-phone osl-mobile">
      <PhoneBackdrop owner={owner} />
      <div class="osl-veil">
        <div class={sheetClass} role="dialog" aria-label={screen}>
          <div class="osl-grab" aria-hidden="true" />
          {screen === "sheet" && (
            isProposal
              ? <ThisOwnerProposal owner={owner} onGo={onGo} onToast={onToast} />
              : <ThisOwnerCurrent owner={owner} onGo={onGo} onToast={onToast} />
          )}
          {screen === "overview" && (
            isProposal
              ? <OverviewProposal onGo={onGo} onToast={onToast} />
              : <OverviewCurrent onGo={onGo} onToast={onToast} />
          )}
          {screen === "edit" && (
            isProposal
              ? <EditOwnerProposal owner={owner} onChangeOwner={onChangeOwner} onGo={onGo} onToast={onToast} />
              : <EditOwnerCurrent owner={owner} onChangeOwner={onChangeOwner} onGo={onGo} onToast={onToast} />
          )}
          {screen === "palette" && (
            isProposal
              ? <PaletteProposal owner={owner} isMobile onGo={onGo} onToast={onToast} />
              : <PaletteCurrent isMobile onToast={onToast} />
          )}
        </div>
      </div>
    </div>
  );
}

function DesktopView({ owner, onChangeOwner, screen, variant, onGo, onToast }) {
  const isProposal = variant === "proposal";
  const showPalette = screen === "palette";
  const dossierScreen = showPalette ? "sheet" : screen;

  return (
    <div class="osl-desk osl-desktop">
      {/* Left sidebar */}
      <aside class="osl-desk-rail">
        <div class="osl-desk-brand">
          <span>moa</span>
          <span class="osl-bar-badge">v0.49</span>
        </div>
        <button type="button" class="osl-desk-search" onClick={() => onGo("palette")}>
          <Search size={14} />
          <span>Search or run…</span>
          <kbd>⌘K</kbd>
        </button>
        <div class="osl-rail-section">Owners</div>
        <div class="osl-rail-item is-active">
          <OwnerAvatar shape={owner.shape} color={owner.color} tone={owner.tone} seedKey={owner.codebase_key} size={24} />
          <div class="osl-rail-txt">
            <span class="osl-rail-name">{owner.name}</span>
            <span class="osl-rail-sub" style={{ color: "var(--zl-yellow)" }}>1 waiting · 2 running</span>
          </div>
        </div>
        {OTHER_OWNERS.slice(0, 3).map((o) => (
          <div class="osl-rail-item" key={o.id}>
            <OwnerAvatar shape={o.shape} color={o.color} tone={o.tone} seedKey={o.codebase_key} size={24} />
            <div class="osl-rail-txt">
              <span class="osl-rail-name">{o.name}</span>
              <span class="osl-rail-sub">Idle</span>
            </div>
          </div>
        ))}
      </aside>

      {/* Center conversation */}
      <main class="osl-desk-main">
        <header class="osl-desk-head">
          <OwnerAvatar shape={owner.shape} color={owner.color} tone={owner.tone} seedKey={owner.codebase_key} size={24} />
          <span class="osl-desk-head-title">{owner.name}</span>
          <span class="osl-desk-head-path">{owner.dir}{owner.base}</span>
          <button type="button" class="osl-desk-head-btn" onClick={() => onGo("palette")}>
            <SlidersHorizontal size={13} />
            Commands · ⌘K
          </button>
        </header>
        <div class="osl-desk-stream">
          <div class="osl-desk-card is-user">
            Revisa la hoja <b>THIS OWNER</b> y sus subsecciones (<b>Overview</b>, <b>Edit owner</b> y <b>CommandPalette</b>) en móvil y escritorio, y monta una propuesta interactiva en el Lab.
          </div>
          <div class="osl-desk-card">
            La propuesta unifica identidad y cabecera en <b>THIS OWNER</b>, integra la telemetría en una tira compacta bajo la cabecera, agrupa las 6 filas en dos bloques con divisores finos (<b>Workspace</b> y <b>Session</b>), mueve <b>Edit</b> a la barra superior de <b>Overview</b>, coloca <b>Avatar + Nombre</b> arriba en <b>Edit owner</b> con pie pegajoso, e integra los verbos contextuales y salto a hitos (§6) en <b>CommandPalette</b>.
          </div>
        </div>
        <div class="osl-desk-composer">
          <span>Message {owner.name}…</span>
          <span class="osl-mono" style={{ color: "var(--zl-t3)" }}>Opus 4 · medium · 42%</span>
        </div>
      </main>

      {/* Right dossier */}
      <aside class="osl-desk-dossier">
        {dossierScreen === "sheet" && (
          isProposal
            ? <ThisOwnerProposal owner={owner} onGo={onGo} onToast={onToast} />
            : <ThisOwnerCurrent owner={owner} onGo={onGo} onToast={onToast} />
        )}
        {dossierScreen === "overview" && (
          isProposal
            ? <OverviewProposal onGo={onGo} onToast={onToast} />
            : <OverviewCurrent onGo={onGo} onToast={onToast} />
        )}
        {dossierScreen === "edit" && (
          isProposal
            ? <EditOwnerProposal owner={owner} onChangeOwner={onChangeOwner} onGo={onGo} onToast={onToast} />
            : <EditOwnerCurrent owner={owner} onChangeOwner={onChangeOwner} onGo={onGo} onToast={onToast} />
        )}
      </aside>

      {/* CommandPalette modal overlay when screen === "palette" */}
      {showPalette && (
        <div class="osl-desk-overlay" onClick={(e) => { if (e.target === e.currentTarget) onGo("sheet"); }}>
          <div class="osl-pal-desk" role="dialog" aria-label="Command palette">
            {isProposal
              ? <PaletteProposal owner={owner} isMobile={false} onGo={onGo} onToast={onToast} />
              : <PaletteCurrent isMobile={false} onToast={onToast} />}
          </div>
        </div>
      )}
    </div>
  );
}

/* ── Root Lab Page ───────────────────────────────────────────────────────── */

export function OwnerSheetLab() {
  const [device, setDevice] = useState(() => readParam("device", "mobile"));
  const [screen, setScreen] = useState(() => readParam("screen", "sheet"));
  const [mode, setMode] = useState(() => readParam("mode", "compare"));
  const bare = readParam("bare", "") === "1";

  const [owner, setOwner] = useState(INITIAL_OWNER);
  const [toast, setToast] = useState("");
  const toastTimer = useRef(null);

  const showToast = (msg) => {
    setToast(msg);
    if (toastTimer.current) clearTimeout(toastTimer.current);
    toastTimer.current = setTimeout(() => setToast(""), 2000);
  };

  // Global Cmd+K shortcut inside the Lab
  useEffect(() => {
    const onKey = (e) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setScreen((s) => (s === "palette" ? "sheet" : "palette"));
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const effectiveMode = bare ? (mode === "current" ? "current" : "proposal") : mode;

  return (
    <div class={`osl-stage${bare ? " is-bare" : ""}`}>
      {!bare && (
        <header class="osl-bar">
          <div class="osl-bar-title">
            <span>Owner Sheet &amp; Palette</span>
            <span class="osl-bar-badge">#2928</span>
          </div>

          <div class="osl-seg" role="group" aria-label="Screen">
            {[
              { id: "sheet", label: "1. This owner" },
              { id: "overview", label: "2. Overview" },
              { id: "edit", label: "3. Edit owner" },
              { id: "palette", label: "4. CommandPalette" },
            ].map((s) => (
              <button
                key={s.id}
                type="button"
                class={`osl-seg-btn${screen === s.id ? " is-on" : ""}`}
                onClick={() => setScreen(s.id)}
              >
                {s.label}
              </button>
            ))}
          </div>

          <div class="osl-seg" role="group" aria-label="Device">
            <button
              type="button"
              class={`osl-seg-btn${device === "mobile" ? " is-on" : ""}`}
              onClick={() => setDevice("mobile")}
            >
              <Smartphone size={13} />
              Mobile (390×844)
            </button>
            <button
              type="button"
              class={`osl-seg-btn${device === "desktop" ? " is-on" : ""}`}
              onClick={() => setDevice("desktop")}
            >
              <Monitor size={13} />
              Desktop
            </button>
          </div>

          <div class="osl-seg" role="group" aria-label="Mode">
            {[
              { id: "compare", label: "Compare" },
              { id: "proposal", label: "Proposal" },
              { id: "current", label: "Current (prod)" },
            ].map((m) => (
              <button
                key={m.id}
                type="button"
                class={`osl-seg-btn${effectiveMode === m.id ? " is-on" : ""}`}
                onClick={() => setMode(m.id)}
              >
                {m.label}
              </button>
            ))}
          </div>
        </header>
      )}

      <div class="osl-canvas">
        {device === "mobile" ? (
          effectiveMode === "compare" ? (
            <div class="osl-compare">
              <div class="osl-col">
                <div class="osl-col-label">
                  <span>Current (prod)</span>
                  <span class="osl-col-pill is-cur">Reference</span>
                </div>
                <PhoneView owner={owner} onChangeOwner={setOwner} screen={screen} variant="current" onGo={setScreen} onToast={showToast} />
              </div>
              <div class="osl-col">
                <div class="osl-col-label">
                  <span>Proposal</span>
                  <span class="osl-col-pill is-new">Studio / Linear craft</span>
                </div>
                <PhoneView owner={owner} onChangeOwner={setOwner} screen={screen} variant="proposal" onGo={setScreen} onToast={showToast} />
              </div>
            </div>
          ) : (
            <PhoneView owner={owner} onChangeOwner={setOwner} screen={screen} variant={effectiveMode} onGo={setScreen} onToast={showToast} />
          )
        ) : (
          <DesktopView
            owner={owner}
            onChangeOwner={setOwner}
            screen={screen}
            variant={effectiveMode === "current" ? "current" : "proposal"}
            onGo={setScreen}
            onToast={showToast}
          />
        )}
      </div>

      {toast && !bare && (
        <div class="osl-toast" role="status">
          <span class="osl-dot is-mauve" aria-hidden="true" />
          <span>{toast}</span>
        </div>
      )}
    </div>
  );
}
