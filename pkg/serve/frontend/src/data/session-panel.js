// session-panel.js — the session panel's controller and its pure model.
//
// The panel is the session's DOSSIER: what the session IS and what it HAS
// DONE. The status line keeps the controls for the next turn (model, thinking,
// permissions, fast); this is the other end of that rule — everything the line
// sheds as the dock narrows is here, in full, always.
//
// One ephemeral global slice (state.sessionPanel), like the artifacts drawer:
// which conversation it belongs to and which page inside it is showing. It is
// never persisted and never stored inside session metadata.

import { store, setState, SESSION_PANEL_CLOSED } from './store.js';
import { fmtCost, fmtReset, usageForSession } from './util/usage-pills.js';
import { cacheVerdict } from './cache-usage.js';
import { fmtTokens, sessionTitle, shortPath } from './util/format.js';
import { childrenSummary } from './owners-model.js';
import { SUMMARY_PATH, groupId, groupName, livePageCount } from './book-model.js';

// The second level. A row on the root pushes one of these INSIDE the panel;
// "back" returns to the root. No modal ever opens over the panel.
// Artifacts is deliberately absent: its row opens the drawer, which is the
// one list of files in the product. It was a page here once, with its own
// shape and its own reader, and two lists of the same thing is one too many.
export const PANEL_PAGES = {
  overview: 'Overview',
  ownerEdit: 'Edit owner',
  book: 'Book',
  usage: 'Usage',
  mcp: 'MCP',
  tasks: 'Tasks',
  taskNew: 'New task',
  taskNewDeps: 'Waits for',
  taskNewMove: 'Move to',
  taskNewWhen: 'When',
  taskNewTarget: 'Send to',
  schedNew: 'Schedule a task',
  schedNewWhen: 'When',
  schedNewTarget: 'Send to',
};

// Pages that carry an id: one task of the session, and Move for that task.
// They are pages of the same panel with a real parent (Tasks → task → Move),
// so the ‹ and Escape walk back one level at a time and never close the panel
// from a page. The id travels inside the page string ('task:12') because the
// slice holds one page, and a second field would let the two disagree.
const PANEL_PAGE_KINDS = {
  task: { title: 'Task', parent: () => 'tasks' },
  taskMove: { title: 'Move to', parent: (id) => `task:${id}` },
  taskDeps: { title: 'Waits for', parent: (id) => `task:${id}` },
  taskWhen: { title: 'When', parent: (id) => `task:${id}` },
  taskTarget: { title: 'Send to', parent: (id) => `task:${id}` },
  taskReroute: { title: 'Send to', parent: (id) => `task:${id}` },
  // A conversation with another owner, by that owner's id and, when known,
  // the conversation's (ownerThread:<other>[:<thread>]).
  ownerThread: { title: 'Conversation', parent: () => 'overview' },
};

export function parsePanelPage(page) {
  const m = /^(task|taskMove|taskDeps|taskWhen|taskTarget|taskReroute):(\d+)$/.exec(String(page || ''));
  if (m) return { kind: m[1], id: Number(m[2]) };
  if (/^bookPage:./.test(String(page || ''))) {
    const trail = page.slice('bookPage:'.length).split('>').map(decodeURIComponent);
    return { kind: 'bookPage', id: trail[trail.length - 1], trail };
  }
  const t = /^ownerThread:([^:]+)(?::(\d+))?$/.exec(String(page || ''));
  if (t) return { kind: 'ownerThread', id: t[1], threadId: Number(t[2] || 0) };
  return { kind: page || 'root', id: null };
}

// bookPagePanelPage — a page of the owner's book, with the pages that led to
// it through their links, so ‹ walks them back before the list.
export function bookPagePanelPage(trail) {
  return `bookPage:${trail.map(encodeURIComponent).join('>')}`;
}

export function taskPanelPage(id) {
  return `task:${id}`;
}

export function taskMovePanelPage(id) {
  return `taskMove:${id}`;
}

export function taskDepsPanelPage(id) {
  return `taskDeps:${id}`;
}

export function isPanelPage(page) {
  if (page === 'root' || page in PANEL_PAGES) return true;
  return parsePanelPage(page).id != null;
}

// panelPageTitle — the name a page wears in its head and in "Back to …".
export function panelPageTitle(page) {
  if (page in PANEL_PAGES) return PANEL_PAGES[page];
  const { kind, id } = parsePanelPage(page);
  if (kind === 'bookPage') return id === SUMMARY_PATH ? PANEL_PAGES.book : groupName(groupId(id), true);
  return id != null ? PANEL_PAGE_KINDS[kind].title : '';
}

