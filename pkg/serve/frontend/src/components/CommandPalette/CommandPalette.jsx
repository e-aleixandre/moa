import { useState, useEffect, useLayoutEffect, useMemo, useRef, useCallback } from "preact/hooks";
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
  configureSession, createSession, execCommand, hasDeferredSavedSessions, resumeSession,
} from "../../data/session-actions.js";
import { useSavedSessions } from "../../hooks/useEnsureSession.js";
import { assignToTile, openSession } from "../../data/tile-actions.js";
import { navigate } from "../../data/router.js";
import { allTileIds, findTile } from "../../data/tileTree.js";
import { addToast } from "../../data/notifications.js";
import {
  sessionTitle, sessionDisplayDotState, projectLabel, projectName,
  tildify, basename, modelCodename,
} from "../../data/util/format.js";
import { searchText } from "../../data/util/project-sessions.js";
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
  modelStepItems, scrollToMilestone, stepBack,
} from "./command-palette-model.js";
import { browsePath, conversationIndex, conversationMatches, createErrorDetail, optionKey, recentProjects } from "./palette-results.js";
import "./CommandPalette.css";

// ── Cached capabilities (workspaceRoot / homeDir / defaultModel). Module-level
// so it's fetched once across every palette open (getCaps pattern from the old
// SPA + Composer.jsx). Models are cached lazily on first entry to create.
let _caps = null;
let capsRequest;
function getCaps() {
  if (_caps) return Promise.resolve(_caps);
  if (!capsRequest) {
    capsRequest = api("GET", "/api/capabilities")
      .then((caps) => {
        if (!caps.homeDir) return { ...caps, unavailable: true };
        _caps = caps;
        return caps;
      })
      .catch(() => ({ unavailable: true }))
      .finally(() => { capsRequest = null; });
  }
  return capsRequest;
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

function truncMiddle(path, home, max = 40) {
  const s = tildify(path, home);
  if (s.length <= max) return s;
  const parts = s.split("/");
  // Drop only whole ancestors. If even the leaf is too wide, the row's
  // text-overflow clips its end at the actual available width.
  if (parts.length <= 2) return s;
  const leaf = parts.at(-1);
  const first = parts.slice(0, 2).join("/");
  const head = parts.length > 3 && `${first}/…/${leaf}`.length <= max ? first : parts[0];
  let tail = leaf;
  for (let i = parts.length - 2; i > 0; i--) {
    const candidate = `${parts[i]}/${tail}`;
    if (`${head}/…/${candidate}`.length > max) break;
    tail = candidate;
  }
  return `${head}/…/${tail}`;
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
    return { text: "Stopped with an error", tone: "err" };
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

const PAGE_SIZE = 8;

const PALETTE_CLOSED = Object.freeze({
  sessions: {}, tileTree: null, focusedTile: null, owners: null,
  savedCounts: null, savedSessionsLoaded: false, savedSessionsLoading: false, savedSessionsError: null,
});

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
  const savedDeferred = hasDeferredSavedSessions(state);
  useSavedSessions(open);

  const [step, setStep] = useState(initialStep);
  const [query, setQuery] = useState("");
  const [scope, setScope] = useState("all");
  const [selectedKey, setSelectedKey] = useState(null);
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
  const [folder, setFolder] = useState(null);
  const [expanded, setExpanded] = useState("");
  const [pages, setPages] = useState({});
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
  const { dir: exploreDir, filter: dirFilter, isPath, request: folderRequest } = browsePath(query, homeDir);
  const currentFolder = folder?.request === folderRequest ? folder : null;
  const terms = useMemo(() => searchText(query).trim().split(/\s+/).filter(Boolean), [query]);
  const serverCwd = caps.workspaceRoot || "";

  // On open: remember the opener (to restore focus on close), reset transient
  // state, fetch caps, and focus the input next frame (spec §6/§9).
  useEffect(() => {
    if (!open) return;
    openerRef.current = document.activeElement;
    setStep(sharing ? "search" : initialStep);
    setQuery("");
    setScope("all");
    setSelectedKey(null);
    setCreating(false);
    inFlightRef.current = false;
    setPages({});
    setFolder(null);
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
    setSelectedKey(null);
    setExpanded("");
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
  const messageQuery = open && step === "search" && !sharing && scope === "all" ? query.trim() : "";
  useEffect(() => {
    if (messageQuery.length < MIN_QUERY_CHARS) {
      setMessageHits((h) => (h.q || h.matches.length ? { q: "", matches: [], hasMore: false } : h));
      return undefined;
    }
    let live = true;
    const timer = setTimeout(() => {
      searchAllMessages(messageQuery, { limit: 10 })
        .then((res) => { if (live) setMessageHits({ q: messageQuery, matches: res?.matches || [], hasMore: !!res?.has_more }); })
        .catch(() => { if (live) setMessageHits({ q: messageQuery, matches: [], failed: true }); });
    }, SEARCH_DEBOUNCE_MS);
    return () => { live = false; clearTimeout(timer); };
  }, [messageQuery]);

  const recents = useMemo(() => step === "create"
    ? recentProjects(state.sessions, state.owners?.list || [], serverCwd) : [],
  [step, state.sessions, state.owners?.list, serverCwd]);

  // Do not request a directory until capabilities supplies the home path.
  // Tag the answer with its directory so yesterday's entries cannot be
  // activated under a new parent while a request is in flight.
  useEffect(() => {
    if (!open || step !== "create" || !folderRequest) return;
    setFolder(null);
    const controller = new AbortController();
    const timer = setTimeout(async () => {
      try {
        const res = await fetch("/api/fs/complete?path=" + encodeURIComponent(folderRequest), {
          headers: { "X-Moa-Request": "1" }, signal: controller.signal,
        });
        if (!res.ok) throw new Error();
        const data = await res.json();
        if (!Array.isArray(data.entries)) throw new Error();
        if (!controller.signal.aborted) setFolder({
          request: folderRequest, entries: data.entries, isDir: data.isDir === true,
        });
      } catch {
        if (!controller.signal.aborted) setFolder({ request: folderRequest, error: true });
      }
    }, 130);
    return () => { controller.abort(); clearTimeout(timer); };
  }, [open, step, folderRequest]);

  // goToCreate — the ONE way into "new session" from the palette. On desktop
  // that is the palette's own create step, on every width. The phone used to
  // hand this over to a second screen inside the SessionDrawer -- a whole
  // other chassis carrying its own copy of the project list, its own back
  // button and, as it turned out, its own copy of the bugs: the double-create
  // guard had to be fixed here and was never fixed there. One create flow,
  // and on a phone it is already a bottom sheet.
  const goToCreate = useCallback(() => {
    if (listRef.current) listRef.current.scrollTop = 0;
    setQuery("");
    setSelectedKey(null);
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
    setSelectedKey(null);
    setStep("milestones");
    requestAnimationFrame(() => inputRef.current?.focus());
  }, []);

  const goToSessionModel = useCallback(() => {
    setQuery("");
    setSelectedKey(null);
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

  // The first newly revealed row replaces the paging control, even on the
  // final page where there is no longer a control to follow.
  const showMore = useCallback((key, limit, next) => {
    setPages((p) => ({ ...p, [key]: limit + PAGE_SIZE }));
    setSelectedKey(optionKey(next));
  }, []);

  // ── Build the flat item list for the SEARCH step ───────────────────────────
  const index = useMemo(() => step === "search" ? conversationIndex(state.sessions, state.owners?.list) : [],
    [step, state.sessions, state.owners?.list]);
  const matches = useMemo(() => conversationMatches(index, terms, sharing), [index, terms, sharing]);
  const searchItems = useMemo(() => {
    const q = query.toLowerCase().trim();
    const out = [];
    if (step !== "search") return out;
    function addSessions(key, label) {
      const rows = matches[key];
      if (!showSessions || !rows.length) return;
      const limit = q ? pages[key] || PAGE_SIZE : rows.length;
      out.push({ kind: "group", label, count: rows.length > limit ? rows.length : null });
      for (const row of rows.slice(0, limit)) {
        const { id, title, owner, saved, sess, updated, cwd } = row;
        const hidden = terms.filter((t) => !row.name.includes(t) && !row.place.includes(t));
        const modelHit = hidden.some((t) => !row.path.includes(t) && row.model.includes(t));
        const pathHit = hidden.some((t) => row.path.includes(t));
        const place = pathHit ? cwd : row.label;
        out.push({
          kind: owner ? "owner" : "session", id, title, owner, saved,
          metadataHit: key === "other",
          cwdLabel: modelHit ? `${sess.model} · ${place}` : place,
          when: relativeWhen(updated), dotState: owner ? null : sessionDisplayDotState(sess),
          live: owner ? null : liveStatus(sess), origin: sess?.origin,
          paneN: owner ? null : paneOf(state.tileTree, id),
        });
      }
      if (rows.length > limit) {
        const next = rows[limit];
        out.push({ kind: "more", id: key, label: "Show more",
          run: () => showMore(key, limit, { kind: next.owner ? "owner" : "session", id: next.id }) });
      }
    }
    const showCtx = !sharing && contextActions.length > 0 && (scope === "all" || scope === "context");
    const showGoTo = !sharing && scope === "all";
    const showSessions = sharing || scope === "all" || scope === "sessions";

    const ctxMatches = showCtx
      ? contextActions.filter((a) => !q || fuzzyMatch(q, a.label.toLowerCase()) || (a.sublabel && fuzzyMatch(q, a.sublabel.toLowerCase())))
      : [];
    const ctxShown = q || scope === "context" ? ctxMatches : ctxMatches.slice(0, 5);
    const actRows = showGoTo ? actions.filter((a) => !q || fuzzyMatch(q, a.label.toLowerCase())) : [];
    const ctxTitle = activeOwner ? `This owner · ${activeOwner.name}` : "This session";
    const prefix = (a) => a.label.toLowerCase().startsWith(q);
    function addCommands(label, rows) {
      if (!rows.length) return;
      out.push({ kind: "group", label });
      for (const a of rows) out.push({ kind: "action", ...a });
    }
    if (q) {
      addCommands(ctxTitle, ctxShown.filter(prefix));
      addCommands("Go to", actRows.filter(prefix));
    } else if (ctxShown.length) {
      addCommands(ctxTitle, ctxShown);
      addCommands("Go to", actRows);
    }

    addSessions("names", q ? "Sessions" : "Recent");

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
          cwdLabel: projectName(m.cwd || state.sessions[m.session_id]?.cwd || own?.root),
          snippet: m.snippet || "",
        });
      }
    }
    if (messageRows.length) {
      const n = messageRows.length;
      out.push({ kind: "group", label: "Messages", count: `${n}${messageHits.hasMore ? "+" : ""} match${n === 1 && !messageHits.hasMore ? "" : "es"}` });
      out.push(...messageRows);
    }

    const waitingSaved = showSessions && savedDeferred && !state.savedSessionsError;
    const failedSaved = showSessions && savedDeferred && !!state.savedSessionsError;
    if (q && (waitingSaved || failedSaved)) out.push({ kind: "note", error: failedSaved,
      text: failedSaved ? "Couldn’t load saved sessions. Try again in a moment." : "Loading saved sessions…" });

    const waiting = messageQuery.length >= MIN_QUERY_CHARS && messageHits.q !== messageQuery;
    const failed = messageQuery && messageHits.q === messageQuery && messageHits.failed;
    if (waiting || failed) out.push({ kind: "note", error: failed,
      text: failed ? "Couldn’t search messages. Try again in a moment." : "Searching messages…" });
    addSessions("other", matches.modelHit ? "By project or model" : "By project");
    if (q) {
      addCommands(ctxTitle, ctxShown.filter((a) => !prefix(a)));
      addCommands("Go to", actRows.filter((a) => !prefix(a)));
    } else if (!ctxShown.length) addCommands("Go to", actRows);

    // Empty state (spec §7): zero session AND zero action hits → one selectable
    // "create from query" row (CORE fallback = open create with the query).
    const hasHits = (showSessions && (matches.names.length || matches.other.length)) || ctxShown.length > 0 || actRows.length > 0 || messageRows.length > 0;
    if (q && !hasHits && !waiting && !waitingSaved) {
      if (!sharing && !failed && !failedSaved) out.push({ kind: "note", text: "No results. Try a different name or phrase." });
      out.push(sharing
        ? { kind: "note", text: `No session matches “${query}”` }
        : { kind: "create-from-query", query });
    }
    return out;
  }, [step, matches, terms, pages, state.sessions, state.owners, state.tileTree, savedDeferred, state.savedSessionsError, query, actions, contextActions, activeOwner, scope, sharing, messageHits, messageQuery, showMore]);

  // ── Build the flat item list for the CREATE step ───────────────────────────
  const createItems = useMemo(() => {
    const out = [];
    if (step !== "create") return out;
    if (!isPath) {
      const projects = [];
      const limit = pages.projects || PAGE_SIZE;
      let count = 0;
      projectGroups: for (const group of recents) {
        const [main] = group;
        const openGroup = expanded === main.cwd;
        for (const r of group) {
          if (terms.length) {
            const text = searchText(`${r.name} ${r.cwd}`);
            if (!terms.every((t) => text.includes(t))) continue;
          } else if (r !== main && !openGroup) continue;
          if (count++ >= limit) {
            projects.push({ kind: "more", id: "projects", label: "Show more projects",
              run: () => showMore("projects", limit, { kind: "project", cwd: r.cwd }) });
            break projectGroups;
          }
          const short = truncMiddle(r.cwd, homeDir, isMobile ? 36 : 66);
          const display = terms.some((t) => !searchText(`${r.name} ${short}`).includes(t)) ? r.cwd : short;
          projects.push({
            ...r, kind: "project", display, when: relativeWhen(r.updated),
            nested: !terms.length && r !== main,
          });
          if (!terms.length && r === main && group.length > 1) {
            const n = group.length - 1;
            projects.push({ kind: "more", id: main.cwd, expanded: openGroup,
              label: openGroup ? "Hide other folders" : `${n} more folder${n === 1 ? "" : "s"} in ${main.name}`,
              run: () => setExpanded(openGroup ? "" : main.cwd) });
          }
        }
      }
      if (projects.length) out.push({ kind: "group", label: "Recent projects" }, ...projects);
      else if (terms.length) out.push({ kind: "note", text: "No matching projects. Browse below or enter a path." });
    }
    const here = exploreDir === homeDir ? "Home" : truncMiddle(exploreDir, homeDir, isMobile ? 32 : 58);
    out.push({ kind: "group", label: here ? `Browse · ${here}` : "Browse" });
    if (currentFolder?.error || (!exploreDir && caps.unavailable)) {
      out.push({ kind: "note", text: "Couldn’t open this folder. Try another path.", error: true });
    } else if (isPath && homeDir && !folderRequest) {
      out.push({ kind: "note", text: "Enter a path starting with ~/ or /.", error: true });
    } else if (!currentFolder) {
      out.push({ kind: "note", text: "Loading folders…" });
    } else {
      const f = searchText(dirFilter);
      const shown = currentFolder.entries.filter((n) => !f || searchText(n).startsWith(f));
      if (!currentFolder.isDir && !shown.length) {
        out.push({ kind: "note", text: "Folder not found. Check the path and try again.", error: true });
      } else if (!shown.length) {
        out.push({ kind: "note", text: dirFilter ? "You can create a session here." : "No subfolders. You can create a session here." });
      }
      for (const name of shown) out.push({ kind: "dir", name, path: (exploreDir === "/" ? "" : exploreDir) + "/" + name });
    }
    return out;
  }, [step, isPath, pages, recents, expanded, terms, homeDir, dirFilter, currentFolder, folderRequest, exploreDir, isMobile, caps, showMore]);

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

  // The DOM and ARIA use position; selection follows the row as message
  // results arrive, directories load or the live roster changes.
  const selectable = useMemo(
    () => items.filter((it) => it.kind !== "group" && it.kind !== "note"),
    [items],
  );

  // Null means “first”, not the identity of whichever result arrived first.
  const chosenIdx = selectedKey == null ? -1 : selectable.findIndex((it) => optionKey(it) === selectedKey);
  const selectedIdx = Math.max(0, chosenIdx);
  useLayoutEffect(() => {
    if (selectedKey != null && chosenIdx < 0) {
      if (listRef.current) listRef.current.scrollTop = 0;
      setSelectedKey(null);
    }
  }, [selectedKey, chosenIdx]);

  // Entering the model step lands on the model already selected, so ⏎ is a
  // no-op instead of a silent change. It re-runs while the list is still
  // settling (the pinned preference arrives after the first paint and reorders
  // the rows) and stops the moment the user takes over the cursor by typing,
  // navigating or hovering.
  useEffect(() => {
    if ((step !== "model" && step !== "sessionModel") || !syncModelSelectionRef.current || !selectable.length) return;
    const currentSpec = step === "sessionModel" ? (activeSession?.model || "") : model;
    const at = selectable.findIndex((it) => it.spec?.id === currentSpec);
    setSelectedKey(optionKey(selectable[Math.max(0, at)]));
  }, [step, selectable, model, activeSession?.model]);

  // The search footer says WHAT it counts: the sessions (owners included) and
  // the actions below them, not one opaque total.
  const searchCount = useMemo(() => {
    const n = (pred) => selectable.filter(pred).length;
    const sess = scope === "context" ? 0 : matches.names.length + matches.other.length;
    const acts = n((it) => it.kind === "action");
    const msgs = n((it) => it.kind === "message");
    const parts = [];
    if (sess) parts.push(`${sess} session${sess === 1 ? "" : "s"}`);
    if (msgs) parts.push(`${msgs} message${msgs === 1 ? "" : "s"}`);
    if (acts) parts.push(`${acts} action${acts === 1 ? "" : "s"}`);
    return parts.join(" · ");
  }, [selectable, scope, matches]);

  // Scroll the selected row into view, and move the highlight to it.
  //
  // The highlight is ONE element that travels (the sidebar's segmented control
  // does the same thing, Sidebar.css:235). Painting .sel on each row instead
  // means the cursor blinks off one row and on at the next, which at the speed
  // people hold the arrow key reads as flicker rather than movement.
  useEffect(() => {
    const el = listRef.current?.querySelector(`[data-sel="${selectedIdx}"]`);
    if (el && chosenIdx >= 0) el.scrollIntoView({ block: "nearest" });

    const list = listRef.current;
    if (!list) return;
    if (!el) { list.style.setProperty("--pal-cursor-opacity", "0"); return; }
    // offsetTop is relative to the list because .pal-list is positioned; a
    // rect would be viewport-relative and wrong the moment the list scrolls.
    list.style.setProperty("--pal-cursor-y", `${el.offsetTop}px`);
    list.style.setProperty("--pal-cursor-h", `${el.offsetHeight}px`);
    list.style.setProperty("--pal-cursor-opacity", "1");
  }, [selectedIdx, items, chosenIdx]);

  // createTarget — the cwd the create bar will use: the selected project row's
  // cwd, else the navigated explore dir (spec §5).
  const createTarget = useMemo(() => {
    if (step !== "create") return "";
    const sel = selectable[selectedIdx];
    if (sel && sel.kind === "project") return sel.cwd;
    if (sel?.kind === "more" || !currentFolder?.isDir) return "";
    return dirFilter ? folderRequest : exploreDir;
  }, [step, selectable, selectedIdx, currentFolder, dirFilter, folderRequest, exploreDir]);
  const selectedProject = selectable[selectedIdx];
  const targetName = selectedProject?.kind === "project" ? [selectedProject.name, selectedProject.context].filter(Boolean).join(" · ")
    : createTarget === homeDir && homeDir ? "Home" : basename(createTarget);
  const createLabel = creating ? "Creating…" : createTarget ? `Create in ${targetName}` : "Create session";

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
    } catch {
      addToast({ title: "Could not open session", detail: "Try again in a moment.", type: "error" });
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
    } catch {
      addToast({ title: "Could not open the conversation", detail: "Try again in a moment.", type: "error" });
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
    } catch (error) {
      addToast({ title: "Could not create session", detail: createErrorDetail(error), type: "error" });
      setCreating(false);
      inFlightRef.current = false;
    }
  }, [createTarget, creating, model, onClose]);

  // Enter a directory in the create explorer.
  const goToDir = useCallback((path) => {
    if (listRef.current) listRef.current.scrollTop = 0;
    inputRef.current?.focus({ preventScroll: true });
    setQuery(tildify(path, homeDir) + "/");
    setSelectedKey(null);
  }, [homeDir]);

  // Open the model step (Change / ⌘M): the palette's own list + search, not a
  // second selector chrome on top of it. The create step's query is kept aside
  // so returning lands on the very project/directory it was left on.
  const goToModel = useCallback(() => {
    createQueryRef.current = query;
    setQuery("");
    setSelectedKey(null);
    syncModelSelectionRef.current = true;
    setStep("model");
    requestAnimationFrame(() => inputRef.current?.focus());
  }, [query]);

  // Back to create with its query (and therefore its browsed directory)
  // restored — shared by choosing a model and by backing out of the step.
  const backToCreate = useCallback(() => {
    setQuery(createQueryRef.current);
    setSelectedKey(null);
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
    if (sel.kind === "more") { inputRef.current?.focus({ preventScroll: true }); sel.run(); return; }
    if (sel.kind === "action") { sel.run(); return; }
    if (sel.kind === "create-from-query") { goToCreate(); return; }
    if (sel.kind === "project") { doCreate(sel.cwd); return; }
    if (sel.kind === "model") { chooseModel(sel.spec.id); return; }
    if (sel.kind === "milestone") { activateMilestone(sel); return; }
    if (sel.kind === "dir") {
      if (secondary) doCreate(); else goToDir(sel.path);
      return;
    }
  }, [selectable, selectedIdx, step, activateSession, activateMessage, doCreate, goToDir, goToCreate, chooseModel, activateMilestone]);

  const onInput = useCallback((v) => {
    syncModelSelectionRef.current = false;
    setPages({});
    setQuery(v);
    setSelectedKey(null);
    if (listRef.current) listRef.current.scrollTop = 0;
  }, []);

  // goBack — one back gesture for Escape, ⌫-on-empty-query and the crumb
  // chip, so all three agree on where a step returns to (stepBack).
  const goBack = useCallback(() => {
    const to = stepBack(step, initialStep);
    if (to === "close") { onClose(); return; }
    if (to === "create") { backToCreate(); return; }
    setQuery("");
    setSelectedKey(null);
    setStep(to);
    if (listRef.current) listRef.current.scrollTop = 0;
    requestAnimationFrame(() => inputRef.current?.focus());
  }, [step, initialStep, onClose, backToCreate]);

  const onKeyDown = useCallback((e) => {
    const meta = e.metaKey || e.ctrlKey;
    // Focus trap: Tab never leaves the palette (input always keeps focus).
    if (e.isComposing) return;
    if (e.key === "Tab") { e.preventDefault(); return; }
    if (e.key === "Escape") {
      e.preventDefault();
      // Sub-steps back out instead of throwing the whole flow away.
      goBack();
      return;
    }
    if (meta && (e.key === "n" || e.key === "N") && step === "search" && !sharing) {
      e.preventDefault(); goToCreate(); return;
    }
    if (meta && (e.key === "m" || e.key === "M") && step === "create") {
      e.preventDefault(); goToModel(); return;
    }
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      syncModelSelectionRef.current = false;
      const delta = e.key === "ArrowDown" ? 1 : -1;
      const n = selectable.length;
      if (n) setSelectedKey(optionKey(selectable[(selectedIdx + delta + n) % n]));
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
      ? "Project or path…"
      : (step === "model" || step === "sessionModel")
        ? "Search models…"
        : step === "milestones"
          ? "Filter milestones…"
          : "Search sessions, messages, commands…";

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
          onClick={() => { setScope(tab.id); setSelectedKey(null); }}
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
      onMouseMove: isMobile ? undefined : (e) => {
        // Inserting results can move a row under a stationary pointer.
        if (!e.movementX && !e.movementY) return;
        syncModelSelectionRef.current = false;
        setSelectedKey(optionKey(it));
      },
      onMouseDown: (e) => e.preventDefault(),
      onClick: () => { setSelectedKey(optionKey(it)); requestAnimationFrame(() => activateSelectedFor(si)); },
    };
    if (it.kind === "owner" || it.kind === "session") {
      const status = it.live?.text;
      const useful = status && status !== "idle" && status !== "saved";
      return (
        <div {...common} key={it.id} class={`${common.class} pal-result`}>
          {it.owner ? <span class="pal-face"><OwnerAvatarFor owner={it.owner} state={ownerState(it.owner)} size={20} /></span>
            : <span class={`state-dot ${it.dotState}`} />}
          <span class="pal-sess">
            <span class="name" title={it.title}><SearchSnippet literal text={it.title} terms={terms} lead={isMobile ? 26 : 46} /></span>
            <span class="pal-detail">
              <span>{it.metadataHit ? <SearchSnippet literal text={it.cwdLabel} terms={terms} lead={10} /> : it.cwdLabel}</span>
              {useful && <span class={it.live.tone}>{status}</span>}
            </span>
          </span>
          {!isMobile && it.paneN && <span class="badge pane">P{it.paneN}</span>}
          {(it.owner || it.origin === "owner") && <span class="badge origin">owner</span>}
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
              {it.cwdLabel && <span class="pal-msg-project">{it.cwdLabel}</span>}
              {it.when && <span class="pal-msg-when">{it.when}</span>}
            </span>
            <span class="pal-msg-snippet"><SearchSnippet text={it.snippet} terms={queryTerms(query)} lead={isMobile ? 36 : 58} /></span>
          </span>
          {!isMobile && sel && <kbd class="kbd pal-msg-enter" aria-hidden="true">↵</kbd>}
        </div>
      );
    }
    if (it.kind === "more") {
      return (
        <div {...common} key={`more:${it.id}`} class={`${common.class} pal-more`} aria-expanded={it.expanded}>
          <ChevronRight size={15} aria-hidden="true" />{it.label}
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
          <span class="act-name">New session</span>
          {!isMobile && <CornerDownLeft class="enter" size={14} />}
        </div>
      );
    }
    if (it.kind === "project") {
      return (
        <div {...common} class={`${common.class} pal-project${it.nested ? " is-nested" : ""}`} key={it.cwd} title={it.cwd}>
          <span class="pal-project-face">{it.owner
            ? <OwnerAvatarFor owner={it.owner} state={ownerState(it.owner)} size={28} title={it.owner.name} />
            : <FolderOpen size={20} aria-hidden="true" />}</span>
          <span class="pal-sess">
            <span class="name"><SearchSnippet literal text={it.name} terms={terms} />{it.context && <span class="pal-parent"> · {it.context}</span>}</span>
            <span class="pal-detail"><span><SearchSnippet literal text={it.display} terms={terms} lead={12} /></span></span>
          </span>
          {it.when && <span class="when">{it.when}</span>}
        </div>
      );
    }
    if (it.kind === "model") {
      const spec = it.spec;
      const activeSpec = step === "sessionModel" ? (activeSession?.model || "") : model;
      const on = spec.id === activeSpec;
      return (
        <div {...common} key={optionKey(it)}>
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
          <span class="path"><SearchSnippet literal text={it.name} terms={dirFilter ? [searchText(dirFilter)] : []} /></span>
          <ChevronRight class="enter" size={14} />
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
    if (sel.kind === "more") { inputRef.current?.focus({ preventScroll: true }); sel.run(); return; }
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
  } else if (step === "search" && selectable[selectedIdx]?.kind === "more") {
    primaryHint = "show more";
  } else if (step === "search" && selectable[selectedIdx]?.kind === "create-from-query") {
    primaryHint = "choose project";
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
              ? <button type="button" class="crumb-chip" onClick={goBack}><ArrowLeft size={11} /> New session</button>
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
                  <span>{createLabel}</span>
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
              <span>{createLabel}</span>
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
