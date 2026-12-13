import { useState, useEffect, useMemo, useRef, useCallback } from "preact/hooks";
import {
  Search, Plus, LayoutGrid, MessageSquare, CornerDownLeft,
  ArrowLeft, Folder, FolderOpen, ChevronRight, Smartphone, Check,
  Paperclip, Link2, BookOpen, CheckSquare, Copy, Cpu, Flag, Inbox,
  Layers, Pencil, Settings, Sparkles, Terminal,
} from "lucide-preact";
import { store } from "../../data/store.js";
import { useStore } from "../../hooks/useStore.js";
import { usePresence } from "../../hooks/usePresence.js";
import { useSheetDismiss } from "../../hooks/useSheetDismiss.js";
import { MOTION } from "../../hooks/motion.js";
import { api } from "../../data/api.js";
import { closePalette } from "../../data/palette.js";
import { openDrawer } from "../../data/drawer.js";
import { chooseShareSession } from "../../data/share.js";
import { shareComposerText } from "../../data/share-target.js";
import { openPulsePairing } from "../../data/pulse-pairing-panel.js";
import { openQuickShell } from "../../data/quick-shell.js";
import { openSessionPanel, ownerOverviewVerdict } from "../../data/session-panel.js";
import { openForYouView, forYouCount } from "../../data/for-you.js";
import { openTasksView } from "../../data/tasks-view.js";
import { openGlobalSettings } from "../../data/providers.js";
import { fuzzyMatch, fuzzyMatchIndices } from "../../data/fuzzy.js";
import {
  configureSession, createSession, execCommand, resumeSession,
} from "../../data/session-actions.js";
import { assignToTile, openSession } from "../../data/tile-actions.js";
import { navigate } from "../../data/router.js";
import { allTileIds, findTile } from "../../data/tileTree.js";
import { addToast } from "../../data/notifications.js";
import {
  sessionTitle, sessionDisplayDotState, isRecentSession, projectLabel,
  tildify, expandHome, basename, modelCodename,
} from "../../data/util/format.js";
import { ordinarySessions, sessionSearchMatch } from "../../data/util/project-sessions.js";
import { modLabel } from "../../data/util/shortcut.js";
import { OwnerAvatarFor } from "../Owners/OwnerAvatar.jsx";
import { SearchSnippet } from "../MessageSearch/SearchSnippet.jsx";
import {
  MIN_QUERY_CHARS, SEARCH_DEBOUNCE_MS, queryTerms, requestMessageJump, searchAllMessages, searchWhen,
} from "../../data/message-search.js";
import { openOwnerConversation } from "../../data/owners.js";
import { ownerRows, ownerState } from "../../data/owners-model.js";
import { deriveModelSpecs } from "../../data/selectors.js";
import {
  activePaletteSession, defaultModelSpec, extractSessionMilestones, filterMilestones,
  modelStepItems, ownerPaletteFacts, recentRank, scrollToMilestone, stepBack,
} from "./command-palette-model.js";
import "./CommandPalette.css";

// ── Cached capabilities (workspaceRoot / homeDir / defaultModel). Module-level
// so it's fetched once across every palette open (getCaps pattern from the old
// SPA + Composer.jsx). Models are cached lazily on first entry to create.
let _caps = null;
function getCaps() {
  if (_caps) return Promise.resolve(_caps);
  return fetch("/api/capabilities", { headers: { "X-Moa-Request": "1" } })
    .then((r) => r.json())
    .then((c) => { _caps = c; return c; })
    .catch(() => ({}));
}
let _models = null;
function getModels() {
  if (_models) return Promise.resolve(_models);
  return fetch("/api/models", { headers: { "X-Moa-Request": "1" } })
    .then((r) => r.json())
    .then((m) => { _models = Array.isArray(m) ? m : []; return _models; })
    .catch(() => []);
}
// Pinned models come from the same preference the ModelSelector's stars write
// (/api/model-preferences), so the palette's model step opens on the user's
// go-to models instead of a second, palette-only notion of "favourite". Cached
// like caps/models: read-only here — pinning stays in the ModelSelector.
let _pinnedIDs = null;
function getPinnedIDs() {
  if (_pinnedIDs) return Promise.resolve(_pinnedIDs);
  return api("GET", "/api/model-preferences")
    .then((prefs) => { _pinnedIDs = prefs?.pinned_models || []; return _pinnedIDs; })
    .catch(() => []);
}

// ── Pure path helpers — ported verbatim from the old SPA's NewSessionSheet.
// tildify/expandHome/basename moved to data/util/format.js once the mobile
// drawer's new-session screen needed the same ~ handling; parentDir and
// truncMiddle stay here because only the palette's rows use them.
function parentDir(p) {
  const parts = p.split("/").filter(Boolean);
  parts.pop();
  return "/" + parts.join("/");
}
function truncMiddle(path, home, max = 40) {
  const s = tildify(path, home);
  if (s.length <= max) return s;
  const parts = s.split("/");
  let head = parts[0];
  if (parts.length > 3 && (parts[0] + "/" + parts[1]).length + 4 < max / 2) {
    head = parts[0] + "/" + parts[1];
  }
  const headSegs = head.split("/").length;
  let tailStart = parts.length - 1;
  while (tailStart - 1 > headSegs - 1) {
    const cand = parts.slice(tailStart - 1).join("/");
    if ((head + "/…/" + cand).length <= max) tailStart--; else break;
  }
  let tail = parts.slice(tailStart).join("/");
  let out = head + "/…/" + tail;
  if (out.length > max) {
    tail = "…" + tail.slice(tail.length - Math.max(0, max - head.length - 4));
    out = head + "/" + tail;
  }
  return out;
}
function relativeWhen(ms) {
  if (!ms) return "";
  const diff = Date.now() - ms;
  const m = Math.floor(diff / 60000);
  if (m < 1) return "now";
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  if (h < 24) return `${h}h`;
  const d = Math.floor(h / 24);
  if (d < 7) return `${d}d`;
  return `${Math.floor(d / 7)}w`;
}

// letterTone picks one of a few quiet tile colours from a name, so the same
// conversation keeps its colour from one search to the next.
const LETTER_TONES = ["mauve", "peach", "green", "blue", "teal", "pink"];
function letterTone(name) {
  let h = 0;
  for (const ch of String(name || "")) h = (h * 31 + ch.codePointAt(0)) >>> 0;
  return LETTER_TONES[h % LETTER_TONES.length];
}

// modelSpec builds the "provider/id" spec createSession/configureSession send
// over the wire (matches ConversationScreen.deriveModelSpecs + FullModelSpec).
function modelSpec(m) {
  return m.provider ? `${m.provider}/${m.id}` : m.id;
}

// liveStatus derives the one-line status column (spec §7). It reads ONLY fields
// the poll / WS already put on state.sessions — no invented fields. Rich text
// degrades to the simple state when the richer datum is absent. Returns
// { text, tone } where tone 'y' paints it yellow (needs-you).
function liveStatus(sess) {
  const st = sess.state || "idle";
  if (st === "permission" || sess.pendingPerm) {
    const tool = sess.pendingPerm?.tool_name;
    return { text: tool ? `needs you — ${tool}` : "needs you", tone: "y" };
  }
  if (st === "error") {
    return { text: sess.error ? String(sess.error) : "error", tone: "" };
  }
  if (st === "saved") {
    return { text: "saved", tone: "" };
  }
  // running / idle: prefer the server's cheap brief when present, else a plain
  // state word (no gerund invention here — the brief is the rich datum).
  const brief = (sess.briefProgress || sess.briefAttempting || "").trim();
  if (brief) return { text: brief, tone: "" };
  if (st === "running") return { text: "running…", tone: "" };
  return { text: "idle", tone: "" };
}

// paneOf maps a sessionId → its 1-based pane index (for the P*n* badge), or
// null when the session isn't currently in a tile.
function paneOf(tree, sessionId) {
  const ids = allTileIds(tree);
  for (let i = 0; i < ids.length; i++) {
    const t = findTile(tree, ids[i]);
    if (t && t.sessionId === sessionId) return i + 1;
  }
  return null;
}