// The second level is not always one step deep. Edit owner is entered FROM
// Overview, so its back has to land there and not on the root — it used to be
// a modal opened over the panel, which on a phone stacked a second sheet with
// a second grabber and a second ✕ on top of the first one.
export const PANEL_PAGE_PARENT = {
  ownerEdit: 'overview',
  taskNew: 'tasks',
  taskNewDeps: 'taskNew',
  taskNewMove: 'taskNew',
  taskNewWhen: 'taskNew',
  taskNewTarget: 'taskNew',
  schedNew: 'tasks',
  schedNewWhen: 'schedNew',
  schedNewTarget: 'schedNew',
};

// panelPageParent — where "back" goes from a page. The root's parent is the
// root: the panel itself is what closes from there. Edit owner remembers
// whether it was entered from the root pencil or from Overview.
export function panelPageParent(page, editFrom = sessionPanelSlice(store.get()).editFrom) {
  if (page === 'ownerEdit' && editFrom === 'root') return 'root';
  if (PANEL_PAGE_PARENT[page]) return PANEL_PAGE_PARENT[page];
  const { kind, id, trail } = parsePanelPage(page);
  if (kind === 'bookPage') return trail.length > 1 ? bookPagePanelPage(trail.slice(0, -1)) : 'book';
  if (id != null) return PANEL_PAGE_KINDS[kind].parent(id);
  return 'root';
}

// sessionPanelBack — what Back does from `page` (the ‹, and Escape through its
// sheet): the page's parent. Null at the root, where the panel closes instead,
// and on a page opened `direct`ly (Usage from the context ring): the user
// never stood on the root, so there is nothing to go back to.
export function sessionPanelBack(page, direct = false) {
  if (!page || page === 'root' || direct) return null;
  return () => setSessionPanelPage(panelPageParent(page));
}

// panelAccessibleName names the surface after the page currently in front of
// the user. At the root, the dossier still names what it belongs to.
export function panelAccessibleName(session, page) {
  return panelPageTitle(page) || (session?.kind === 'owner' ? 'This owner' : 'This session');
}

// A pushed page replaces the control that opened it. Put the keyboard at its
// Back button, whose label says exactly where that control returns.
export function focusPanelSubpage({ open, page, backButton }) {
  if (open && page !== 'root') backButton?.focus({ preventScroll: true });
}

export { SESSION_PANEL_CLOSED };

export function sessionPanelSlice(state) {
  return state?.sessionPanel || SESSION_PANEL_CLOSED;
}

const PANEL_VIEW_CLOSED = Object.freeze({ open: false, page: 'root' });
let cachedOpenSlice = null;
let cachedOpenView = null;

// sessionPanelView answers what a given conversation's panel should render:
// closed for anyone who is not the owner, so two panes can never both claim it.
// Returns a stable reference for identical store slices so useStore consumers
// do not re-render on unrelated store updates.
export function sessionPanelView(state, sessionId) {
  const slice = sessionPanelSlice(state);
  const open = !!sessionId && slice.open && slice.ownerSessionId === sessionId;
  if (!open) return PANEL_VIEW_CLOSED;
  if (slice === cachedOpenSlice && cachedOpenView) return cachedOpenView;
  cachedOpenSlice = slice;
  cachedOpenView = Object.freeze({
    open: true,
    page: slice.page,
    ...(slice.direct ? { direct: true } : {}),
  });
  return cachedOpenView;
}

function patch(next) {
  setState((s) => ({ sessionPanel: { ...sessionPanelSlice(s), ...next } }));
}

// openSessionPanel — the crumb (root) and the context ring (usage) are its two
// doors. Opening it for another conversation moves it rather than stacking a
// second one.
export function openSessionPanel(sessionId, page = 'root') {
  if (!sessionId) return;
  const slice = sessionPanelSlice(store.get());
  const wasHere = slice.open && slice.ownerSessionId === sessionId;
  const next = isPanelPage(page) ? page : 'root';
  const editFrom = next === 'ownerEdit'
    ? (wasHere && slice.page === 'root' ? 'root' : 'overview')
    : undefined;
  patch({
    ownerSessionId: sessionId,
    open: true,
    page: next,
    // A thread opened from the chat goes back to the chat, not to Overview.
    direct: (next === 'usage' || next.startsWith('ownerThread:')) && !wasHere,
    editFrom,
  });
}

