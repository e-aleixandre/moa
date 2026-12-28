import { afterEach, beforeEach, describe, expect, mock, test } from 'bun:test';
import { h, render } from 'preact';
import { installMiniDom } from '../testing/mini-dom.js';
import { A, B, batch, entry, reportMessage } from '../testing/owner-reports.js';

globalThis.requestAnimationFrame ??= (fn) => setTimeout(fn, 0);
globalThis.cancelAnimationFrame ??= (id) => clearTimeout(id);
const realHooks = { ...(await import('../../node_modules/preact/hooks/dist/hooks.module.js')) };
mock.module('preact/hooks', () => realHooks);
const markdown = await import('./util/markdown.js');
mock.module('./util/markdown.js', () => ({
  ...markdown,
  renderMarkdown: (t) => `<p>${t}</p>`,
  renderUserMarkdown: (text, mentions = []) => {
    let out = String(text || '');
    (mentions || []).forEach((m, i) => {
      out = out.replace(`@${m.label}`, `<span class="md-mention md-mention-${i}">@${m.label}</span>`);
    });
    return `<p>${out}</p>`;
  },
}));

const { useStore } = await import('../hooks/useStore.js');
const { store, setState, updateSession } = await import('./store.js');
const SA = await import('./session-actions.js');
const { openSession, afterVisibilityChange, __resetBootForTests } = await import('./tile-actions.js');
const { installOpenSessionNavigation, openSessionInPlace } = await import('./push-navigation.js');
const { pruneDrawerCollapsed } = await import('./util/project-sessions.js');
const { isDormantOwner, ownerRows, DORMANT_AFTER_MS } = await import('./owners-model.js');
const { ownerOverviewVerdict } = await import('./session-panel.js');
const { selectDesktopChrome, __resetDesktopChromeForTests } = await import('../layout/Sidebar/sessions.js');
const { selectMobileChrome } = await import('../layout/mobile/MobileConversationScreen/chrome.js');
const { Sidebar } = await import('../layout/Sidebar/Sidebar.jsx?cold-start-test');
const { OwnerOverview } = await import('../components/Owners/Owners.jsx?cold-start-test');
const { CommandPalette } = await import('../components/CommandPalette/CommandPalette.jsx?cold-start-test');
const { conversationIndex, conversationMatches } = await import('../components/CommandPalette/palette-results.js');
const { sessionSuggestions, pickMention } = await import('./composer-suggest.js');
const { serializeMentions, withLiveMeta, sessionMentionIds } = await import('./util/mentions.js');
const { MentionedText } = await import('../components/UserWaypoint/MentionedText.jsx?cold-start-test');
const { ReportRows } = await import('../components/ReportRows/ReportRows.jsx?cold-start-test');
const { SessionChip } = await import('../components/SessionChip/SessionChip.jsx?cold-start-test');
const { SessionMention } = await import('../components/SessionChip/SessionMention.jsx?cold-start-test');
const { openTaskSession } = await import('../components/Tasks/parts.jsx?cold-start-test');
const { openConversation, joinItems } = await import('../components/ForYou/ForYou.jsx?cold-start-test');
const { projectStream } = await import('./stream-model.js');

const realFetch = globalThis.fetch;
const tick = (ms = 25) => new Promise((r) => setTimeout(r, ms));