// Highlight — wraps fuzzy-matched characters of `text` (against lowercased
// query) in <span class="hl">. When the match came from another field
// (cwd/model) there are no title indices, so it renders plain.
function Highlight({ text, query }) {
  if (!query) return <>{text}</>;
  const idx = fuzzyMatchIndices(query, text.toLowerCase());
  if (!idx || idx.length === 0) return <>{text}</>;
  const set = new Set(idx);
  const out = [];
  let run = "";
  let hl = false;
  for (let i = 0; i < text.length; i++) {
    const on = set.has(i);
    if (on !== hl && run) {
      out.push(hl ? <span class="hl" key={i}>{run}</span> : run);
      run = "";
    }
    hl = on;
    run += text[i];
  }
  if (run) out.push(hl ? <span class="hl" key="last">{run}</span> : run);
  return <>{out}</>;
}

const CAP_NO_QUERY = 8; // spec §2 — cap the no-query session list; scroll for more
const PALETTE_CLOSED = Object.freeze({ sessions: {}, tileTree: null, focusedTile: null, owners: null });

// shareSummary — the one line that says WHAT is being placed, so the list of
// sessions is not a question without a subject. Names the files (the useful
// datum: you shared a specific thing) and falls back to the shared text.
export function shareSummary(share) {
  const files = share?.files || [];
  if (files.length === 1) return files[0].name;
  if (files.length > 1) return `${files.length} files · ${files.map((f) => f.name).join(", ")}`;
  const text = shareComposerText(share).replace(/\s+/g, " ").trim();
  return text.length > 80 ? `${text.slice(0, 79)}…` : text;
}