export function closeSessionPanel() {
  patch({ open: false, page: 'root', direct: false, editFrom: undefined });
}

// toggleSessionPanel — the crumb is a toggle: the same tap that opened the
// panel closes it. Asking for a PAGE while the root is open is a push, not a
// close, so the ring can promote an already-open panel to Usage.
export function toggleSessionPanel(sessionId, page = 'root') {
  const slice = sessionPanelSlice(store.get());
  const mine = slice.open && slice.ownerSessionId === sessionId;
  if (mine && (page === 'root' || slice.page === page)) {
    closeSessionPanel();
    return;
  }
  openSessionPanel(sessionId, page);
}

export function setSessionPanelPage(page) {
  const slice = sessionPanelSlice(store.get());
  const next = isPanelPage(page) ? page : 'root';
  const editFrom = next === 'ownerEdit'
    ? (slice.page === 'root' ? 'root' : 'overview')
    : undefined;
  patch({ page: next, direct: false, editFrom });
}

// closeSessionPanelForSession — a deleted conversation cannot keep a dossier
// open. Closing (unloading) does not need this: a saved session still has one.
export function closeSessionPanelForSession(sessionId) {
  const slice = sessionPanelSlice(store.get());
  if (slice.ownerSessionId === sessionId) patch(SESSION_PANEL_CLOSED);
}

/* ── The run facts ─────────────────────────────────────────────────────────
   The other end of the status line's priority rule (statusItemPriority): a
   narrow screen shows fewer things on the LINE, never fewer things known.
   Every fact hides itself when its datum is missing rather than showing an
   invented zero — the same house rule the usage panel keeps.

   Fast is here as a FACT of the run; its control stays in the model picker.
   Context is NOT here: it never leaves the line, and its detail is one row
   down, on the Usage page. */
export function runFacts(session) {
  const s = session || {};
  const facts = [];

  const up = s.runTokensUp;
  const down = s.runTokensDown;
  if ((up || 0) > 0 || (down || 0) > 0) {
    facts.push({ id: 'tokens', label: 'Tokens', value: `↑${fmtTokens(up || 0)} ↓${fmtTokens(down || 0)}` });
  }

  if (typeof s.costUSD === 'number' && s.costUSD > 0) {
    facts.push({ id: 'spend', label: 'Spend', value: fmtCost(s.costUSD) });
  }

  // Turns are counted from the transcript we hold. A truncated history would
  // make the count a lower bound, and a number that is quietly wrong is worse
  // than no number, so it is omitted until the whole conversation is loaded.
  const messages = Array.isArray(s.messages) ? s.messages : [];
  const truncated = !!s.historyTruncated || !!s.olderHistory?.hasMore;
  if (!truncated && messages.length > 0) {
    const turns = messages.filter((m) => m && m.role === 'user').length;
    if (turns > 0) facts.push({ id: 'turns', label: 'Turns', value: String(turns) });
  }

  if (s.fast) facts.push({ id: 'fast', label: 'Fast', value: 'on' });

  if (s.goalActive) {
    facts.push({
      id: 'goal',
      label: 'Goal',
      value: s.goalVerifying ? 'verifying…' : s.goalIteration ? `iteration ${s.goalIteration}` : 'active',
    });
  }

  // Tasks are not a fact any more: they have their own row and page (the
  // Tasks row says the checklist's progress and what waits on you), and a
  // second copy of the same count here would be one too many.

  return facts;
}

/* ── The three rows ────────────────────────────────────────────────────────
   A row says its one-line VERDICT — the thing you came to check — and the page
   behind it carries the detail. The verdict may wear state colour when it IS a
   state (an MCP server down); a plain number never does. */

// usageVerdict names the provider, so a quota never reads as global: it is the
// answer to "can THIS session keep going?", and usageForSession already picks
// the window of the provider this session is on.
export function usageVerdict(session, globalUsage) {
  // A cache streak outranks the quota reading. The quota says how much is
  // left; the streak says the session is spending it several times faster
  // than it should, which is the thing you would want to act on first.
  const cache = cacheVerdict(session);
  if (cache.warn) return cache;

  const u = usageForSession(session, globalUsage);
  const provider = session?.provider || 'anthropic';
  const name = provider === 'openai' ? 'OpenAI' : provider === 'anthropic' ? 'Anthropic' : provider === 'antigravity' ? 'Gemini' : provider;
  const meter = u.fiveHour || u.week;
  if (meter) {
    const label = meter.label || (meter === u.fiveHour ? '5h' : 'week');
    const reset = meter.resetsAt ? ` · ${fmtReset(meter.resetsAt)} left` : '';
    return { text: `${name} · ${label} ${meter.pct}%`, warn: meter.pct >= 90, note: reset };
  }
  if (typeof session?.costUSD === 'number' && session.costUSD > 0) {
    return { text: fmtCost(session.costUSD), warn: false };
  }
  return { text: 'no quota reported', warn: false };
}