// In-memory mock server speaking the exact Go /api/sessions contract (lite + full + deltas + ?ids=).
function createMockSessionsServer() {
  const srv = {
    instance: 'srv-1',
    liteRev: 0,
    fullRev: 0,
    liteSeen: new Map(),
    fullSeen: new Map(),
    liteDel: new Map(),
    fullDel: new Map(),
    items: new Map(),
    log: [],
    legacyMode: false,
    failFullOnce: false,
    fullGate: null,
    idsGate: null,
    resumed: [],
  };

  srv.put = (info) => {
    const prev = srv.items.get(info.id);
    const fullInfo = {
      title: info.id,
      state: 'idle',
      cwd: '/proj/alpha',
      model: 'claude-sonnet-4-6',
      created: '2026-12-20T10:00:00Z',
      updated: '2026-12-28T12:00:00Z',
      server_instance: srv.instance,
      ...prev,
      ...info,
    };
    srv.items.set(fullInfo.id, fullInfo);
  };

  srv.remove = (id) => {
    srv.items.delete(id);
    if (srv.liteRev > 0) {
      srv.liteRev += 1;
      srv.liteSeen.delete(id);
      srv.liteDel.set(id, srv.liteRev);
    }
    if (srv.fullRev > 0) {
      srv.fullRev += 1;
      srv.fullSeen.delete(id);
      srv.fullDel.set(id, srv.fullRev);
    }
  };

  function allSorted() {
    return [...srv.items.values()].sort(
      (a, b) => Date.parse(b.updated) - Date.parse(a.updated) || a.id.localeCompare(b.id),
    );
  }

  function buildLite() {
    const all = allSorted();
    const counts = { total: 0, all_ordinary: 0, by_project: {}, by_owner: {} };
    const included = [];
    let recent = 0;
    for (const info of all) {
      if (info.state !== 'saved') {
        included.push(info);
        continue;
      }
      if (info.kind !== 'owner' && info.owner_id) {
        const cur = counts.by_owner[info.owner_id] || { count: 0, latest_updated: '' };
        cur.count += 1;
        if (!cur.latest_updated || Date.parse(info.updated) > Date.parse(cur.latest_updated)) {
          cur.latest_updated = info.updated;
        }
        counts.by_owner[info.owner_id] = cur;
      }
      const isOrdinary = info.kind !== 'owner' && !(info.origin === 'owner' && info.owner_id);
      const waits = (info.open_question_ids?.length || 0) > 0 || (info.pending_secret_ids?.length || 0) > 0;
      if (isOrdinary) {
        counts.all_ordinary += 1;
        if (!waits) {
          counts.total += 1;
          const pk = (info.cwd || '').replace(/\/+$/, '') || (info.cwd ? '/' : '');
          counts.by_project[pk] = (counts.by_project[pk] || 0) + 1;
        }
      }
      let keep = info.kind === 'owner'
        || waits
        || !!info.unseen
        || !!info.owner_question
        || srv.liteSeen.has(info.id);
      if (!keep && isOrdinary && recent < 12) {
        recent += 1;
        keep = true;
      } else if (keep && isOrdinary && !waits) {
        recent += 1;
      }
      if (keep) included.push(info);
    }
    return { included, counts };
  }

  function observe(seenMap, delMap, getRev, setRev, prefix, sinceHeader, list) {
    if (getRev() === 0) {
      setRev(1);
      for (const item of list) seenMap.set(item.id, { json: JSON.stringify(item), at: 1 });
    } else {
      const next = getRev() + 1;
      let bumped = false;
      const present = new Set();
      for (const item of list) {
        present.add(item.id);
        const j = JSON.stringify(item);
        const prev = seenMap.get(item.id);
        if (!prev || prev.json !== j) {
          bumped = true;
          seenMap.set(item.id, { json: j, at: next });
          delMap.delete(item.id);
        }
      }
      for (const id of [...seenMap.keys()]) {
        if (!present.has(id)) {
          bumped = true;
          seenMap.delete(id);
          delMap.set(id, next);
        }
      }
      if (bumped) setRev(next);
    }
    const rev = `${prefix}${getRev()}`;
    const sinceSeq = sinceHeader?.startsWith(prefix) ? Number(sinceHeader.slice(prefix.length)) : 0;
    if (!sinceSeq || sinceSeq > getRev()) {
      return { isDelta: false, rev, upserted: [], deleted: [] };
    }
    const upserted = sinceSeq < getRev()
      ? list.filter((it) => (seenMap.get(it.id)?.at || 0) > sinceSeq)
      : [];
    const deleted = sinceSeq < getRev()
      ? [...delMap.entries()].filter(([, at]) => at > sinceSeq).map(([id]) => id)
      : [];
    return { isDelta: true, rev, upserted, deleted };
  }

  srv.fetch = async (url, opts = {}) => {
    const u = String(url);
    const method = opts?.method || 'GET';
    const headers = opts?.headers || {};
    srv.log.push({
      method,
      url: u,
      savedHeader: headers['X-Moa-Sessions-Saved'] || '',
      sinceHeader: headers['X-Moa-Sessions-Since'] || '',
    });

    if (method === 'POST' && /^\/api\/sessions\/[^/]+\/resume$/.test(u)) {
      const id = u.split('/')[3];
      const cur = srv.items.get(id);
      if (!cur) return new Response('not found', { status: 404 });
      const resumed = { ...cur, state: 'idle' };
      srv.items.set(id, resumed);
      srv.resumed.push(id);
      return Response.json(resumed);
    }
    if (method === 'POST' && /^\/api\/sessions\/[^/]+\/close$/.test(u)) {
      const id = u.split('/')[3];
      const cur = srv.items.get(id);
      if (!cur) return new Response('not found', { status: 404 });
      srv.items.set(id, { ...cur, state: 'saved' });
      return Response.json({ ok: true });
    }
    if (method === 'DELETE' && /^\/api\/sessions\/[^/]+$/.test(u)) {
      const id = u.split('/')[3];
      srv.remove(id);
      return new Response(null, { status: 204 });
    }
    if (method === 'GET' && u.startsWith('/api/sessions?')) {
      const parsed = new URL(u, 'http://localhost');
      const idsParam = parsed.searchParams.get('ids');
      if (idsParam) {
        if (srv.idsGate) await srv.idsGate;
        const found = idsParam.split(',').map((id) => srv.items.get(id)).filter(Boolean);
        return Response.json(found);
      }
      const wantsLite = !srv.legacyMode && (
        parsed.searchParams.get('saved') === 'counts' || headers['X-Moa-Sessions-Saved'] === 'counts'
      );
      if (!wantsLite) {
        if (srv.fullGate) await srv.fullGate;
        if (srv.failFullOnce) {
          srv.failFullOnce = false;
          return new Response('server overloaded', { status: 503 });
        }
        const full = allSorted();
        const obs = observe(
          srv.fullSeen, srv.fullDel, () => srv.fullRev, (v) => { srv.fullRev = v; },
          `${srv.instance}:owners:`, headers['X-Moa-Sessions-Since'] || '', full,
        );
        const h = new Headers({ 'X-Moa-Sessions-Rev': obs.rev });
        if (obs.isDelta) {
          return new Response(JSON.stringify({ delta: true, revision: obs.rev, upserted: obs.upserted, deleted: obs.deleted }), { headers: h });
        }
        return new Response(JSON.stringify(full), { headers: h });
      }

      const { included, counts } = buildLite();
      const obs = observe(
        srv.liteSeen, srv.liteDel, () => srv.liteRev, (v) => { srv.liteRev = v; },
        `${srv.instance}:owners-lite:`, headers['X-Moa-Sessions-Since'] || '', included,
      );
      const h = new Headers({ 'X-Moa-Sessions-Rev': obs.rev });
      if (obs.isDelta) {
        return new Response(JSON.stringify({
          delta: true, revision: obs.rev, upserted: obs.upserted, deleted: obs.deleted, saved_counts: counts,
        }), { headers: h });
      }
      return new Response(JSON.stringify({
        sessions: included, revision: obs.rev, saved_counts: counts,
      }), { headers: h });
    }
    if (u === '/api/capabilities') return Response.json({ workspaceRoot: '/proj/alpha', homeDir: '/home/ana', defaultModel: 'sonnet' });
    if (u === '/api/models') return Response.json([]);
    if (u.startsWith('/api/search/messages')) return Response.json({ matches: [], hasMore: false });
    return Response.json({});
  };

  return srv;
}

let uninstallDom;
let root;
let S;
const savedGlobals = {};

beforeEach(() => {
  uninstallDom = installMiniDom();
  const Proto = Object.getPrototypeOf(globalThis.document.body);
  if (!Object.getOwnPropertyDescriptor(Proto, 'className')?.set) {
    const getter = Object.getOwnPropertyDescriptor(Proto, 'className')?.get;
    Object.defineProperty(Proto, 'className', {
      get: getter,
      set(val) { this.setAttribute('class', String(val || '')); },
      configurable: true,
    });
  }
  if (!Object.getOwnPropertyDescriptor(Proto, 'textContent')?.set) {
    const getter = Object.getOwnPropertyDescriptor(Proto, 'textContent')?.get;
    Object.defineProperty(Proto, 'textContent', {
      get: getter,
      set(val) {
        this.childNodes = val ? [globalThis.document.createTextNode(String(val))] : [];
      },
      configurable: true,
    });
  }
  if (!Object.getOwnPropertyDescriptor(Proto, 'innerHTML')) {
    Object.defineProperty(Proto, 'innerHTML', {
      get() { return this._html || ''; },
      set(val) {
        this._html = String(val || '');
        this.childNodes = [];
        const re = /<span class="([^"]+)">([^<]*)<\/span>/g;
        let m;
        while ((m = re.exec(this._html)) !== null) {
          const sp = globalThis.document.createElement('span');
          sp.setAttribute('class', m[1]);
          sp.dataset = {};
          sp.appendChild(globalThis.document.createTextNode(m[2]));
          this.appendChild(sp);
        }
      },
      configurable: true,
    });
  }
  for (const k of ['window', 'requestAnimationFrame', 'cancelAnimationFrame']) savedGlobals[k] = globalThis[k];
  globalThis.window ??= {
    innerWidth: 390,
    innerHeight: 844,
    setTimeout: (...a) => setTimeout(...a),
    clearTimeout: (id) => clearTimeout(id),
    addEventListener() {},
    removeEventListener() {},
  };
  globalThis.requestAnimationFrame = (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame = (id) => clearTimeout(id);
  root = globalThis.document.createElement('div');
  globalThis.document.body.appendChild(root);

  S = createMockSessionsServer();
  globalThis.fetch = S.fetch;
  __resetBootForTests();
  __resetDesktopChromeForTests();
  SA.__resetSessionsForTests();
  setState({
    sessions: {},
    sessionsLoaded: true,
    activeSession: null,
    isMobile: true,
    view: null,
    inboxOpen: false,
    owners: { list: [], loaded: true, error: null, retrying: false },
  });
});