// CommandPalette — the ⌘K palette. One ranked list of sessions + actions
// (no modes), plus a create-session step. Mounted ONCE globally in app.jsx,
// outside the view switch, so it's the same organism over conversation / grid /
// mobile. While open it reads the live session list from the store; while
// closed the selector returns a frozen empty snapshot so a stream token does
// not rebuild the palette.
// `share` turns the palette into the destination picker for something shared
// INTO moa from another app (data/share.js). It is the SAME search step —
// the same ranked session list, the same search, the same rows and keyboard —
// with the actions removed (you cannot pair a phone with a file in your hand)
// and one verb instead: put this in that conversation's composer. A second
// chassis listing sessions is exactly what the drawer/palette split already
// taught us not to build.
export function CommandPalette({
  open,
  onClose,
  context = "conversation",
  focusedPane = null,
  initialStep = "search",
  share = null,
}) {
  // Mounted through the exit so the veil can lift and the sheet can settle
  // back down (motion language, rule 2). The phone sheet is a large surface
  // and takes the longer exit; the desktop palette is a small one.
  const isMobile = context === "mobile";
  const presence = usePresence(open, isMobile ? MOTION.exitBase : MOTION.exitFast);
  const leaving = presence.leaving ? " is-leaving" : "";
  // The phone sheet swipes down to dismiss from anywhere on it; a focused field
  // keeps its own touches (caret, selection).
  const dismiss = useSheetDismiss({ onClose });
  // Subscribed while MOUNTED, not while open: the rows must stay on the sheet
  // as it leaves, or the list empties one frame before the surface goes.
  const live = useStore((s) => (presence.mounted ? s : null));
  const state = live || PALETTE_CLOSED;
  const sharing = !!share;

  const [step, setStep] = useState(initialStep);
  const [query, setQuery] = useState("");
  const [scope, setScope] = useState("all");
  const [selectedIdx, setSelectedIdx] = useState(0);
  // MESSAGES: what the project indexes (pkg/recall) hold for the query.
  const [messageHits, setMessageHits] = useState({ q: "", matches: [], hasMore: false });

  // create-step state
  const [caps, setCaps] = useState(_caps || {});
  const [models, setModels] = useState(_models || []);
  const [model, setModel] = useState("");
  // Mirrors `model` for the async default seeding, which must read the value
  // as of its resolution, not as of the effect that started it.
  const modelRef = useRef("");
  modelRef.current = model;
  const [pinnedIDs, setPinnedIDs] = useState(_pinnedIDs || []);
  const [exploreDir, setExploreDir] = useState("");
  const [dirFilter, setDirFilter] = useState("");
  const [browseEntries, setBrowseEntries] = useState([]);
  const [loadingDir, setLoadingDir] = useState(false);
  const [browseErr, setBrowseErr] = useState(false);
  const [creating, setCreating] = useState(false);

  const inputRef = useRef(null);
  const listRef = useRef(null);
  const openerRef = useRef(null);
  // Synchronous in-flight guard against double-activation: reactive state
  // (`creating`) doesn't settle between two fast Enter presses, so a double
  // Enter would fire createSession/resumeSession/assignToTile twice.
  const inFlightRef = useRef(false);
  // Set when the model step is opened so the cursor can land on the current
  // model once its rows exist (see the effect below).
  const syncModelSelectionRef = useRef(false);
  // The create-step query parked while the model step is open (see goToModel).
  const createQueryRef = useRef("");
  const homeDir = caps.homeDir || "";
  const serverCwd = caps.workspaceRoot || "";

  // On open: remember the opener (to restore focus on close), reset transient
  // state, fetch caps, and focus the input next frame (spec §6/§9).
  useEffect(() => {
    if (!open) return;
    openerRef.current = document.activeElement;
    setStep(sharing ? "search" : initialStep);
    setQuery("");
    setScope("all");
    setSelectedIdx(0);
    setCreating(false);
    inFlightRef.current = false;
    setBrowseErr(false);
    getCaps().then(setCaps);
    requestAnimationFrame(() => inputRef.current?.focus());
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, initialStep]);

  // Restore focus to the opener when the palette closes.
  useEffect(() => {
    if (open) return;
    const el = openerRef.current;
    if (el && typeof el.focus === "function") el.focus();
  }, [open]);

  // Entering the create step: lazy-load models, seed the browse root + default
  // model, refocus the (now cleared) input. Coming BACK from the model step is
  // not an entry — the browsed directory the user already picked must survive
  // choosing a model.
  const prevStepRef = useRef(initialStep);
  useEffect(() => {
    const cameFromModel = prevStepRef.current === "model";
    prevStepRef.current = step;
    if (!open || step !== "create" || cameFromModel) return;
    setQuery("");
    setSelectedIdx(0);
    setExploreDir(serverCwd || homeDir || "/");
    setDirFilter("");
    // Seed the default from BOTH answers at once: the server's default model
    // is in caps, but only the catalogue can tell whether that spec exists, and
    // whichever request lands second must not overwrite an explicit choice —
    // hence modelRef instead of the value captured by this effect.
    Promise.all([getCaps(), getModels()]).then(([c, m]) => {
      setModels(m);
      if (modelRef.current) return;
      const def = defaultModelSpec(c, deriveModelSpecs(m));
      if (def) setModel(def);
    });
    requestAnimationFrame(() => inputRef.current?.focus());
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, step]);

  // Entering a model step: fetch catalog/pinned if not yet loaded.
  useEffect(() => {
    if (!open || (step !== "model" && step !== "sessionModel")) return;
    getPinnedIDs().then(setPinnedIDs);
    if (!models.length) getModels().then(setModels);
  }, [open, step]);

  // Messages are a server search, so they follow the query at a pause rather
  // than per key, and an answer for an older query is dropped.
  const messageQuery = open && step === "search" && !sharing ? query.trim() : "";
  useEffect(() => {
    if (messageQuery.length < MIN_QUERY_CHARS) {
      setMessageHits((h) => (h.q || h.matches.length ? { q: "", matches: [], hasMore: false } : h));
      return undefined;
    }
    let live = true;
    const timer = setTimeout(() => {
      searchAllMessages(messageQuery, { limit: 10 })
        .then((res) => { if (live) setMessageHits({ q: messageQuery, matches: res?.matches || [], hasMore: !!res?.has_more }); })
        .catch(() => { if (live) setMessageHits({ q: messageQuery, matches: [], hasMore: false }); });
    }, SEARCH_DEBOUNCE_MS);
    return () => { live = false; clearTimeout(timer); };
  }, [messageQuery]);

  // ── SEARCH: recent-projects for the create step (dedupe basename) ───────────
  const recents = useMemo(() => {
    const byCwd = {};
    for (const sess of ordinarySessions(Object.values(state.sessions))) {
      const cwd = sess.cwd || "";
      if (!cwd) continue;
      const updated = sess.updated || 0;
      if (!byCwd[cwd] || updated > byCwd[cwd].updated) byCwd[cwd] = { cwd, updated };
    }
    if (serverCwd && !byCwd[serverCwd]) byCwd[serverCwd] = { cwd: serverCwd, updated: 0, isDefault: true };
    else if (serverCwd && byCwd[serverCwd]) byCwd[serverCwd].isDefault = true;
    const list = Object.values(byCwd).sort((a, b) => {
      if (a.isDefault) return -1;
      if (b.isDefault) return 1;
      return b.updated - a.updated;
    });
    const baseCounts = {};
    for (const r of list) baseCounts[basename(r.cwd)] = (baseCounts[basename(r.cwd)] || 0) + 1;
    for (const r of list) {
      const base = basename(r.cwd);
      r.name = base;
      r.ctx = baseCounts[base] > 1 ? basename(parentDir(r.cwd)) + " / " : "";
    }
    return list;
  }, [state.sessions, serverCwd]);

  // Debounced /api/fs/complete for the create-step explorer (ported from the
  // old NewSessionSheet: trailing slash = "list this dir", cancelled on cleanup
  // so a stale response can't clobber a newer directory).
  useEffect(() => {
    if (!open || step !== "create" || !exploreDir) return;
    let cancelled = false;
    setLoadingDir(true);
    setBrowseErr(false);
    const timer = setTimeout(() => {
      fetch("/api/fs/complete?path=" + encodeURIComponent(exploreDir + "/"), { headers: { "X-Moa-Request": "1" } })
        .then((r) => r.json())
        .then((data) => {
          if (cancelled) return;
          setBrowseEntries(Array.isArray(data.entries) ? data.entries : []);
          setLoadingDir(false);
        })
        .catch(() => { if (!cancelled) { setBrowseEntries([]); setLoadingDir(false); setBrowseErr(true); } });
    }, 130);
    return () => { cancelled = true; clearTimeout(timer); };
  }, [open, step, exploreDir]);

  // goToCreate — the ONE way into "new session" from the palette. On desktop
  // that is the palette's own create step, on every width. The phone used to
  // hand this over to a second screen inside the SessionDrawer -- a whole
  // other chassis carrying its own copy of the project list, its own back
  // button and, as it turned out, its own copy of the bugs: the double-create
  // guard had to be fixed here and was never fixed there. One create flow,
  // and on a phone it is already a bottom sheet.
  const goToCreate = useCallback(() => {
    setStep("create");
  }, []);

  // Active conversation context for contextual verbs & Jump-to-milestone.
  const activeSession = useMemo(
    () => (sharing ? null : activePaletteSession(state, context, focusedPane)),
    [state, context, focusedPane, sharing],
  );
  const activeOwner = useMemo(() => {
    if (!activeSession || activeSession.kind !== "owner") return null;
    return ownerRows(state.owners?.list || [], state.sessions).find((o) => o.session_id === activeSession.id) || null;
  }, [activeSession, state.owners, state.sessions]);
  const milestones = useMemo(
    () => (activeSession ? extractSessionMilestones(activeSession) : []),
    [activeSession],
  );
  const forYouPending = useMemo(() => forYouCount(state), [state]);

  const goToMilestones = useCallback(() => {
    setQuery("");
    setSelectedIdx(0);
    setStep("milestones");
    requestAnimationFrame(() => inputRef.current?.focus());
  }, []);

  const goToSessionModel = useCallback(() => {
    setQuery("");
    setSelectedIdx(0);
    syncModelSelectionRef.current = true;
    setStep("sessionModel");
    requestAnimationFrame(() => inputRef.current?.focus());
  }, []);

  // Contextual panel/milestone actions need the conversation view mounted
  // (grid, tasks, and For you have no dossier or transcript of their own).
  const openInConversation = useCallback((sid, page) => {
    onClose();
    if (context === "grid" || store.get().view) {
      navigate(null, { session: sid });
    }
    if (page) openSessionPanel(sid, page);
  }, [context, onClose]);

  // ── Contextual verbs for the active session / owner ────────────────────────
  const contextActions = useMemo(() => {
    if (!activeSession || sharing) return [];
    const sid = activeSession.id;
    const list = [];
    if (activeOwner) {
      const ov = ownerOverviewVerdict(activeOwner);
      list.push({
        id: "__ctx-overview",
        label: "Open Overview",
        sublabel: ov.text || "Owner sessions",
        metaAttn: ov.warn,
        icon: <Layers size={14} />,
        run: () => openInConversation(sid, "overview"),
      });
    }
    list.push({
      id: "__ctx-tasks",
      label: "Open Tasks",
      sublabel: "Session checklist",
      icon: <CheckSquare size={14} />,
      run: () => openInConversation(sid, "tasks"),
    });
    if (activeOwner) {
      list.push({
        id: "__ctx-book",
        label: "Open Book",
        sublabel: "PROJECT.md",
        icon: <BookOpen size={14} />,
        run: () => openInConversation(sid, "book"),
      });
    }
    if (milestones.length > 0) {
      list.push({
        id: "__ctx-milestones",
        label: "Jump to milestone…",
        sublabel: `${milestones.length} milestone${milestones.length === 1 ? "" : "s"}`,
        icon: <Flag size={14} />,
        run: goToMilestones,
      });
    }
    list.push({
      id: "__ctx-model",
      label: "Change model",
      sublabel: activeSession.model ? modelCodename(activeSession.model) : "Switch model",
      icon: <Cpu size={14} />,
      run: goToSessionModel,
    });
    list.push({
      id: "__ctx-compact",
      label: "Compact context",
      sublabel: typeof activeSession.contextPercent === "number" && activeSession.contextPercent > 0
        ? `${Math.round(activeSession.contextPercent)}% used`
        : "Summarize history",
      icon: <Sparkles size={14} />,
      run: () => {
        onClose();
        execCommand(sid, "/compact")
          .then((res) => {
            if (res && res.ok === false) {
              addToast({ title: "Command failed", detail: res.message || "Could not compact context", type: "error" });
            } else {
              addToast({ title: "Compacting context…", type: "info" });
            }
          })
          .catch((e) => addToast({ title: "Could not compact context", detail: String(e?.message || e), type: "error" }));
      },
    });
    if (activeOwner) {
      list.push({
        id: "__ctx-edit-owner",
        label: "Edit owner",
        sublabel: "Name, face, calls",
        icon: <Pencil size={14} />,
        run: () => openInConversation(sid, "ownerEdit"),
      });
    }
    list.push({
      id: "__ctx-copy-id",
      label: "Copy session ID",
      sublabel: sid.slice(0, 12),
      icon: <Copy size={14} />,
      run: () => {
        onClose();
        const writeText = globalThis.navigator?.clipboard?.writeText;
        if (typeof writeText !== "function") {
          addToast({ title: "Clipboard unavailable", detail: sid, type: "error" });
          return;
        }
        Promise.resolve(writeText.call(globalThis.navigator.clipboard, sid))
          .then(() => addToast({ title: "Copied session ID", detail: sid, type: "info" }))
          .catch(() => addToast({ title: "Could not copy session ID", detail: sid, type: "error" }));
      },
    });
    return list;
  }, [activeSession, activeOwner, milestones.length, sharing, onClose, openInConversation, goToMilestones, goToSessionModel]);

  // ── Global navigation & utility actions ────────────────────────────────────
  const actions = useMemo(() => {
    const list = [];
    list.push({
      id: "__foryou", label: "For you", sublabel: "Questions & updates",
      badge: forYouPending > 0 ? String(forYouPending) : null,
      icon: <Inbox size={14} />, accent: "", shortcut: null,
      run: () => { onClose(); openForYouView(); },
    });
    list.push({
      id: "__all-tasks", label: "All tasks", sublabel: "Global checklist",
      icon: <CheckSquare size={14} />, accent: "", shortcut: null,
      run: () => { onClose(); openTasksView(); },
    });
    list.push({
      id: "__new", label: "New session…", sublabel: "pick project & model",
      icon: <Plus size={14} />, accent: "", shortcut: [modLabel, "N"],
      run: goToCreate,
    });
    if (context === "grid") {
      list.push({
        id: "__conversation", label: "Go to conversation", sublabel: "single-session view",
        icon: <MessageSquare size={14} />, accent: "blue", shortcut: [modLabel, "G"],
        run: () => { onClose(); navigate(null); },
      });
    } else if (context === "conversation") {
      list.push({
        id: "__grid", label: "Go to grid", sublabel: "multi-session view",
        icon: <LayoutGrid size={14} />, accent: "blue", shortcut: [modLabel, "G"],
        run: () => { onClose(); navigate("grid"); },
      });
    }
    list.push({
      id: "__settings", label: "Settings", sublabel: "Providers, voice, compaction",
      icon: <Settings size={14} />, accent: "", shortcut: null,
      run: () => { onClose(); openGlobalSettings(); },
    });
    list.push({
      id: "__quick-terminal", label: "Quick terminal", sublabel: "run a command or ask in plain words",
      icon: <Terminal size={14} />, accent: "", shortcut: null,
      run: () => { onClose(); openQuickShell(); },
    });
    list.push({
      id: "__pair-pulse", label: "Pair Pulse…", sublabel: "connect a phone via QR",
      icon: <Smartphone size={14} />, accent: "", shortcut: null,
      run: () => { onClose(); openPulsePairing(); },
    });
    return list;
  }, [context, forYouPending, onClose, goToCreate]);

  // ── Build the flat item list for the SEARCH step ───────────────────────────
  const searchItems = useMemo(() => {
    const q = query.toLowerCase().trim();
    const out = [];

    // Sessions (MRU). No query → recent, capped. Session rows use the same
    // word matcher as both session lists: sentence-length titles make command
    // fuzzy matching return distracting subsequence false positives. Actions
    // below deliberately retain their established command-palette fuzzy match.
    // Owner-created children are deliberately absent from the user's sidebar,
    // but the palette remains an explicit route to every conversation.
    const all = Object.values(state.sessions).filter((s) => (s.kind || "") !== "owner").sort((a, b) => (b.updated || 0) - (a.updated || 0));
    const sessRows = [];
    for (const sess of all) {
      const cwd = sess.cwd || "";
      const cwdLabel = projectLabel(cwd);
      const title = sessionTitle(sess);
      if (q) {
        if (!sessionSearchMatch(query, { ...sess, title, path: cwdLabel })) continue;
      } else {
        // Sessions an owner launched stay out of RECENT (they would push the
        // user's own down); typing anything brings them back.
        if (sess.origin === "owner" || !isRecentSession(sess)) continue;
      }
      sessRows.push({
        kind: "session",
        id: sess.id,
        title,
        dotState: sessionDisplayDotState(sess),
        live: liveStatus(sess),
        cwdLabel,
        when: relativeWhen(sess.updated),
        paneN: paneOf(state.tileTree, sess.id),
        saved: sess.state === "saved",
        origin: sess.origin || "",
        updated: sess.updated || 0,
        rank: recentRank(sess),
      });
    }
    // Project owners live in their own slice: their conversation is filtered
    // out above, so each owner appears once, as a row of its own. They join
    // the same list by recency, and are searchable by name or project. While
    // sharing they are the likeliest destination, so without a query every
    // owner is listed, ahead of the capped sessions, whatever its age.
    const ownerRows = [];
    for (const own of state.owners?.list || []) {
      if (!own.session_id) continue;
      const place = projectLabel(own.root || "");
      const facts = ownerPaletteFacts(own, state.sessions);
      if (q) {
        if (!sessionSearchMatch(query, { title: own.name, path: place, cwd: own.root })) continue;
      } else if (!sharing && !isRecentSession({ updated: facts.updated })) continue;
      ownerRows.push({
        kind: "owner",
        id: own.session_id,
        owner: own,
        title: own.name,
        cwdLabel: place,
        when: relativeWhen(facts.updated),
        updated: facts.updated,
        saved: facts.saved,
        rank: recentRank(facts.sess),
      });
    }
    const byRecency = (a, b) => (b.updated ?? 0) - (a.updated ?? 0);
    const byRankThenRecency = (a, b) => (b.rank ?? 0) - (a.rank ?? 0) || byRecency(a, b);
    let cappedSessions;
    if (q) {
      cappedSessions = [...sessRows, ...ownerRows].sort(byRecency);
    } else if (sharing) {
      cappedSessions = [...ownerRows.sort(byRecency), ...sessRows.sort(byRecency).slice(0, CAP_NO_QUERY)];
    } else {
      cappedSessions = [...sessRows, ...ownerRows].sort(byRankThenRecency).slice(0, CAP_NO_QUERY);
    }
    const showCtx = !sharing && contextActions.length > 0 && (scope === "all" || scope === "context");
    const showGoTo = !sharing && scope === "all";
    const showSessions = sharing || scope === "all" || scope === "sessions";

    const ctxMatches = showCtx
      ? contextActions.filter((a) => !q || fuzzyMatch(q, a.label.toLowerCase()) || (a.sublabel && fuzzyMatch(q, a.sublabel.toLowerCase())))
      : [];
    const ctxShown = q || scope === "context" ? ctxMatches : ctxMatches.slice(0, 5);
    if (ctxShown.length) {
      const ctxTitle = activeOwner ? `This owner · ${activeOwner.name}` : "This session";
      out.push({ kind: "group", label: ctxTitle });
      for (const a of ctxShown) out.push({ kind: "action", ...a });
    }

    const actRows = showGoTo ? actions.filter((a) => !q || fuzzyMatch(q, a.label.toLowerCase())) : [];
    const goToBeforeRecent = !q && ctxShown.length > 0;
    if (actRows.length && goToBeforeRecent) {
      out.push({ kind: "group", label: "Go to" });
      for (const a of actRows) out.push({ kind: "action", ...a });
    }

    if (showSessions && cappedSessions.length) {
      out.push({ kind: "group", label: q ? "Sessions" : "Recent" });
      out.push(...cappedSessions);
    }

    // Messages that say what was typed, in any conversation: under the
    // conversations whose names match, since a name is the stronger hit.
    const messageRows = [];
    if (showGoTo && q && messageHits.q === query.trim()) {
      for (const m of messageHits.matches) {
        const own = m.owner_id ? (state.owners?.list || []).find((o) => o.id === m.owner_id) : null;
        messageRows.push({
          kind: "message",
          id: `msg:${m.session_id}:${m.message_id}`,
          sessionId: m.session_id,
          messageId: m.message_id,
          owner: own,
          title: m.owner_name || m.session_title || "Untitled session",
          when: searchWhen(m.timestamp),
          snippet: m.snippet || "",
        });
      }
    }
    if (messageRows.length) {
      const n = messageRows.length;
      out.push({ kind: "group", label: "Messages", count: `${n}${messageHits.hasMore ? "+" : ""} match${n === 1 && !messageHits.hasMore ? "" : "es"}` });
      out.push(...messageRows);
    }

    if (actRows.length && !goToBeforeRecent) {
      out.push({ kind: "group", label: "Go to" });
      for (const a of actRows) out.push({ kind: "action", ...a });
    }

    // Empty state (spec §7): zero session AND zero action hits → one selectable
    // "create from query" row (CORE fallback = open create with the query).
    const hasHits = (showSessions && cappedSessions.length > 0) || ctxShown.length > 0 || actRows.length > 0 || messageRows.length > 0;
    if (q && !hasHits) {
      out.push(sharing
        ? { kind: "note", text: `No session matches “${query}”` }
        : { kind: "create-from-query", query });
    }
    return out;
  }, [state.sessions, state.owners, state.tileTree, query, actions, contextActions, activeOwner, scope, sharing, messageHits]);

  // ── Build the flat item list for the CREATE step ───────────────────────────
  const createItems = useMemo(() => {
    const out = [];
    const raw = query;
    const isPath = raw.startsWith("/") || raw.startsWith("~");
    if (!isPath) {
      // Recents view: filter recent projects by basename / tildified path.
      const f = raw.toLowerCase().trim();
      const filtered = recents.filter(
        (r) => !f || basename(r.cwd).toLowerCase().includes(f) || tildify(r.cwd, homeDir).toLowerCase().includes(f),
      );
      if (filtered.length) {
        out.push({ kind: "group", label: "Recent projects" });
        for (const r of filtered) {
          out.push({
            kind: "project",
            cwd: r.cwd,
            display: truncMiddle(r.cwd, homeDir, 44),
            badge: r.isDefault ? "default" : null,
            when: relativeWhen(r.updated),
          });
        }
      }
    }
    // Browse view (path typed, or always show the current dir's children so the
    // explorer is reachable). Shown whenever there are entries or it's loading.
    const f = dirFilter.toLowerCase();
    const shown = browseEntries.filter((n) => !f || n.toLowerCase().startsWith(f));
    if (isPath || shown.length || loadingDir || browseErr) {
      out.push({ kind: "group", label: `Browse · ${tildify(exploreDir, homeDir)}` });
      if (browseErr) {
        out.push({ kind: "note", text: "Could not read this folder" , error: true });
      } else if (loadingDir && browseEntries.length === 0) {
        out.push({ kind: "note", text: "Loading…" });
      } else if (shown.length === 0) {
        out.push({ kind: "note", text: dirFilter ? `No folder starts with “${dirFilter}”` : "No subfolders — ⏎ creates here" });
      } else {
        for (const name of shown) {
          const full = exploreDir === "/" ? "/" + name : exploreDir + "/" + name;
          out.push({ kind: "dir", name, path: full });
        }
      }
    }
    return out;
  }, [query, recents, homeDir, dirFilter, browseEntries, loadingDir, browseErr, exploreDir]);

  // ── Build the flat item list for the MODEL step ────────────────────────────
  // Same rows/keyboard/search as every other step — the model choice is a step
  // of the palette, not a selector embedded inside it. Pinned first, then one
  // group per provider (ModelSelector's own reading order); a query filters
  // with its matcher (codename / name / alias / provider).
  const modelSpecs = useMemo(() => deriveModelSpecs(models), [models]);
  const modelItems = useMemo(
    () => modelStepItems(modelSpecs, pinnedIDs, query),
    [modelSpecs, pinnedIDs, query],
  );
  const milestoneItems = useMemo(() => {
    const hits = filterMilestones(milestones, query);
    if (!hits.length) {
      return [{ kind: "note", text: query.trim() ? `No milestones match “${query.trim()}”` : "No milestones in this conversation yet" }];
    }
    return [
      { kind: "group", label: `Milestones · ${hits.length}` },
      ...hits.map((m) => ({ ...m, kind: "milestone", msKind: m.kind })),
    ];
  }, [milestones, query]);

  const items = step === "create"
    ? createItems
    : (step === "model" || step === "sessionModel")
      ? modelItems
      : step === "milestones"
        ? milestoneItems
        : searchItems;

  // Selectable indices (skip groups / notes). selectedIdx indexes into this.
  const selectable = useMemo(
    () => items.filter((it) => it.kind !== "group" && it.kind !== "note"),
    [items],
  );

  // Entering the model step lands on the model already selected, so ⏎ is a
  // no-op instead of a silent change. It re-runs while the list is still
  // settling (the pinned preference arrives after the first paint and reorders
  // the rows) and stops the moment the user takes over the cursor by typing,
  // navigating or hovering.
  useEffect(() => {
    if ((step !== "model" && step !== "sessionModel") || !syncModelSelectionRef.current || !selectable.length) return;
    const currentSpec = step === "sessionModel" ? (activeSession?.model || "") : model;
    const at = selectable.findIndex((it) => it.spec?.id === currentSpec);
    setSelectedIdx(at > 0 ? at : 0);
  }, [step, selectable, model, activeSession?.model]);

  // The search footer says WHAT it counts: the sessions (owners included) and
  // the actions below them, not one opaque total.
  const searchCount = useMemo(() => {
    const n = (pred) => selectable.filter(pred).length;
    const sess = n((it) => it.kind === "session" || it.kind === "owner");
    const acts = n((it) => it.kind === "action");
    const msgs = n((it) => it.kind === "message");
    const parts = [];
    if (sess) parts.push(`${sess} session${sess === 1 ? "" : "s"}`);
    if (msgs) parts.push(`${msgs} message${msgs === 1 ? "" : "s"}`);
    if (acts) parts.push(`${acts} action${acts === 1 ? "" : "s"}`);
    return parts.length ? parts.join(" · ") : `${selectable.length} result${selectable.length === 1 ? "" : "s"}`;
  }, [selectable]);

  // Clamp selection when the list shrinks.
  useEffect(() => {
    if (selectedIdx >= selectable.length) setSelectedIdx(Math.max(0, selectable.length - 1));
  }, [selectable.length, selectedIdx]);

  // Scroll the selected row into view, and move the highlight to it.
  //
  // The highlight is ONE element that travels (the sidebar's segmented control
  // does the same thing, Sidebar.css:235). Painting .sel on each row instead
  // means the cursor blinks off one row and on at the next, which at the speed
  // people hold the arrow key reads as flicker rather than movement.
  useEffect(() => {
    const el = listRef.current?.querySelector(`[data-sel="${selectedIdx}"]`);
    if (el) el.scrollIntoView({ block: "nearest" });

    const list = listRef.current;
    if (!list) return;
    if (!el) { list.style.setProperty("--pal-cursor-opacity", "0"); return; }
    // offsetTop is relative to the list because .pal-list is positioned; a
    // rect would be viewport-relative and wrong the moment the list scrolls.
    list.style.setProperty("--pal-cursor-y", `${el.offsetTop}px`);
    list.style.setProperty("--pal-cursor-h", `${el.offsetHeight}px`);
    list.style.setProperty("--pal-cursor-opacity", "1");
  }, [selectedIdx, items]);

  // createTarget — the cwd the create bar will use: the selected project row's
  // cwd, else the navigated explore dir (spec §5).
  const createTarget = useMemo(() => {
    if (step !== "create") return "";
    const sel = selectable[selectedIdx];
    if (sel && sel.kind === "project") return sel.cwd;
    if (query.startsWith("/") || query.startsWith("~")) return exploreDir;
    if (sel && sel.kind === "dir") return exploreDir; // hovering a dir → parent as fallback
    return exploreDir || serverCwd;
  }, [step, selectable, selectedIdx, query, exploreDir, serverCwd]);

  // ── Session activation (verbs by context, spec §4) ──────────────────────────
  const activateSession = useCallback(async (item, secondary) => {
    if (inFlightRef.current) return;
    inFlightRef.current = true;
    const id = item.id;
    // A share is not "open this session": it hands the payload to that
    // session's composer (resuming it first if it was closed) and the owner
    // writes what to do with it there. Nothing is sent here.
    if (sharing) {
      const placed = await chooseShareSession(id);
      inFlightRef.current = false;
      if (placed) onClose();
      return;
    }
    // Saved sessions auto-resume once visible (afterVisibilityChange,
    // already ported) — assigning/opening is enough; resumeSession is only used
    // for the explicit conversation-open path so the reader gets immediate focus.
    try {
      if (item.kind === "owner" && item.saved) {
        // A closed owner is an unloaded session: loading it opens it.
        await resumeSession(id);
        if (secondary && context === "conversation") navigate("grid");
      } else if (context === "grid") {
        if (secondary) { openSession(id); onClose(); inFlightRef.current = false; navigate(null); return; }
        // focusedPane is a 1-based DFS index (for copy/footer); resolve it to the
        // real tileId — after presets/splits the ids don't line up with 1..N.
        const ids = allTileIds(store.get().tileTree);
        const tile = (focusedPane != null && ids[focusedPane - 1]) || store.get().focusedTile;
        assignToTile(tile, id);
      } else if (context === "conversation") {
        if (item.saved) { await resumeSession(id); } else { openSession(id); }
        if (secondary) navigate("grid");
      } else {
        // mobile
        if (item.saved) { await resumeSession(id); } else { openSession(id); }
      }
    } catch (e) {
      addToast({ title: "Could not open session", detail: String(e.message || e), type: "error" });
      inFlightRef.current = false;
      return;
    }
    inFlightRef.current = false;
    onClose();
  }, [context, focusedPane, onClose, sharing]);

  // A message opens its conversation and lands on it. An owner's conversation
  // is not in the ordinary roster, so it opens through the owner; a closed one
  // is reopened first. The jump waits in the store for that stream to mount.
  const activateMessage = useCallback(async (item) => {
    if (inFlightRef.current) return;
    inFlightRef.current = true;
    const id = item.sessionId;
    try {
      const sess = store.get().sessions[id];
      if (sess && sess.state !== "saved") openSession(id);
      else if (item.owner && !sess) openOwnerConversation(item.owner);
      else await resumeSession(id);
      if (context === "grid" || store.get().view) navigate(null, { session: id });
    } catch (e) {
      addToast({ title: "Could not open the conversation", detail: String(e.message || e), type: "error" });
      inFlightRef.current = false;
      return;
    }
    requestMessageJump(id, item.messageId, { terms: queryTerms(query) });
    inFlightRef.current = false;
    onClose();
  }, [context, onClose, query]);

  // ── Create a session on the chosen dir (spec §5) ────────────────────────────
  const doCreate = useCallback(async (dir) => {
    const cwd = dir || createTarget;
    if (!cwd || creating || inFlightRef.current) return;
    inFlightRef.current = true;
    setCreating(true);
    try {
      const opts = { cwd };
      if (model) opts.model = model;
      await createSession(opts);
      onClose();
    } catch (e) {
      addToast({ title: "Could not create session", detail: String(e.message || e), type: "error" });
      setCreating(false);
      inFlightRef.current = false;
    }
  }, [createTarget, creating, model, onClose]);

  // Enter a directory in the create explorer.
  const goToDir = useCallback((path) => {
    setExploreDir(path);
    setDirFilter("");
    setQuery(tildify(path, homeDir));
    setSelectedIdx(0);
  }, [homeDir]);

  // Open the model step (Change / ⌘M): the palette's own list + search, not a
  // second selector chrome on top of it. The create step's query is kept aside
  // so returning lands on the very project/directory it was left on.
  const goToModel = useCallback(() => {
    createQueryRef.current = query;
    setQuery("");
    setSelectedIdx(0);
    syncModelSelectionRef.current = true;
    setStep("model");
    requestAnimationFrame(() => inputRef.current?.focus());
  }, [query]);

  // Back to create with its query (and therefore its browsed directory)
  // restored — shared by choosing a model and by backing out of the step.
  const backToCreate = useCallback(() => {
    setQuery(createQueryRef.current);
    setSelectedIdx(0);
    setStep("create");
    requestAnimationFrame(() => inputRef.current?.focus());
  }, []);

  // Choose a model: in "create" it updates the draft model and returns to
  // create; in "sessionModel" it switches the active session's model live.
  const chooseModel = useCallback((spec) => {
    if (step === "sessionModel" && activeSession?.id) {
      onClose();
      configureSession(activeSession.id, { model: spec })
        .then(() => addToast({ title: `Model switched to ${modelCodename(spec)}`, type: "info" }))
        .catch((e) => addToast({ title: "Could not switch model", detail: String(e?.message || e), type: "error" }));
      return;
    }
    setModel(spec);
    backToCreate();
  }, [step, activeSession?.id, onClose, backToCreate]);

  const activateMilestone = useCallback((item) => {
    onClose();
    if (activeSession?.id && (context === "grid" || store.get().view)) {
      navigate(null, { session: activeSession.id });
    }
    requestAnimationFrame(() => scrollToMilestone(item.id));
  }, [onClose, activeSession?.id, context]);

  // Primary (⏎) / secondary (⌘⏎) verb on the current selection.
  const activateSelected = useCallback((secondary) => {
    const sel = selectable[selectedIdx];
    if (!sel) {
      // No selection in create with a navigated dir → ⌘⏎ still creates there.
      if (step === "create") doCreate();
      return;
    }
    if (sel.kind === "session" || sel.kind === "owner") { activateSession(sel, secondary); return; }
    if (sel.kind === "message") { activateMessage(sel); return; }
    if (sel.kind === "action") { sel.run(); return; }
    if (sel.kind === "create-from-query") {
      // CORE fallback: open create with the query preserved (recents/browse
      // filter by it). NICE-TO-HAVE: send the query as the first message.
      // TODO: create then sendMessage(newId, query).
      goToCreate();
      return;
    }
    if (sel.kind === "project") { doCreate(sel.cwd); return; }
    if (sel.kind === "model") { chooseModel(sel.spec.id); return; }
    if (sel.kind === "milestone") { activateMilestone(sel); return; }
    if (sel.kind === "dir") {
      if (secondary) doCreate(exploreDir); else goToDir(sel.path);
      return;
    }
  }, [selectable, selectedIdx, step, activateSession, activateMessage, doCreate, goToDir, exploreDir, goToCreate, chooseModel, activateMilestone]);

  // create-step input handler (recents filter vs path explorer — ported from
  // NewSessionSheet.onInput).
  const onCreateInput = useCallback((v) => {
    setQuery(v);
    setSelectedIdx(0);
    const isPath = v.startsWith("/") || v.startsWith("~");
    if (!isPath) { setDirFilter(""); return; }
    const expanded = expandHome(v.replace(/\/+$/, ""), homeDir) || "/";
    if (v.endsWith("/")) {
      setExploreDir(expanded);
      setDirFilter("");
    } else {
      const cut = expanded.lastIndexOf("/");
      const parent = cut <= 0 ? "/" : expanded.slice(0, cut);
      setExploreDir(parent);
      setDirFilter(expanded.slice(cut + 1));
    }
  }, [homeDir]);

  // Input handler shared by both chassis: the create step has its own path/
  // recents parsing, every other step is a plain filter. Typing always hands
  // the cursor back to "first hit".
  const onInput = useCallback((v) => {
    syncModelSelectionRef.current = false;
    if (step === "create") { onCreateInput(v); return; }
    setQuery(v);
    setSelectedIdx(0);
  }, [step, onCreateInput]);

  // goBack — one back gesture for Escape, ⌫-on-empty-query and the crumb
  // chip, so all three agree on where a step returns to (stepBack).
  const goBack = useCallback(() => {
    const to = stepBack(step, initialStep);
    if (to === "close") { onClose(); return; }
    if (to === "create") { backToCreate(); return; }
    setQuery("");
    setSelectedIdx(0);
    setStep(to);
    requestAnimationFrame(() => inputRef.current?.focus());
  }, [step, initialStep, onClose, backToCreate]);

  const onKeyDown = useCallback((e) => {
    const meta = e.metaKey || e.ctrlKey;
    // Focus trap: Tab never leaves the palette (input always keeps focus).
    if (e.key === "Tab") { e.preventDefault(); return; }
    if (e.key === "Escape") {
      e.preventDefault();
      // Sub-steps back out instead of throwing the whole flow away.
      if (step === "model" || step === "milestones" || step === "sessionModel") goBack(); else onClose();
      return;
    }
    if (meta && (e.key === "n" || e.key === "N") && step === "search" && !sharing) {
      e.preventDefault(); goToCreate(); return;
    }
    if (meta && (e.key === "m" || e.key === "M") && step === "create") {
      e.preventDefault(); goToModel(); return;
    }
    if (e.key === "ArrowDown") {
      e.preventDefault();
      syncModelSelectionRef.current = false;
      setSelectedIdx((i) => (selectable.length ? (i + 1) % selectable.length : 0));
      return;
    }
    if (e.key === "ArrowUp") {
      e.preventDefault();
      syncModelSelectionRef.current = false;
      setSelectedIdx((i) => (selectable.length ? (i - 1 + selectable.length) % selectable.length : 0));
      return;
    }
    if (e.key === "ArrowRight" && step === "create") {
      const sel = selectable[selectedIdx];
      if (sel && sel.kind === "dir") { e.preventDefault(); goToDir(sel.path); return; }
    }
    if (e.key === "Enter") {
      e.preventDefault();
      activateSelected(meta);
      return;
    }
    if (e.key === "Backspace" && (step === "create" || step === "model" || step === "milestones" || step === "sessionModel") && query === "") {
      e.preventDefault();
      goBack();
      return;
    }
  }, [step, query, selectable, selectedIdx, onClose, goToModel, goToDir, activateSelected, goBack, goToCreate, sharing]);

  if (!presence.mounted) return null;

  const activeDescId = selectable.length ? `pal-opt-${selectedIdx}` : undefined;
  const placeholder = sharing
    ? "Search the conversation to put this in…"
    : step === "create"
      ? "Search a project or type a path…"
      : (step === "model" || step === "sessionModel")
        ? "Search models…"
        : step === "milestones"
          ? "Filter milestones…"
          : "Run a command or jump to session…";

  // The share banner: what is being placed, above the list of where it can go.
  // The copy instructs the next action rather than explaining the feature —
  // the owner already knows he shared something; what he does not know is that
  // it lands in a composer for him to send, not on its way to the agent.
  const contextStrip = !sharing && activeSession && (step === "search" || step === "milestones" || step === "sessionModel") ? (
    <div class="pal-ctx">
      {step === "milestones" || step === "sessionModel" ? (
        <>
          <button type="button" class="pal-ctx-back" onClick={goBack}>
            <ArrowLeft size={12} aria-hidden="true" />
            <span>Back</span>
          </button>
          <span class="pal-ctx-name">{step === "milestones" ? "Jump to milestone" : "Switch model"}</span>
          <span class="pal-ctx-path">{activeOwner ? activeOwner.name : sessionTitle(activeSession)}</span>
        </>
      ) : (
        <>
          {activeOwner && (
            <span class="pal-ctx-face">
              <OwnerAvatarFor owner={activeOwner} state={ownerState(activeOwner)} size={18} />
            </span>
          )}
          <span class="pal-ctx-name">{activeOwner ? activeOwner.name : sessionTitle(activeSession)}</span>
          {activeSession.cwd && <span class="pal-ctx-path">{tildify(activeSession.cwd, homeDir)}</span>}
          {typeof activeSession.contextPercent === "number" && activeSession.contextPercent > 0 && (
            <span class="pal-ctx-pct">{Math.round(activeSession.contextPercent)}% ctx</span>
          )}
        </>
      )}
    </div>
  ) : null;

  const mobileScopePills = isMobile && !sharing && step === "search" && activeSession ? (
    <div class="pal-scope-pills" role="tablist" aria-label="Palette scope">
      {[
        { id: "all", label: "All" },
        { id: "context", label: `${activeOwner ? "This owner" : "This session"} (${contextActions.length})` },
        { id: "sessions", label: "Sessions" },
      ].map((tab) => (
        <button
          key={tab.id}
          type="button"
          role="tab"
          aria-selected={scope === tab.id}
          class={`pal-scope-pill${scope === tab.id ? " is-on" : ""}`}
          onClick={() => { setScope(tab.id); setSelectedIdx(0); }}
        >
          {tab.label}
        </button>
      ))}
    </div>
  ) : null;

  const shareBanner = sharing ? (
    <div class="pal-share">
      <span class="pal-share-ico" aria-hidden="true">
        {(share.files?.length || 0) > 0 ? <Paperclip size={13} /> : <Link2 size={13} />}
      </span>
      <span class="pal-share-what">{shareSummary(share)}</span>
      <span class="pal-share-verb">Pick a conversation to paste this into</span>
    </div>
  ) : null;

  // Render a single selectable row, tracking its selectable index so hover/
  // click/aria line up with keyboard selection.
  let selCounter = -1;
  const rows = items.map((it, i) => {
    if (it.kind === "group") {
      return (
        <div class="pal-group" role="presentation" key={`g${i}`}>
          {it.label}
          {it.count && <span class="pal-group-count">{it.count}</span>}
        </div>
      );
    }
    if (it.kind === "note") {
      return <div class={`pal-note${it.error ? " err" : ""}`} key={`n${i}`}>{it.text}</div>;
    }
    selCounter += 1;
    const si = selCounter;
    const sel = si === selectedIdx && !isMobile;
    const common = {
      id: `pal-opt-${si}`,
      role: "option",
      "aria-selected": si === selectedIdx,
      "data-sel": si,
      class: `${isMobile ? "m-row" : "row"}${sel ? " sel" : ""}`,
      onMouseEnter: isMobile ? undefined : () => { syncModelSelectionRef.current = false; setSelectedIdx(si); },
      onClick: () => { setSelectedIdx(si); requestAnimationFrame(() => activateSelectedFor(si)); },
    };
    if (it.kind === "owner") {
      const face = <span class="pal-face"><OwnerAvatarFor owner={it.owner} state={ownerState(it.owner)} size={20} /></span>;
      const hl = <Highlight text={it.title} query={query.toLowerCase().trim()} />;
      if (isMobile) {
        return (
          <div {...common} key={`owner:${it.owner.id}`}>
            {face}
            <span class="name">{hl}</span>
            <span class="cwd">{it.cwdLabel}</span>
            {it.when && <span class="when">{it.when}</span>}
          </div>
        );
      }
      return (
        <div {...common} key={`owner:${it.owner.id}`}>
          {face}
          <span class="pal-sess">
            <span class="name">{hl}</span>
            {it.cwdLabel && <span class="live">{it.cwdLabel}</span>}
          </span>
          <span class="badge origin">owner</span>
          {it.when && <span class="when">{it.when}</span>}
        </div>
      );
    }
    if (it.kind === "message") {
      const face = it.owner
        ? <OwnerAvatarFor owner={it.owner} state={ownerState(it.owner)} size={isMobile ? 28 : 26} />
        : <span class={`pal-msg-tile tone-${letterTone(it.title)}`} aria-hidden="true">{(it.title.trim()[0] || "·").toUpperCase()}</span>;
      return (
        <div {...common} class={`${common.class} pal-msg`} key={it.id}>
          <span class="pal-msg-face">{face}</span>
          <span class="pal-msg-body">
            <span class="pal-msg-head">
              <span class="pal-msg-name">{it.title}</span>
              {it.when && <span class="pal-msg-when">· {it.when}</span>}
            </span>
            <span class="pal-msg-snippet"><SearchSnippet text={it.snippet} terms={queryTerms(query)} /></span>
          </span>
          {!isMobile && sel && <kbd class="kbd pal-msg-enter" aria-hidden="true">↵</kbd>}
        </div>
      );
    }
    if (it.kind === "session") {
      if (isMobile) {
        return (
          <div {...common} key={it.id}>
            <span class={`state-dot ${it.dotState}`} />
            <span class="name"><Highlight text={it.title} query={query.toLowerCase().trim()} /></span>
            <span class="cwd">{it.cwdLabel}</span>
            {it.when && <span class="when">{it.when}</span>}
          </div>
        );
      }
      const live = it.live?.text;
      const useful = live && live !== "idle" && live !== "saved";
      const sub = useful ? live : (it.cwdLabel || "");
      return (
        <div {...common} key={it.id}>
          <span class={`state-dot ${it.dotState}`} />
          <span class="pal-sess">
            <span class="name"><Highlight text={it.title} query={query.toLowerCase().trim()} /></span>
            {sub && (
              <span class={`live${it.live?.tone ? " " + it.live.tone : ""}`}>{sub}</span>
            )}
          </span>
          {it.paneN && <span class="badge pane">P{it.paneN}</span>}
          {it.origin === "owner" && <span class="badge origin">owner</span>}
          {it.when && <span class="when">{it.when}</span>}
        </div>
      );
    }
    if (it.kind === "action") {
      return (
        <div {...common} key={it.id}>
          <span class={`act-ic${it.accent ? " " + it.accent : ""}`}>{it.icon}</span>
          <span class="act-name"><Highlight text={it.label} query={query.toLowerCase().trim()} /></span>
          {it.badge && <span class="pal-count-badge">{it.badge}</span>}
          {it.sublabel && <span class={`act-sub${it.metaAttn ? " is-attn" : ""}`}>{it.sublabel}</span>}
          {it.shortcut && !isMobile && (
            <span class="shortcut">{it.shortcut.map((k, ki) => <kbd class="kbd" key={ki}>{k}</kbd>)}</span>
          )}
        </div>
      );
    }
    if (it.kind === "milestone") {
      return (
        <div {...common} key={`ms:${it.id}:${it.msKind}:${si}`}>
          <span class={`pal-ms-tag is-${it.msKind}`}>{it.label}</span>
          <span class="name"><Highlight text={it.text} query={query.toLowerCase().trim()} /></span>
          {it.when && <span class="when">{it.when}</span>}
        </div>
      );
    }
    if (it.kind === "create-from-query") {
      return (
        <div {...common} key="cfq">
          <span class="act-ic"><Plus size={14} /></span>
          <span class="act-name">Start “{it.query}” as a new session</span>
          {!isMobile && <CornerDownLeft class="enter" size={14} />}
        </div>
      );
    }
    if (it.kind === "project") {
      return (
        <div {...common} key={it.cwd}>
          <span class="dir-ic"><FolderOpen size={14} /></span>
          <span class="path"><Highlight text={it.display} query={query.toLowerCase().trim()} /></span>
          {it.badge === "default" && <span class="badge default">server cwd</span>}
          {it.when && <span class="when">{it.when}</span>}
        </div>
      );
    }
    if (it.kind === "model") {
      const spec = it.spec;
      const activeSpec = step === "sessionModel" ? (activeSession?.model || "") : model;
      const on = spec.id === activeSpec;
      return (
        <div {...common} key={spec.id}>
          <span class="model-dot" style={{ background: `var(--${spec.accent})` }} />
          <span class="act-name" style={{ color: `var(--${spec.accent})` }}>
            <Highlight text={spec.codename} query={query.toLowerCase().trim()} />
          </span>
          {spec.sub && !isMobile && <span class="act-sub">{spec.sub}</span>}
          <span class="badge provider">{spec.provider}</span>
          {on && <Check class="model-check" size={14} />}
        </div>
      );
    }
    if (it.kind === "dir") {
      return (
        <div {...common} key={it.path}>
          <span class="dir-ic grey"><Folder size={14} /></span>
          <span class="path"><Highlight text={it.name} query={dirFilter.toLowerCase()} /></span>
          {!isMobile && <ChevronRight class="enter" size={14} />}
        </div>
      );
    }
    return null;
  });

  // click helper: activate the row whose selectable index is si.
  function activateSelectedFor(si) {
    const sel = selectable[si];
    if (!sel) return;
    if (sel.kind === "session" || sel.kind === "owner") { activateSession(sel, false); return; }
    if (sel.kind === "message") { activateMessage(sel); return; }
    if (sel.kind === "action") { sel.run(); return; }
    if (sel.kind === "create-from-query") { goToCreate(); return; }
    if (sel.kind === "project") { doCreate(sel.cwd); return; }
    if (sel.kind === "model") { chooseModel(sel.spec.id); return; }
    if (sel.kind === "milestone") { activateMilestone(sel); return; }
    if (sel.kind === "dir") { goToDir(sel.path); return; }
  }

  // Footer verb hints (spec §4) — desktop only.
  let primaryHint = "open";
  let secondaryHint = null;
  if (sharing) {
    // One verb: there is no "also open it in a pane" for a share — the session
    // it goes to is brought into view anyway.
    primaryHint = "put it here";
  } else if (step === "search" && selectable[selectedIdx]?.kind === "message") {
    primaryHint = "jump to message";
  } else if (step === "search") {
    if (context === "grid") {
      primaryHint = focusedPane != null ? `→ pane ${focusedPane}` : "→ pane";
      secondaryHint = "open full";
    } else if (context === "conversation") {
      secondaryHint = "open in pane";
    }
  } else if (step === "model" || step === "sessionModel") {
    primaryHint = "use model";
  } else if (step === "milestones") {
    primaryHint = "jump";
  }

  const onVeil = (e) => { if (e.target === e.currentTarget) onClose(); };

  // The model row's copy: the catalogued spec of the current selection when we
  // know it, else the raw spec string a server default may carry before the
  // catalogue arrives (never an empty row).
  const currentModelSpec = modelSpecs.find((spec) => spec.id === model);
  const currentModelLabel = currentModelSpec?.codename || model.split("/").pop() || "default";

  // Back from the "create" step — same rule the Backspace shortcut already
  // follows: step back to search only if that is where we CAME FROM. Opened
  // straight into create (the drawer's +), search is not a previous screen, and
  // falling into it would drop the user in a second session list they never
  // asked for.
  const onCrumbBack = () => {
    if (initialStep === "create") { onClose(); return; }
    setStep("search");
    inputRef.current?.focus();
  };

  // ── Mobile chassis (bottom sheet) ───────────────────────────────────────────
  // The palette doesn't use Sheet — it has its own two chassis (mobile bottom
  // sheet / desktop centered veil) and its own Escape, which steps back from
  // the "create" step before closing (see onKeyDown above).
  if (isMobile) {
    return (
      <div class={`pal-veil pal-veil-mobile${leaving}`} onClick={onVeil} ref={dismiss.veilRef}>
        <div
          class={`m-sheet${leaving}${dismiss.dragging ? " is-drag" : ""}`}
          ref={dismiss.sheetRef}
          {...dismiss.dragBind}
          role="dialog"
          aria-modal="true"
          aria-label={sharing ? "Put the shared item in a conversation" : "Command palette"}
          onKeyDown={onKeyDown}
        >
          <div class="grab" aria-hidden="true" />
          {shareBanner}
          {contextStrip}
          <div class="m-input-row">
            {step === "create"
              ? <button type="button" class="crumb-chip" onClick={onCrumbBack}><ArrowLeft size={11} /> New session</button>
              : <Search size={16} aria-hidden="true" />}
            <input
              ref={inputRef}
              class="pal-input"
              type="text"
              role="combobox"
              aria-expanded="true"
              aria-controls="pal-listbox"
              aria-activedescendant={activeDescId}
              autocomplete="off" autocapitalize="off" spellcheck={false}
              placeholder={placeholder}
              value={query}
              onInput={(e) => onInput(e.target.value)}
            />
          </div>
          {mobileScopePills}
          <div class="m-list" id="pal-listbox" role="listbox" aria-label="Results" ref={listRef}>
            {rows}
          </div>
          {step === "create" && (
            <>
              {/* The model you will use, and a way to change it -- the same
                  row the desktop shows. It used to be every model in a
                  horizontal scroller: a filmstrip you had to drag through,
                  which reads as a list of twenty today and would read as a
                  list of four hundred the day a provider ships four hundred.
                  A choice this size belongs in the model step, which already
                  exists, has search, and groups by provider. */}
              <button type="button" class="field-row model-row is-tap" onClick={goToModel}>
                <span class="lbl">Model</span>
                <span class="model-current" style={currentModelSpec ? { color: `var(--${currentModelSpec.accent})` } : undefined}>
                  {currentModelLabel}
                </span>
                {currentModelSpec?.sub && <span class="model-sub">{currentModelSpec.sub}</span>}
                <span class="model-change">Change</span>
              </button>
              <div class="pal-foot create-bar">
                <button type="button" class="btn-create" disabled={!createTarget || creating} onClick={() => doCreate()}>
                  {creating ? "Creating…" : `Create in ${basename(createTarget) || "…"}`}
                </button>
              </div>
            </>
          )}
        </div>
      </div>
    );
  }

  // ── Desktop chassis (centered overlay) ──────────────────────────────────────
  return (
    <div class={`pal-veil${leaving}`} onClick={onVeil}>
      <div
        class={`palette${leaving}`}
        role="dialog"
        aria-modal="true"
        aria-label={sharing ? "Put the shared item in a conversation" : "Command palette"}
        onKeyDown={onKeyDown}
      >
        {shareBanner}
        {contextStrip}
        <div class="pal-input-row">
          {step === "search" || step === "milestones" || step === "sessionModel"
            ? <Search size={16} aria-hidden="true" />
            : (
              <button type="button" class="crumb-chip" onClick={goBack}>
                <ArrowLeft size={12} /> {step === "model" ? "Model" : "New session"}
              </button>
            )}
          <input
            ref={inputRef}
            class="pal-input"
            type="text"
            role="combobox"
            aria-expanded="true"
            aria-controls="pal-listbox"
            aria-activedescendant={activeDescId}
            autocomplete="off" autocapitalize="off" spellcheck={false}
            placeholder={placeholder}
            value={query}
            onInput={(e) => onInput(e.target.value)}
          />
          <kbd class="pal-esc">esc</kbd>
        </div>

        <div class="pal-list" id="pal-listbox" role="listbox" aria-label="Results" ref={listRef}>
          {rows}
        </div>

        {step === "create" && (
          <div class="field-row model-row">
            <span class="lbl">Model</span>
            <span class="model-current" style={currentModelSpec ? { color: `var(--${currentModelSpec.accent})` } : undefined}>
              {currentModelLabel}
            </span>
            {currentModelSpec?.sub && <span class="model-sub">{currentModelSpec.sub}</span>}
            <button type="button" class="model-change" onClick={goToModel}>
              Change <kbd class="kbd">{modLabel}M</kbd>
            </button>
          </div>
        )}

        {step === "create" ? (
          <div class="pal-foot create-bar">
            <span class="cancel"><kbd class="kbd">⌫</kbd> back on empty query</span>
            <button type="button" class="btn-create" disabled={!createTarget || creating} onClick={() => doCreate()}>
              {creating ? "Creating…" : `Create in ${basename(createTarget) || "…"}`}
              {!creating && <kbd class="kbd">{modLabel}⏎</kbd>}
            </button>
          </div>
        ) : (
          <div class="pal-foot">
            <span class="f"><kbd class="kbd">⏎</kbd> {primaryHint}</span>
            {secondaryHint && <span class="f"><kbd class="kbd">{modLabel}⏎</kbd> {secondaryHint}</span>}
            {(step === "model" || step === "milestones" || step === "sessionModel") && <span class="f"><kbd class="kbd">⌫</kbd> back</span>}
            <span class="spring" />
            <span class="ctxhint" aria-live="polite">
              {context === "grid" && focusedPane != null && step === "search"
                ? `grid · pane ${focusedPane} focused`
                : step === "search" ? searchCount : `${selectable.length} result${selectable.length === 1 ? "" : "s"}`}
            </span>
          </div>
        )}
      </div>
    </div>
  );
}