export function mcpVerdict(session) {
  const mcp = session?.mcp;
  if (!mcp || !mcp.total) return null; // no servers: no row, not an empty one
  // Waiting for sign-in needs the user but is not a failure: alone it reads
  // amber, and it never counts as down.
  const down = mcp.unhealthy || 0;
  const signin = mcp.auth_required || 0;
  if (down > 0 && signin > 0) {
    return { text: `${down} down · ${signin} needs sign-in`, warn: true };
  }
  if (down > 0) return { text: `${down} down`, warn: true };
  if (signin > 0) return { text: `${signin} needs sign-in`, warn: true, tone: 'warn' };
  const disabled = mcp.disabled > 0 ? ` · ${mcp.disabled} off` : '';
  return { text: `${mcp.total} ready${disabled}`, warn: false };
}

export function artifactsVerdict(count, status) {
  if (status === 'loading' && count === 0) return { text: '…', warn: false };
  if (count === 0) return { text: 'none yet', warn: false };
  return { text: count === 1 ? '1 file' : `${count} files`, warn: false };
}

// splitPath — a folder as the dimmed directory and its bright last segment.
export function splitPath(cwd) {
  const p = shortPath(cwd, 64) || cwd || '';
  const i = p.lastIndexOf('/');
  if (i <= 0) return { dir: '', base: p || '—' };
  return { dir: p.slice(0, i + 1), base: p.slice(i + 1) };
}

// ownerIdentity — what the owner's panel says it is about: its name (the
// roster's, else its conversation's title) and its folder. The desktop head
// carries both; on the phone the sheet is the only place that does.
export function ownerIdentity(owner, session) {
  return { name: owner?.name || sessionTitle(session), ...splitPath(owner?.root || session?.cwd) };
}

// ownerTelemetryStrip — compact 1-row metrics tucked directly under the owner
// sheet header (Tokens, Spend, Context). Respects the house rule: missing or
// zero metrics are omitted rather than invented.
export function ownerTelemetryStrip(session) {
  const s = session || {};
  const items = [];
  const totalTok = (Number(s.runTokensUp) || 0) + (Number(s.runTokensDown) || 0);
  if (totalTok > 0) {
    items.push({ id: 'tokens', label: 'Tokens', value: fmtTokens(totalTok) });
  }
  if (typeof s.costUSD === 'number' && s.costUSD > 0) {
    items.push({ id: 'spend', label: 'Spend', value: fmtCost(s.costUSD) });
  }
  if (typeof s.contextPercent === 'number' && s.contextPercent > 0) {
    const pct = Math.round(s.contextPercent);
    items.push({ id: 'context', label: 'Context', value: `${pct}%`, warn: pct >= 85 });
  }
  return items;
}

// ownerOverviewVerdict — live one-line state summary for the Overview row in
// the owner dossier. Quiet when nothing is waiting, working or unread.
export function ownerOverviewVerdict(owner) {
  const summary = childrenSummary(owner?.children || []);
  const parts = [];
  if (summary.waiting > 0) parts.push(`${summary.waiting} waiting`);
  if (summary.working > 0) parts.push(`${summary.working} running`);
  if (parts.length > 0) {
    return {
      text: parts.join(' · '),
      warn: summary.waiting > 0,
      tone: summary.waiting > 0 ? 'warn' : '',
      dot: summary.waiting > 0 ? 'yellow' : 'blue',
    };
  }
  if (summary.unread > 0) {
    return { text: `${summary.unread} unread`, warn: false, tone: '', dot: 'mauve' };
  }
  return { text: '', warn: false, tone: '', dot: '' };
}

// ownerBookVerdict — page count for the Book row once the book is loaded; the
// archive is not part of what the book says today.
export function ownerBookVerdict(files, loaded) {
  const n = loaded && Array.isArray(files) ? livePageCount(files) : 0;
  if (!n) return '';
  return n === 1 ? '1 page' : `${n} pages`;
}