afterEach(() => {
  render(null, root);
  globalThis.fetch = realFetch;
  for (const [k, v] of Object.entries(savedGlobals)) {
    if (v === undefined) delete globalThis[k];
    else globalThis[k] = v;
  }
  uninstallDom();
});

describe('Cold-start deferred saved sessions (PR 1)', () => {
  test('C1 search (⌘K and mobile) shows loading state while archive loads, finds omitted saved sessions by title, and keeps PR #349 ranking', async () => {
    S.put({ id: 'open-1', title: 'Active session', state: 'idle', updated: '2026-12-28T15:00:00Z' });
    // Seed 16 saved sessions so the older 4 are omitted from the cold-start lite payload:
    for (let i = 0; i < 12; i++) {
      S.put({
        id: `recent-${i}`,
        title: `Recent work ${i}`,
        state: 'saved',
        updated: new Date(Date.parse('2026-12-28T14:00:00Z') - i * 60000).toISOString(),
      });
    }
    // Older omitted saved sessions testing PR #349 exact > prefix > substring > multi-term ranking:
    S.put({ id: 'saved-sub', title: 'Old migration helper', state: 'saved', updated: '2026-11-10T10:00:00Z' });
    S.put({ id: 'saved-exact', title: 'migration', state: 'saved', updated: '2026-11-01T10:00:00Z' });
    S.put({ id: 'saved-prefix', title: 'migration script', state: 'saved', updated: '2026-11-05T10:00:00Z' });

    await SA.loadSessions();
    expect(S.log[0].savedHeader).toBe('counts');
    expect(store.get().savedSessionsLoaded).toBe(false);
    expect(store.get().sessions['saved-exact']).toBeUndefined();

    // Hold full archive fetch so we can verify loading UX ("Loading saved sessions…", never "No results"):
    let releaseFull;
    S.fullGate = new Promise((r) => { releaseFull = r; });

    render(h(CommandPalette, { open: true, context: 'mobile', onClose() {} }), root);
    await tick();
    expect(store.get().savedSessionsLoading).toBe(true);

    const input = root.querySelector('.pal-input');
    input.value = 'migration';
    input.dispatch('input', { target: input, currentTarget: input });
    await tick();
    expect(root.textContent).toContain('Loading saved sessions…');
    expect(root.textContent).not.toContain('No results');

    // Release full archive: omitted saved sessions appear and follow exact PR #349 ranking!
    releaseFull();
    await tick(40);
    expect(store.get().savedSessionsLoaded).toBe(true);
    expect(store.get().sessions['saved-exact']?.title).toBe('migration');

    const idx = conversationIndex(store.get().sessions, store.get().owners.list);
    const ranked = conversationMatches(idx, ['migration'], false).names.map((r) => r.id);
    expect(ranked).toEqual(['saved-exact', 'saved-prefix', 'saved-sub']);
  });

  test('C2 @ mentions keep unloaded saved session metadata on send and resolve MentionedText without false "deleted" flash', async () => {
    S.put({ id: 'open-1', title: 'Current chat', state: 'idle', updated: '2026-12-28T15:00:00Z' });
    for (let i = 0; i < 13; i++) {
      S.put({
        id: `recent-${i}`,
        title: `Recent ${i}`,
        state: 'saved',
        updated: new Date(Date.parse('2026-12-28T14:00:00Z') - i * 60000).toISOString(),
      });
    }
    S.put({ id: 'saved-target', title: 'Billing audit', state: 'saved', updated: '2026-10-01T10:00:00Z' });

    await SA.loadSessions();
    expect(store.get().sessions['saved-target']).toBeUndefined();

    // 1. Composer @ menu suggestion from server's mention-sessions endpoint:
    const suggestions = sessionSuggestions([
      { id: 'saved-target', title: 'Billing audit', state: 'saved', saved: true, updated: '2026-10-01T10:00:00Z' },
    ]);
    const picked = pickMention(suggestions[0], []);
    const refreshed = withLiveMeta([picked], { owners: [], sessions: store.get().sessions });
    const text = 'Check @Billing audit please';
    const serialized = serializeMentions(text, refreshed, { ownerConversation: false });
    expect(serialized).toContain('@Billing audit = session/saved-target · "Billing audit" · saved');
    expect(sessionMentionIds(text, refreshed)).toEqual(['saved-target']);

    // 2. MentionedText rendering @Billing audit + a truly deleted @Ghost session:
    let releaseIds;
    S.idsGate = new Promise((r) => { releaseIds = r; });

    const mentions = [
      { label: 'Billing audit', type: 'session', id: 'saved-target', meta: { title: 'Billing audit', state: 'saved' } },
      { label: 'Ghost', type: 'session', id: 'truly-deleted', meta: { title: 'Ghost', state: 'saved' } },
    ];
    render(h(MentionedText, { text: 'Look at @Billing audit and @Ghost', mentions }), root);

    // While ?ids= is in flight, NEITHER pill may falsely claim "deleted":
    expect(root.textContent).not.toContain('deleted');

    S.idsGate = null;
    releaseIds();
    await tick(40);

    // Once resolved: saved-target is clickable and NOT deleted; truly-deleted shows "deleted"!
    const pills = root.byClass('md-mention');
    const savedPill = pills.find((p) => p.textContent.includes('@Billing audit'));
    const ghostPill = pills.find((p) => p.textContent.includes('@Ghost'));
    expect(savedPill.textContent).not.toContain('deleted');
    expect(savedPill.getAttribute('role')).toBe('button');
    expect(ghostPill.textContent).toContain('deleted');

    // Tapping @Billing audit opens (and auto-resumes) the saved session!
    afterVisibilityChange(); // complete bootstrap pass
    savedPill.dispatch('click');
    await tick(30);
    expect(store.get().activeSession).toBe('saved-target');
    expect(S.resumed).toContain('saved-target');
  });

  test('C3 opens an omitted saved session via link (?session=), push/native notice, For you, Tasks, and child report / chip', async () => {
    S.put({ id: 'open-1', title: 'Main active', state: 'idle', updated: '2026-12-28T15:00:00Z' });
    for (let i = 0; i < 13; i++) {
      S.put({
        id: `recent-${i}`,
        title: `Recent ${i}`,
        state: 'saved',
        updated: new Date(Date.parse('2026-12-28T14:00:00Z') - i * 60000).toISOString(),
      });
    }
    const omittedIds = ['saved-link', 'saved-push', 'saved-native', 'saved-foryou', 'saved-task', A, B];
    for (const id of omittedIds) {
      S.put({ id, title: `Title of ${id}`, state: 'saved', updated: '2026-09-15T10:00:00Z' });
    }

    // 1. Cold link (?session=saved-link):
    await SA.loadSessions();
    for (const id of omittedIds) expect(store.get().sessions[id]).toBeUndefined();
    await SA.ensureSession('saved-link');
    expect(openSession('saved-link')).toBe(true);
    expect(store.get().activeSession).toBe('saved-link');
    await tick(30);
    expect(S.resumed).toContain('saved-link');

    // 2. Warm Service Worker push notification (open-session) & Native MoaNavigation.openSession:
    const swListeners = new Set();
    const fakeSW = {
      addEventListener: (_, fn) => swListeners.add(fn),
      removeEventListener: (_, fn) => swListeners.delete(fn),
    };
    const cleanupSW = installOpenSessionNavigation({ serviceWorker: fakeSW });
    const acks = [];
    for (const fn of swListeners) {
      fn({
        data: { type: 'open-session', sessionId: 'saved-push', requestId: 'req-1' },
        ports: [{ postMessage: (msg) => acks.push(msg) }],
      });
    }
    await tick(40);
    cleanupSW();
    expect(store.get().activeSession).toBe('saved-push');
    expect(acks).toEqual([{ type: 'open-session-ack', requestId: 'req-1' }]);

    expect(await openSessionInPlace('saved-native')).toBe(true);
    expect(store.get().activeSession).toBe('saved-native');

    // 3. From For You (openConversation):
    setState({ view: 'foryou' });
    openConversation('saved-foryou');
    await tick(30);
    expect(store.get().view).toBeNull();
    expect(store.get().activeSession).toBe('saved-foryou');

    // 4. From Tasks (openTaskSession):
    setState({ view: 'tasks' });
    expect(openTaskSession('saved-task')).toBe(true);
    await tick(30);
    expect(store.get().view).toBeNull();
    expect(store.get().activeSession).toBe('saved-task');

    // 5. From child report (ReportRows) and inline SessionMention / SessionChip — batched into ONE ?ids= call!
    S.log = [];
    const rpt = entry(A, 'Fallback child A', { said: 'All checks green.' });
    const [block] = projectStream({ id: 'owner-sess', messages: [reportMessage(batch(rpt), [{ id: A, title: '', status: 'done' }])] });
    render(
      h('div', null,
        h(ReportRows, { ...block, onOpenSession: openSession }),
        h(SessionMention, { sessionId: B, onOpen: openSession }),
      ),
      root,
    );
    await tick(40);

    const idCalls = S.log.filter((l) => l.url.includes('ids='));
    expect(idCalls).toHaveLength(1);
    expect(idCalls[0].url).toContain(encodeURIComponent(A));
    expect(idCalls[0].url).toContain(encodeURIComponent(B));

    // Expand ReportRow -> "Open session" button is present and opens child A!
    root.byClass('rpt-row')[0].dispatch('click');
    await tick(10);
    const openBtn = root.byClass('rpt-act').find((b) => b.textContent.includes('Open session'));
    expect(openBtn).toBeTruthy();
    openBtn.dispatch('click');
    await tick(20);
    expect(store.get().activeSession).toBe(A);

    // SessionMention turned inline `B` into a clickable SessionChip with its real loaded title:
    const chip = root.byClass('session-chip').find((c) => c.textContent.includes(`Title of ${B}`));
    expect(chip).toBeTruthy();
    chip.dispatch('click');
    await tick(20);
    expect(store.get().activeSession).toBe(B);
  });

  test('C4 preserves Saved & project counts, owner saved children & dormancy, saved unreads/open questions, and Saved loading/retry UX', async () => {
    const now = Date.now();
    const recentIso = new Date(now - 3600_000).toISOString();
    const oldIso = new Date(now - (DORMANT_AFTER_MS + 86400_000)).toISOString();

    setState({
      isMobile: false,
      drawerCollapsed: { '/proj/only-saved': true },
      owners: {
        loaded: true,
        error: null,
        retrying: false,
        list: [
          { id: 'own-active-child', name: 'Bistro', root: '/proj/bistro', session_id: 's-own-1', session_state: 'idle' },
          { id: 'own-dormant', name: 'Archive', root: '/proj/archive', session_id: 's-own-2', session_state: 'idle' },
        ],
      },
    });

    S.put({ id: 's-own-1', title: 'Bistro', kind: 'owner', state: 'idle', cwd: '/proj/bistro', updated: oldIso });
    S.put({ id: 's-own-2', title: 'Archive', kind: 'owner', state: 'idle', cwd: '/proj/archive', updated: oldIso });
    S.put({ id: 'live-bistro', title: 'Fix menu', state: 'idle', cwd: '/proj/bistro', owner_id: 'own-active-child', updated: recentIso });

    // 15 ordinary saved sessions in /proj/bistro + 5 in /proj/only-saved + 3 owner-dispatched saved children:
    for (let i = 0; i < 15; i++) {
      S.put({
        id: `bistro-saved-${i}`,
        title: `Bistro saved ${i}`,
        state: 'saved',
        cwd: '/proj/bistro',
        owner_id: 'own-active-child',
        updated: new Date(now - (i + 2) * 3600_000).toISOString(),
      });
    }
    for (let i = 0; i < 5; i++) {
      S.put({
        id: `only-saved-${i}`,
        title: `Only saved ${i}`,
        state: 'saved',
        cwd: '/proj/only-saved',
        updated: oldIso,
      });
    }
    for (let i = 0; i < 3; i++) {
      S.put({
        id: `arch-child-${i}`,
        title: `Old child ${i}`,
        state: 'saved',
        origin: 'owner',
        owner_id: 'own-dormant',
        cwd: '/proj/archive',
        updated: oldIso,
      });
    }
    // Saved session with an open question + saved child with unseen=true:
    S.put({
      id: 'saved-asking',
      title: 'Deploy confirmation',
      state: 'saved',
      cwd: '/proj/bistro',
      owner_id: 'own-active-child',
      open_question_ids: ['q-deploy'],
      updated: oldIso,
    });
    S.put({
      id: 'saved-unread',
      title: 'Finished audit',
      state: 'saved',
      cwd: '/proj/bistro',
      owner_id: 'own-active-child',
      unseen: true,
      updated: oldIso,
    });

    await SA.loadSessions();

    // 1. Collapsed folder with ONLY saved sessions was NOT pruned from store.drawerCollapsed:
    expect(store.get().drawerCollapsed['/proj/only-saved']).toBe(true);
    expect(pruneDrawerCollapsed({ '/proj/only-saved': true }, [], store.get().savedCounts.byProject)).toEqual({
      '/proj/only-saved': true,
    });

    // 2. Saved session with open question and saved child with unseen=true ARE in state.sessions at cold start:
    expect(store.get().sessions['saved-asking']?.questionIds).toEqual(['q-deploy']);
    expect(store.get().sessions['saved-unread']?.unseen).toBe(true);

    // ForYou joinItems resolves the asking saved session's real title & owner:
    const fyJoined = joinItems(
      [{ id: 'q-deploy', kind: 'question', session_id: 'saved-asking', since: recentIso }],
      store.get().sessions,
      store.get().owners.list,
    );
    expect(fyJoined[0].session).toBe('Deploy confirmation');
    expect(fyJoined[0].owner?.id).toBe('own-active-child');

    // 3. Dormancy & ownerOverviewVerdict:
    const dChrome = selectDesktopChrome(store.get());
    const bistroOwner = dChrome.owners.find((o) => o.id === 'own-active-child');
    const archiveOwner = dChrome.owners.find((o) => o.id === 'own-dormant');
    expect(isDormantOwner(bistroOwner, now)).toBe(false);
    expect(isDormantOwner(archiveOwner, now)).toBe(true);
    // Bistro has 1 asking saved child ('1 waiting') and 1 unread saved child:
    expect(ownerOverviewVerdict(bistroOwner).text).toBe('1 waiting');

    // Mobile chrome reports exact allOrdinary saved count (15 bistro + 5 only-saved + 1 asking + 1 unread = 22) and top 3 recentSaved:
    const mChrome = selectMobileChrome(store.get(), true);
    expect(mChrome.savedCount).toBe(22);
    expect(mChrome.recentSaved).toHaveLength(3);

    function ConnectedSidebar({ mode }) {
      const c = useStore(selectDesktopChrome);
      return h(Sidebar, {
        active: c.active,
        saved: c.saved,
        owners: c.owners,
        mode,
        onNewOwner() {},
        onSelectSession() {},
      });
    }

    // 4. Sidebar in Recent mode shows exact parked Saved count (15 + 5 + 1 unread = 21; asking is lifted into Needs attention!):
    render(h(ConnectedSidebar, { mode: 'recent' }), root);
    const doorLabels = () => root.byClass('sl-door').map((n) => n.getAttribute('aria-label'));
    expect(doorLabels()).toContain('Saved sessions, 21');
    // And saved-asking is visible right in Needs attention on the root list!
    expect(root.textContent).toContain('Deploy confirmation');

    // Switch Sidebar to "By project": shows Bistro's exact project saved count (16 = 15 + saved-unread)!
    render(h(ConnectedSidebar, { mode: 'project' }), root);
    expect(doorLabels()).toContain('Saved sessions in bistro, 16');

    // 5. Enter Saved with first full fetch failing -> shows loading with true count 16, then error + "Try again", then all 16 rows!
    S.failFullOnce = true;
    let releaseFull;
    S.fullGate = new Promise((r) => { releaseFull = r; });

    root.byClass('sl-door').find((n) => n.getAttribute('aria-label') === 'Saved sessions in bistro, 16').dispatch('click');
    await tick(20);
    expect(root.textContent).toContain('Loading saved sessions…');
    expect(root.textContent).not.toContain('No saved sessions');
    expect(root.querySelector('.sl-n')?.textContent).toBe('16');

    S.fullGate = null;
    releaseFull();
    await tick(40);
    expect(root.textContent).toContain('Couldn’t load saved sessions');

    // Retry succeeds and loads all saved sessions (including Archive's 3 owner-origin saved children):
    const retryBtn = root.querySelector('.sl-none-clear');
    retryBtn.dispatch('click');
    await tick(40);
    expect(store.get().savedSessionsLoaded).toBe(true);
    expect(root.byClass('sl-level')[0].byClass('zl-row')).toHaveLength(16);

    // OwnerOverview for Archive now lists all 3 saved children:
    const refreshedOwners = ownerRows(store.get().owners.list, store.get().sessions);
    render(h(OwnerOverview, { owner: refreshedOwners.find((o) => o.id === 'own-dormant') }), root);
    expect(root.textContent).toContain('All · 3');
    expect(root.textContent).toContain('Old child 0');
  });

  test('C4b OwnerOverview with 0 open children and deferred saved children shows true counts + loading state instead of empty project text', async () => {
    S.put({ id: 's-own', title: 'Solo Owner', kind: 'owner', state: 'idle', cwd: '/proj/solo', updated: '2026-12-28T10:00:00Z' });
    for (let i = 0; i < 4; i++) {
      S.put({
        id: `solo-child-${i}`,
        title: `Solo child ${i}`,
        state: 'saved',
        origin: 'owner',
        owner_id: 'own-solo',
        cwd: '/proj/solo',
        updated: '2026-12-20T10:00:00Z',
      });
    }
    setState({
      owners: { loaded: true, error: null, retrying: false, list: [{ id: 'own-solo', name: 'Solo', root: '/proj/solo', session_id: 's-own', session_state: 'idle' }] },
    });

    await SA.loadSessions();
    // Owner-origin saved children are omitted at cold start, but savedCounts.byOwner knows all 4:
    expect(store.get().sessions['solo-child-0']).toBeUndefined();

    let releaseFull;
    S.fullGate = new Promise((r) => { releaseFull = r; });

    const [ownerRow] = ownerRows(store.get().owners.list, store.get().sessions, undefined, null, null, store.get().savedCounts.byOwner);
    render(h(OwnerOverview, { owner: ownerRow }), root);
    await tick(15);

    expect(root.textContent).not.toContain('No session has run in this project yet.');
    expect(root.textContent).toContain('All · 4');
    expect(root.textContent).toContain('Loading saved sessions…');

    S.fullGate = null;
    releaseFull();
    await tick(40);
    expect(store.get().sessions['solo-child-3']?.title).toBe('Solo child 3');
  });

  test('C5 delta transitions in lite mode: close/reopen/delete here and elsewhere + retained lastInfos rule from #353 + idle poll no-op', async () => {
    S.put({ id: 'vis-a', title: 'Visible A', state: 'idle', cwd: '/proj/alpha', updated: '2026-10-01T10:00:00Z' });
    S.put({ id: 'open-b', title: 'Open B', state: 'idle', cwd: '/proj/alpha', updated: '2026-12-28T15:00:00Z' });
    for (let i = 0; i < 14; i++) {
      S.put({
        id: `parked-${i}`,
        title: `Parked ${i}`,
        state: 'saved',
        cwd: '/proj/alpha',
        updated: new Date(Date.parse('2026-12-28T14:00:00Z') - i * 60000).toISOString(),
      });
    }

    await SA.loadSessions();
    expect(store.get().savedCounts.total).toBe(14);
    expect(store.get().sessions['parked-13']).toBeUndefined();

    // Idle lite delta poll does NOT touch store references:
    const beforeSessions = store.get().sessions;
    const beforeCounts = store.get().savedCounts;
    await SA.loadSessions();
    expect(store.get().sessions).toBe(beforeSessions);
    expect(store.get().savedCounts).toBe(beforeCounts);

    // 1. Visible session 'vis-a' (with old Updated timestamp) is closed on ANOTHER device while visible here:
    setState({ activeSession: 'vis-a' });
    S.put({ id: 'vis-a', state: 'saved' });
    await SA.loadSessions(); // lite delta arrives; wsOwns discards state='saved' while vis-a is visible!
    expect(store.get().sessions['vis-a'].state).toBe('idle');
    expect(store.get().savedCounts.total).toBe(15);

    // User switches to 'open-b'; next poll is an EMPTY lite delta -> retained lastInfos MUST apply state='saved'!
    setState({ activeSession: 'open-b' });
    await SA.loadSessions();
    expect(store.get().sessions['vis-a'].state).toBe('saved');

    // 2. Omitted saved session 'parked-13' is reopened on ANOTHER device -> enters state.sessions via lite delta!
    S.put({ id: 'parked-13', state: 'idle' });
    await SA.loadSessions();
    expect(store.get().sessions['parked-13']?.state).toBe('idle');
    expect(store.get().savedCounts.total).toBe(14);

    // 3. Ad-hoc resolved saved session 'parked-12' is deleted on ANOTHER device -> removed via lite delta!
    await SA.ensureSession('parked-12');
    expect(store.get().sessions['parked-12']?.state).toBe('saved');
    S.remove('parked-12');
    await SA.loadSessions();
    expect(store.get().sessions['parked-12']).toBeUndefined();
    expect(store.get().savedCounts.total).toBe(13);

    // 4. Closing or deleting a session refreshes savedCounts immediately from the server:
    await SA.closeSession('open-b');
    expect(store.get().savedCounts.total).toBe(14);
    await SA.deleteSession('parked-11');
    expect(store.get().savedCounts.total).toBe(13);
  });

  test('C6 additive compatibility: new client against older server returning plain []SessionInfo adopts full mode with zero extra requests', async () => {
    S.legacyMode = true;
    S.put({ id: 's1', title: 'Live', state: 'idle' });
    S.put({ id: 's2', title: 'Old saved', state: 'saved', updated: '2025-01-01T00:00:00Z' });

    await SA.loadSessions();
    expect(store.get().savedSessionsLoaded).toBe(true);
    expect(store.get().savedCounts).toBeNull();
    expect(store.get().sessions.s2?.state).toBe('saved');

    S.log = [];
    await SA.ensureSavedSessions();
    await SA.ensureSession('s2');
    expect(S.log).toHaveLength(0);
  });
});

const { TasksScreen } = await import('../components/Tasks/TasksScreen.jsx?cold-start-test');
const { MobileTasksView } = await import('../components/Tasks/MobileTasksView.jsx?cold-start-test');
const { EventHooks } = await import('../components/EventHooks/EventHooks.jsx?cold-start-test');
const { NewsRow } = await import('../components/ForYou/ForYou.jsx?cold-start-test');
const { ActivityLedger } = await import('../components/ActivityLedger/ActivityLedger.jsx?cold-start-test');
const { HeartbeatRow } = await import('../components/ReportRows/HeartbeatRow.jsx?cold-start-test');
const { inboxCards, openEventSession } = await import('./events.js');
const { sessionName } = await import('./tasks-model.js');
const { targetName } = await import('./schedule-model.js');
const { releaseStaleSaved } = await import('./tile-actions.js');
const { createSplit, createTile } = await import('./tileTree.js');

const isoHoursAgo = (h) => new Date(Date.parse('2026-12-28T12:00:00Z') - h * 3600e3).toISOString();
const seedParked = (n = 40) => {
  for (let i = 0; i < n; i++) {
    S.put({ id: `sv-${i}`, title: `Saved ${i}`, state: 'saved', updated: isoHoursAgo(i + 1) });
  }
};
const countFullRosterCalls = () => S.log.filter((c) => c.url === '/api/sessions?include=owners' && !c.savedHeader).length;
const simulateServerRestart = () => {
  S.instance = 'srv-2';
  S.liteRev = 0;
  S.fullRev = 0;
  for (const m of [S.liteSeen, S.fullSeen, S.liteDel, S.fullDel]) m.clear();
  for (const [id, v] of S.items) S.items.set(id, { ...v, state: 'saved', server_instance: 'srv-2' });
};

describe('Cold-start partial roster invariants and recovery', () => {
  test('server restart keeps the ordinary conversation on screen when older than the 12 recent saved', async () => {
    seedParked();
    S.put({ id: 'open', title: 'On screen', state: 'idle', updated: isoHoursAgo(30) });
    await SA.loadSessions();
    openSession('open');
    await tick();
    simulateServerRestart();
    await SA.loadSessions();
    await tick(60);
    expect(store.get().sessions.open?.title).toBe('On screen');
    expect(store.get().activeSession).toBe('open');
  });

  test('server restart keeps an owner child conversation on screen even when it is the newest session', async () => {
    seedParked();
    S.put({ id: 'own', kind: 'owner', state: 'idle', title: 'Owner' });
    S.put({ id: 'child', title: 'Child', state: 'idle', origin: 'owner', owner_id: 'o1', updated: isoHoursAgo(0) });
    await SA.loadSessions();
    openSession('child');
    await tick();
    simulateServerRestart();
    await SA.loadSessions();
    await tick(60);
    expect(store.get().sessions.child?.title).toBe('Child');
    expect(store.get().activeSession).toBe('child');
  });

  test('server restart keeps every pane of the desktop grid intact', async () => {
    seedParked();
    S.put({ id: 'open-a', title: 'Pane A', state: 'idle', updated: isoHoursAgo(30) });
    S.put({ id: 'open-b', title: 'Pane B', state: 'idle', origin: 'owner', owner_id: 'o1', updated: isoHoursAgo(0) });
    const tileA = createTile('open-a');
    const tileB = createTile('open-b');
    setState({ isMobile: false, tileTree: createSplit('horizontal', [tileA, tileB]), focusedTile: tileA.id });
    await SA.loadSessions();
    await tick();
    simulateServerRestart();
    await SA.loadSessions();
    await tick(60);
    const serialized = JSON.stringify(store.get().tileTree);
    expect(serialized).toContain('"open-a"');
    expect(serialized).toContain('"open-b"');
    expect(store.get().sessions['open-a']?.title).toBe('Pane A');
    expect(store.get().sessions['open-b']?.title).toBe('Pane B');
    setState({ isMobile: true });
  });

  test('server restart removes a visible conversation only after ?ids= confirms it was deleted', async () => {
    seedParked();
    S.put({ id: 'gone-on-restart', title: 'Deleted while down', state: 'idle', updated: isoHoursAgo(30) });
    await SA.loadSessions();
    openSession('gone-on-restart');
    await tick();
    simulateServerRestart();
    S.items.delete('gone-on-restart');
    await SA.loadSessions();
    await tick(40);
    expect(store.get().sessions['gone-on-restart']).toBeUndefined();
    expect(store.get().activeSession).toBeNull();
  });

  test('a same-instance full lite snapshot after delta-tracker eviction preserves by-id resolved saved sessions', async () => {
    seedParked();
    await SA.loadSessions();
    await SA.ensureSession('sv-39');
    expect(store.get().sessions['sv-39']?.title).toBe('Saved 39');

    S.put({ id: 'sv-0', title: 'Saved 0 updated' });
    await SA.loadSessions();
    // Server evicts its lite delta tracker on the same srv-1 instance (seq resets to 1 < client since 2):
    S.liteRev = 0;
    S.liteSeen.clear();
    S.liteDel.clear();
    await SA.loadSessions();
    expect(store.get().sessions['sv-39']?.title).toBe('Saved 39');
  });

  test('server restart clears missingSessions tombstones from the previous server instance', async () => {
    seedParked(15);
    await SA.loadSessions();
    expect(await SA.ensureSession('born-after-restart')).toBeNull();
    expect(store.get().missingSessions['born-after-restart']).toBe(true);

    simulateServerRestart();
    S.put({ id: 'born-after-restart', title: 'Restored on disk', state: 'saved', updated: isoHoursAgo(35) });
    await SA.loadSessions();
    expect(store.get().missingSessions['born-after-restart']).toBeUndefined();
    const resolved = await SA.ensureSession('born-after-restart');
    expect(resolved?.title).toBe('Restored on disk');
  });

  test('command palette retries a failed archive load when reopened', async () => {
    seedParked();
    await SA.loadSessions();
    S.failFullOnce = true;
    const mountPalette = (o) => render(<CommandPalette open={o} onClose={() => {}} context="mobile" />, root);
    mountPalette(true);
    await tick(60);
    expect(store.get().savedSessionsError).toBeTruthy();
    mountPalette(false);
    await tick(50);
    const before = countFullRosterCalls();
    await SA.loadSessions();
    expect(countFullRosterCalls()).toBe(before);
    mountPalette(true);
    await tick(100);
    expect(countFullRosterCalls()).toBeGreaterThan(before);
    expect(store.get().savedSessionsLoaded).toBe(true);
  });

  test('owner Overview retries a failed archive load when visited again', async () => {
    seedParked();
    S.put({ id: 'c1', state: 'saved', origin: 'owner', owner_id: 'o1', title: 'Child' });
    await SA.loadSessions();
    S.failFullOnce = true;
    const own = { id: 'o1', name: 'O', session_id: 'own', children: [], savedChildrenCount: 1 };
    render(<OwnerOverview owner={own} onOpenChild={() => {}} />, root);
    await tick(60);
    render(null, root);
    await tick();
    render(<OwnerOverview owner={own} onOpenChild={() => {}} />, root);
    await tick(80);
    expect(store.get().savedSessionsLoaded).toBe(true);
  });

  test('Tasks and Scheduled never call an unloaded session "Deleted session" while resolving or after a failed archive fetch', async () => {
    seedParked();
    await SA.loadSessions();
    expect(store.get().sessions['sv-39']).toBeUndefined();
    let release;
    S.fullGate = new Promise((r) => { release = r; });
    const p = SA.ensureSavedSessions();
    expect(sessionName(store.get().sessions, 'sv-39')).not.toBe('Deleted session');
    expect(targetName({ kind: 'session', id: 'sv-39' }, store.get().sessions, [])).not.toBe('Deleted session');
    release();
    await p;
    expect(sessionName(store.get().sessions, 'sv-39')).toBe('Saved 39');
    expect(sessionName(store.get().sessions, 'truly-deleted')).toBe('Deleted session');
  });

  test('Tasks opened via ?view=tasks before the initial roster arrives waits for savedCounts and loads the archive', async () => {
    seedParked();
    setState({ view: 'tasks', sessionsLoaded: false });
    render(<TasksScreen />, root);
    await tick(40);
    await SA.loadSessions();
    setState({ sessionsLoaded: true });
    await tick(80);
    expect(store.get().savedSessionsLoaded).toBe(true);
  });

  test('MobileTasksView and TasksScreen recover on the next roster poll after an archive load failure', async () => {
    seedParked();
    await SA.loadSessions();
    S.failFullOnce = true;
    render(<TasksScreen />, root);
    await tick(80);
    expect(store.get().savedSessionsError).toBeTruthy();
    for (let i = 0; i < 4; i++) {
      await SA.loadSessions();
      await tick(20);
    }
    expect(store.get().sessions['sv-39']?.title).toBe('Saved 39');

    // Verify MobileTasksView loads the archive through the same hook too:
    render(null, root);
    SA.__resetSessionsForTests();
    setState({ sessions: {} });
    await SA.loadSessions();
    expect(store.get().savedSessionsLoaded).toBe(false);
    render(<MobileTasksView onBack={() => {}} />, root);
    await tick(80);
    expect(store.get().savedSessionsLoaded).toBe(true);
  });

  test('EventHooks target picker loads the deferred saved archive and updates folder choices', async () => {
    seedParked(15);
    S.put({ id: 'sv-hook-proj', title: 'Hook project session', state: 'saved', cwd: '/proj/hooks-only', updated: isoHoursAgo(90) });
    await SA.loadSessions();
    expect(store.get().sessions['sv-hook-proj']).toBeUndefined();

    render(<EventHooks at={{ page: 'target', target: { kind: 'project', path: '' } }} />, root);
    await tick(80);
    expect(store.get().savedSessionsLoaded).toBe(true);
    const folderTab = root.all((n) => n.localName === 'button' && n.textContent === 'Folder')[0];
    folderTab.dispatch('click');
    await tick(20);
    expect(root.textContent).toContain('hooks-only');
  });

  test('a late ?ids= response does not overwrite newer state from an intervening roster poll', async () => {
    seedParked();
    await SA.loadSessions();
    let release;
    const stale = { ...S.items.get('sv-39') };
    const real = S.fetch;
    globalThis.fetch = async (u, o) => {
      if (String(u).includes('ids=')) {
        await new Promise((r) => { release = r; });
        return Response.json([stale]);
      }
      return real(u, o);
    };
    const p = SA.ensureSession('sv-39');
    await tick();
    S.put({ id: 'sv-39', state: 'running', title: 'Renamed' });
    await SA.loadSessions();
    expect(store.get().sessions['sv-39'].state).toBe('running');
    release();
    await p;
    for (let i = 0; i < 4; i++) await SA.loadSessions();
    expect(store.get().sessions['sv-39'].title).toBe('Renamed');
    expect(store.get().sessions['sv-39'].state).toBe('running');
  });

  test('a late ?ids= response does not resurrect a session deleted on another device', async () => {
    seedParked();
    await SA.loadSessions();
    let release;
    const stale = { ...S.items.get('sv-39') };
    const real = S.fetch;
    globalThis.fetch = async (u, o) => {
      if (String(u).includes('ids=')) {
        await new Promise((r) => { release = r; });
        return Response.json([stale]);
      }
      return real(u, o);
    };
    const p = SA.ensureSession('sv-39');
    await tick();
    S.remove('sv-39');
    await SA.loadSessions();
    release();
    await p;
    for (let i = 0; i < 4; i++) await SA.loadSessions();
    expect(store.get().sessions['sv-39']).toBeUndefined();
  });

  test('a chip whose ?ids= lookup failed once recovers automatically on subsequent polls', async () => {
    seedParked();
    await SA.loadSessions();
    let fail = true;
    const real = S.fetch;
    globalThis.fetch = async (u, o) => {
      if (String(u).includes('ids=') && fail) {
        fail = false;
        throw new TypeError('network');
      }
      return real(u, o);
    };
    render(<SessionMention sessionId="sv-39" onOpen={() => {}} />, root);
    await tick(40);
    for (let i = 0; i < 3; i++) {
      await SA.loadSessions();
      await tick(20);
    }
    expect(root.textContent).toContain('Saved 39');
  });

  test('a saved session fetched by id refreshes metadata changed on another device', async () => {
    seedParked();
    S.put({ id: 'sv-39', owner_id: 'o1', owner_name: 'One' });
    await SA.loadSessions();
    await SA.ensureSession('sv-39');
    expect(store.get().sessions['sv-39']?.ownerId).toBe('o1');
    S.put({ id: 'sv-39', owner_id: '', detached_owner_id: 'o1' });
    for (let i = 0; i < 4; i++) await SA.loadSessions();
    expect(store.get().sessions['sv-39'].ownerId || '').toBe('');
  });

  test('full archive loaded before a server restart preserves every session and the active conversation', async () => {
    seedParked();
    S.put({ id: 'open', title: 'On screen', state: 'idle', updated: isoHoursAgo(30) });
    await SA.loadSessions();
    await SA.ensureSavedSessions();
    openSession('open');
    await tick();
    simulateServerRestart();
    await SA.loadSessions();
    await tick(60);
    expect(store.get().activeSession).toBe('open');
    expect(Object.keys(store.get().sessions).length).toBe(41);
  });

  test('Inbox does not mark an event routed to an unloaded saved session as non-existent, and openEventSession loads it', async () => {
    seedParked();
    await SA.loadSessions();
    const [card] = inboxCards(
      store.get().sessions,
      [{ id: 'e1', title: 'CI failed', state: 'routed', routed_to: 'sv-39', created: isoHoursAgo(1), source: 'ci' }],
      [],
    );
    expect(card.routedToAvailable).toBe(true);

    await openEventSession('sv-39');
    expect(store.get().sessions['sv-39']?.title).toBe('Saved 39');
    expect(S.resumed).toContain('sv-39');
    expect(store.get().activeSession).toBe('sv-39');
  });

  test('a late lite poll never overwrites the full saved archive', async () => {
    seedParked();
    await SA.loadSessions();
    let release;
    const real = S.fetch;
    let held = true;
    globalThis.fetch = async (u, o) => {
      const r = await real(u, o);
      if (held && o?.headers?.['X-Moa-Sessions-Saved']) {
        held = false;
        await new Promise((x) => { release = x; });
      }
      return r;
    };
    S.instance = 'srv-1';
    const poll = SA.loadSessions();
    await tick();
    await SA.ensureSavedSessions();
    release();
    await poll;
    await SA.loadSessions();
    expect(Object.keys(store.get().sessions).length).toBe(40);
  });

  test('ForYou NewsRow, ActivityLedger and HeartbeatRow resolve unloaded saved sessions by id', async () => {
    seedParked(20);
    await SA.loadSessions();
    expect(store.get().sessions['sv-17']).toBeUndefined();
    expect(store.get().sessions['sv-18']).toBeUndefined();
    expect(store.get().sessions['sv-19']).toBeUndefined();

    const ledgerRows = [{
      key: 'lg-1',
      icon: 'sessions',
      verb: 'Checked',
      arg: { text: 'sv-18', ref: { kind: 'session', id: 'sv-18' } },
      status: 'done',
    }];
    const hbFacts = [{ id: 'sv-19', title: 'sv-19', kind: 'waiting', age: '20m', lead: 'question' }];
    render(
      <div>
        <NewsRow n={{ id: 1, kind: 'done', session_id: 'sv-17', title: 'Shipped', body: 'ok', created_at: Date.now() }} open={false} phone onToggle={() => {}} onLeave={() => {}} />
        <ActivityLedger rows={ledgerRows} sessionId="host" />
        <HeartbeatRow facts={hbFacts} count={1} body="hb" onOpenSession={openSession} />
      </div>,
      root,
    );
    await tick(60);
    expect(store.get().sessions['sv-17']?.title).toBe('Saved 17');
    expect(store.get().sessions['sv-18']?.title).toBe('Saved 18');
    expect(store.get().sessions['sv-19']?.title).toBe('Saved 19');
    expect(root.textContent).toContain('Saved 17');
    expect(root.textContent).toContain('Saved 18');
    expect(root.textContent).toContain('Saved 19');
  });

  test('releaseStaleSaved clears an unloaded activeSession on cold bootstrap', async () => {
    seedParked(20);
    await SA.loadSessions();
    setState({ activeSession: 'sv-19' });
    releaseStaleSaved();
    expect(store.get().activeSession).toBeNull();
  });

  test('useBootstrap resolves a ?session= deep link to an unloaded saved session and holds secondary loads behind WS init', async () => {
    seedParked(25);
    S.put({ id: 'live-boot', title: 'Live landing', state: 'idle', updated: isoHoursAgo(0) });

    const prevLoc = globalThis.location;
    const prevHist = globalThis.history;
    const prevWS = globalThis.WebSocket;
    const prevMatchMedia = globalThis.window.matchMedia;
    const prevDocEl = globalThis.document.documentElement;

    const sockets = [];
    class FakeWS {
      constructor(url) {
        this.url = url;
        this.readyState = 0;
        this.binaryType = 'blob';
        sockets.push(this);
        queueMicrotask(() => {
          this.readyState = 1;
          this.onopen?.();
        });
      }
      send() {}
      close() {
        this.readyState = 3;
        this.onclose?.({});
      }
    }

    const replacedUrls = [];
    globalThis.location = { protocol: 'http:', host: 'localhost', pathname: '/', search: '?session=sv-22', href: 'http://localhost/?session=sv-22' };
    globalThis.history = { replaceState(_s, _t, url) { replacedUrls.push(url); globalThis.location.search = ''; } };
    globalThis.WebSocket = FakeWS;
    globalThis.window.matchMedia = () => ({ matches: true, addEventListener() {}, removeEventListener() {} });
    globalThis.document.documentElement = { dataset: {}, classList: { add() {}, remove() {}, toggle() {} } };

    try {
      const { useBootstrap } = await import('../app.jsx?cold-start-boot');
      function BootHost() {
        useBootstrap();
        return null;
      }

      // 1. Deep link ?session=sv-22 resolves sv-22 via ?ids=sv-22, opens it, and strips ?session=:
      render(<BootHost />, root);
      await tick(80);
      expect(store.get().sessions['sv-22']?.title).toBe('Saved 22');
      expect(store.get().activeSession).toBe('sv-22');
      expect(replacedUrls).toContain('/');
      render(null, root);
      await tick(30);

      // 2. Cold landing on live-boot holds secondary fetches (/api/for-you, /api/events, /api/models) behind WS init:
      SA.__resetSessionsForTests();
      __resetBootForTests();
      sockets.length = 0;
      S.log.length = 0;
      setState({
        sessions: {},
        sessionsLoaded: false,
        activeSession: null,
        view: null,
        isMobile: true,
        modelCatalog: { models: [], defaultModel: '', loaded: false, loading: false, error: null },
      });
      globalThis.location.search = '';

      render(<BootHost />, root);
      await tick(60);
      const sessionSocket = sockets.find((ws) => ws.url.includes('/api/sessions/live-boot/ws'));
      expect(sessionSocket).toBeTruthy();
      // While WS init has NOT arrived yet, secondary loads are held back:
      expect(S.log.some((c) => c.url.startsWith('/api/for-you'))).toBe(false);
      expect(S.log.some((c) => c.url.startsWith('/api/events'))).toBe(false);
      expect(S.log.some((c) => c.url.startsWith('/api/models'))).toBe(false);

      // Deliver WS init -> secondary bootstrap fetches fire right away:
      sessionSocket.onmessage?.({
        data: JSON.stringify({
          type: 'init',
          data: { state: 'idle', model: 'sonnet', messages: [], attention_namespace: 'ns-1', last_seq: 1 },
        }),
      });
      await tick(60);
      expect(S.log.some((c) => c.url.startsWith('/api/for-you'))).toBe(true);
      expect(S.log.some((c) => c.url.startsWith('/api/events'))).toBe(true);
      expect(S.log.some((c) => c.url.startsWith('/api/models'))).toBe(true);
    } finally {
      render(null, root);
      globalThis.location = prevLoc;
      globalThis.history = prevHist;
      globalThis.WebSocket = prevWS;
      globalThis.window.matchMedia = prevMatchMedia;
      globalThis.document.documentElement = prevDocEl;
    }
  });
});
