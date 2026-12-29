import { afterEach, beforeEach, describe, expect, mock, test } from 'bun:test';
import { h, render } from 'preact';
import { installMiniDom } from '../testing/mini-dom.js';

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

const { store, setState } = await import('./store.js');
const SA = await import('./session-actions.js');
const { syncConnections } = await import('./api.js');
const { openSession, __resetBootForTests } = await import('./tile-actions.js');
const { openSessionInPlace } = await import('./push-navigation.js');
const { isDormantOwner, ownerRows } = await import('./owners-model.js');
const { selectDesktopChrome, __resetDesktopChromeForTests } = await import('../layout/Sidebar/sessions.js');
const { selectMobileChrome, __resetMobileChromeForTests } = await import('../layout/mobile/MobileConversationScreen/chrome.js');
const { Sidebar } = await import('../layout/Sidebar/Sidebar.jsx?fpr');
const { SavedLevel } = await import('../layout/Sidebar/SidebarLevel.jsx?fpr');
const { OwnerOverview } = await import('../components/Owners/Owners.jsx?fpr');
const { CommandPalette } = await import('../components/CommandPalette/CommandPalette.jsx?fpr');
const { MentionedText } = await import('../components/UserWaypoint/MentionedText.jsx?fpr');
const { InboxView } = await import('../components/InboxView/InboxView.jsx?fpr');
const { inboxCards, inboxGroups } = await import('./events.js');
const { sessionName } = await import('./tasks-model.js');
const { targetName } = await import('./schedule-model.js');
const { selectSessionDirectory } = await import('./tasks.js');
const { SchedDetail } = await import('../components/Tasks/Scheduled.jsx?fpr');
const { MoveList } = await import('../components/Tasks/parts.jsx?fpr');
const { EventHooks } = await import('../components/EventHooks/EventHooks.jsx?fpr');
const { forYouForSession } = await import('./for-you-session.js');
const { projectKey } = await import('./util/format.js');

const realFetch = globalThis.fetch;
const tick = (ms = 25) => new Promise((r) => setTimeout(r, ms));
const iso = (h) => new Date(Date.parse('2026-12-28T12:00:00Z') - h * 3600e3).toISOString();

// In-memory mock server speaking the exact Go /api/sessions contract:
// ONE shared delta tracker (`<instance>:owners:<seq>`) for short list + `also`,
// full snapshots, and incremental deltas.
function createMockSessionsServer() {
  const srv = {
    instance: 'srv-1',
    rev: 0,
    seen: new Map(),
    del: new Map(),
    items: new Map(),
    forYouRefs: new Set(),
    log: [],
    legacyMode: false,
    failFullCount: 0,
    fullGate: null,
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
  };

  function allSorted() {
    return [...srv.items.values()].sort(
      (a, b) => Date.parse(b.updated) - Date.parse(a.updated) || a.id.localeCompare(b.id),
    );
  }

  function observe(sinceHeader) {
    const list = allSorted();
    if (srv.rev === 0) {
      srv.rev = 1;
      for (const item of list) srv.seen.set(item.id, { json: JSON.stringify(item), at: 1 });
    } else {
      const next = srv.rev + 1;
      let bumped = false;
      const present = new Set();
      for (const item of list) {
        present.add(item.id);
        const j = JSON.stringify(item);
        const prev = srv.seen.get(item.id);
        if (!prev || prev.json !== j) {
          bumped = true;
          srv.seen.set(item.id, { json: j, at: next });
          srv.del.delete(item.id);
        }
      }
      for (const id of [...srv.seen.keys()]) {
        if (!present.has(id)) {
          bumped = true;
          srv.seen.delete(id);
          srv.del.set(id, next);
        }
      }
      if (bumped) srv.rev = next;
    }
    const prefix = `${srv.instance}:owners:`;
    const rev = `${prefix}${srv.rev}`;
    const sinceSeq = sinceHeader?.startsWith(prefix) ? Number(sinceHeader.slice(prefix.length)) : 0;
    if (!sinceSeq || sinceSeq > srv.rev) {
      return { list, isDelta: false, rev, upserted: [], deleted: [] };
    }
    const upserted = sinceSeq < srv.rev
      ? list.filter((it) => (srv.seen.get(it.id)?.at || 0) > sinceSeq)
      : [];
    const deleted = sinceSeq < srv.rev
      ? [...srv.del.entries()].filter(([, at]) => at > sinceSeq).map(([id]) => id).sort()
      : [];
    return { list, isDelta: true, rev, upserted, deleted };
  }

  function filterLite(all, alsoIds) {
    const extra = new Set(alsoIds);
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
      const ordinary = info.kind !== 'owner' && !(info.origin === 'owner' && info.owner_id);
      const waits = (info.open_question_ids?.length || 0) > 0 || (info.pending_secret_ids?.length || 0) > 0;
      if (ordinary) {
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
        || srv.forYouRefs.has(info.id)
        || extra.has(info.id);
      if (!keep && ordinary && recent < 12) {
        recent += 1;
        keep = true;
      } else if (keep && ordinary && !waits) {
        recent += 1;
      }
      if (keep) included.push(info);
    }
    return { included, counts };
  }

  srv.fetch = async (url, opts = {}) => {
    const u = String(url);
    const method = opts?.method || 'GET';
    const headers = opts?.headers || {};
    srv.log.push({
      method,
      url: u,
      sinceHeader: headers['X-Moa-Sessions-Since'] || '',
    });

    if (method === 'POST' && u === '/api/sessions') {
      const body = JSON.parse(opts.body || '{}');
      const id = `new-${srv.items.size + 1}`;
      srv.put({ id, title: body.title || id, cwd: body.cwd || '/proj/alpha', state: 'idle', updated: iso(0) });
      return Response.json(srv.items.get(id), { status: 201 });
    }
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
      const wantsLite = !srv.legacyMode && parsed.searchParams.get('saved') === 'counts';
      if (!wantsLite) {
        const since = headers['X-Moa-Sessions-Since'] || '';
        const isFullAttempt = !since || !since.startsWith(`${srv.instance}:owners:`);
        if (isFullAttempt && srv.failFullCount > 0) {
          const left = srv.failFullCount--;
          if (left % 2 === 1) throw new TypeError('Failed to fetch');
          return new Response('server overloaded', { status: 503 });
        }
        const obs = observe(since);
        if (!obs.isDelta && srv.fullGate) await srv.fullGate;
        const h = new Headers({ 'X-Moa-Sessions-Rev': obs.rev });
        if (obs.isDelta) {
          return new Response(JSON.stringify({
            delta: true, revision: obs.rev, upserted: obs.upserted, deleted: obs.deleted,
          }), { headers: h });
        }
        return new Response(JSON.stringify(obs.list), { headers: h });
      }
      const obs = observe('');
      const also = (parsed.searchParams.get('also') || '').split(',').filter(Boolean);
      const { included, counts } = filterLite(obs.list, also);
      return new Response(JSON.stringify({
        sessions: included, revision: obs.rev, saved_counts: counts,
      }), { headers: new Headers({ 'X-Moa-Sessions-Rev': obs.rev }) });
    }
    if (u === '/api/capabilities') return Response.json({ workspaceRoot: '/proj/alpha', homeDir: '/home/ana', defaultModel: 'sonnet' });
    if (u === '/api/models') return Response.json([]);
    if (u === '/api/owners') return Response.json(store.get().owners?.list || []);
    if (u === '/api/for-you') return Response.json({ items: [], news: [] });
    if (u === '/api/events') return Response.json([]);
    if (u === '/api/providers') return Response.json({ providers: [] });
    if (u.startsWith('/api/usage')) return Response.json({});
    if (u.startsWith('/api/tasks')) return Response.json({ tasks: [], counts: {}, revision: 1 });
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
  globalThis.document.documentElement = globalThis.document.createElement('html');
  globalThis.document.documentElement.classList.toggle = (c, on) => {
    if (on) globalThis.document.documentElement.classList.add(c);
    else globalThis.document.documentElement.classList.remove(c);
  };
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
  if (!Object.getOwnPropertyDescriptor(Proto, 'dataset')) {
    Object.defineProperty(Proto, 'dataset', {
      get() { return (this._dataset ??= {}); },
      set(val) { this._dataset = val; },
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
  __resetMobileChromeForTests();
  SA.__resetSessionsForTests();
  setState({
    sessions: {},
    sessionsLoaded: true,
    sessionsIncomplete: false,
    savedCounts: null,
    activeSession: null,
    isMobile: true,
    view: null,
    inboxOpen: false,
    unsent: [],
    link: null,
    modelCatalog: { status: 'idle', entries: null },
    drawerCollapsed: {},
    owners: { list: [], loaded: true, error: null, retrying: false },
  });
});

afterEach(() => {
  render(null, root);
  syncConnections([]);
  globalThis.fetch = realFetch;
  for (const [k, v] of Object.entries(savedGlobals)) {
    if (v === undefined) delete globalThis[k];
    else globalThis[k] = v;
  }
  uninstallDom();
});

const seed = (n = 40) => {
  for (let i = 0; i < n; i++) {
    S.put({
      id: `sv-${i}`,
      title: `Saved ${i}`,
      cwd: i % 2 === 0 ? '/proj/alpha' : '/proj/beta',
      state: 'saved',
      updated: iso(i + 1),
    });
  }
};
const restart = (nextInst = 'srv-2') => {
  S.instance = nextInst;
  S.rev = 0;
  S.seen.clear();
  S.del.clear();
  for (const [id, v] of S.items) S.items.set(id, { ...v, state: 'saved', server_instance: nextInst });
};

describe('first-paint roster v2', () => {
  test('FULL_ROSTER_TIMEOUT_MS is 300s so 285 KB finishes over 2.5 KB/s links', () => {
    expect(SA.FULL_ROSTER_TIMEOUT_MS).toBe(300000);
  });

  test('gap-fill rule: full list adds only missing non-deleted IDs, never overwrites newer rows or lastRosterRevision', async () => {
    seed(40);
    S.put({ id: 'live-1', title: 'Initial live', state: 'idle', updated: iso(0) });
    await SA.loadSessions({ lite: true });
    expect(store.get().sessionsIncomplete).toBe(true);
    expect(store.get().sessions['sv-35']).toBeUndefined();

    // Hold the full list snapshot captured at S (rev 1) in flight.
    let releaseFull;
    S.fullGate = new Promise((r) => { releaseFull = r; });
    const fullPromise = SA.loadFullSessions();
    await tick(10);

    // While full is downloading:
    // 1. A known session ('live-1') and an unknown saved session ('sv-30') change on the server.
    // 2. Another old saved session ('sv-35') is deleted on the server.
    S.put({ id: 'live-1', title: 'Renamed live', state: 'running', updated: iso(0) });
    S.put({ id: 'sv-30', title: 'Woken 30', state: 'running', updated: iso(0) });
    S.remove('sv-35');

    // A slow-network poll runs a 1 KB delta while full is still downloading!
    await SA.loadSessions();
    expect(store.get().sessions['live-1'].title).toBe('Renamed live');
    expect(store.get().sessions['sv-30'].title).toBe('Woken 30');
    expect(store.get().sessionsIncomplete).toBe(true);

    // Now the older full snapshot (from rev 1!) finishes downloading.
    releaseFull();
    await fullPromise;

    expect(store.get().sessionsIncomplete).toBe(false);
    expect(store.get().savedCounts).toBeNull();
    // Newer rows untouched:
    expect(store.get().sessions['live-1'].title).toBe('Renamed live');
    expect(store.get().sessions['live-1'].state).toBe('running');
    expect(store.get().sessions['sv-30'].title).toBe('Woken 30');
    // Deleted row NOT resurrected:
    expect(store.get().sessions['sv-35']).toBeUndefined();
    // Missing saved rows filled in:
    expect(store.get().sessions['sv-39']?.title).toBe('Saved 39');

    // Subsequent poll still sends X-Moa-Sessions-Since at the newer delta revision (empty delta, no full refetch).
    const beforeLen = S.log.length;
    await SA.loadSessions();
    const lastReq = S.log[S.log.length - 1];
    expect(S.log.length).toBe(beforeLen + 1);
    expect(lastReq.sinceHeader).toBe('srv-1:owners:2');
  });

  test('gap-fill rule when full list is newer than client rev (F > R): known rows wait for next delta', async () => {
    seed(30);
    S.put({ id: 'live-1', title: 'At S', state: 'idle', updated: iso(0) });
    await SA.loadSessions({ lite: true });

    // Server changes both a known row ('live-1') and an old saved row ('sv-25') BEFORE full is requested.
    S.put({ id: 'live-1', title: 'Changed at F', state: 'running', updated: iso(0) });
    S.remove('live-del');

    await SA.loadFullSessions();
    expect(store.get().sessionsIncomplete).toBe(false);
    // Known row was not overwritten by full; next delta poll brings the difference from S!
    expect(store.get().sessions['live-1'].title).toBe('At S');
    await SA.loadSessions();
    expect(store.get().sessions['live-1'].title).toBe('Changed at F');
  });

  test('create, delete, and close while full list is downloading', async () => {
    seed(30);
    S.put({ id: 'to-close', title: 'To close', state: 'idle', updated: iso(0) });
    S.put({ id: 'to-delete', title: 'To delete', state: 'idle', updated: iso(0) });
    setState({
      isMobile: false,
      unsent: [{ id: 'm1', steerId: 'st1', sessionId: 'to-delete', text: 'draft', at: Date.now(), attachments: [], draft: { text: 'draft' } }],
    });
    await SA.loadSessions({ lite: true });

    let releaseFull;
    S.fullGate = new Promise((r) => { releaseFull = r; });
    const fullPromise = SA.loadFullSessions();
    await tick(10);

    // Create, delete, and close locally while full snapshot (captured before all three!) is downloading:
    const created = await SA.createSession({ title: 'Brand new', cwd: '/proj/alpha' });
    await SA.deleteSession('to-delete');
    await SA.closeSession('to-close');

    expect(store.get().unsent).toHaveLength(0); // forgetUnsentOf ran on deleteSession

    releaseFull();
    await fullPromise;

    expect(store.get().sessionsIncomplete).toBe(false);
    expect(store.get().sessions[created.id]?.title).toBe('Brand new');
    expect(JSON.stringify(store.get().tileTree)).toContain(created.id);
    expect(store.get().sessions['to-delete']).toBeUndefined();
    expect(store.get().sessions['to-close']?.state).toBe('saved');
    expect(store.get().sessions['sv-29']?.title).toBe('Saved 29');
  });

  test('full list fails twice (503 + network) and arrives on 3rd attempt; one download at a time; deltas keep sidebar alive', async () => {
    seed(35);
    S.put({ id: 'bg', title: 'Background worker', state: 'running', updated: iso(0) });
    await SA.loadSessions({ lite: true });
    expect(store.get().savedCounts?.total).toBe(35);

    S.failFullCount = 2;
    // Attempt 1 fails (503):
    const ok1 = await SA.loadFullSessions();
    expect(ok1).toBe(false);
    expect(store.get().sessionsIncomplete).toBe(true);
    expect(store.get().savedCounts?.total).toBe(35);

    // Background session finishes with an error while full list is failing;
    // next poll retries full (Attempt 2 -> network failure) AND still applies the 1 KB delta!
    S.put({ id: 'bg', title: 'Background worker', state: 'error', error: 'quota', updated: iso(0) });
    await SA.loadSessions();
    expect(store.get().sessions.bg.state).toBe('error');
    expect(store.get().sessionsIncomplete).toBe(true);

    // Overlap check: concurrent loadFullSessions + loadSessions share ONE full request!
    let releaseFull;
    S.fullGate = new Promise((r) => { releaseFull = r; });
    const beforeFulls = S.log.filter((c) => c.url === '/api/sessions?include=owners' && !c.sinceHeader).length;
    const p1 = SA.loadFullSessions();
    const p2 = SA.loadFullSessions();
    const p3 = SA.loadSessions();
    await tick(10);
    const afterFulls = S.log.filter((c) => c.url === '/api/sessions?include=owners' && !c.sinceHeader).length;
    expect(afterFulls - beforeFulls).toBe(1);

    releaseFull();
    await Promise.all([p1, p2, p3]);
    expect(store.get().sessionsIncomplete).toBe(false);
    expect(store.get().savedCounts).toBeNull();
    expect(store.get().sessions['sv-34']?.title).toBe('Saved 34');
  });

  test('R1 / R1b / R1c / R10 / R14 server restart: before full arrives, while full downloads, and after full arrives', async () => {
    // 1. Restart WHILE full from srv-1 is downloading, noticed by poll on srv-2:
    seed(30);
    S.put({ id: 'open', title: 'On screen', state: 'idle', updated: iso(25) });
    S.put({ id: 'child', title: 'Owner child', state: 'idle', origin: 'owner', owner_id: 'o1', updated: iso(0) });
    setState({ isMobile: false });
    await SA.loadSessions({ lite: true });
    openSession('open');
    await tick(10);

    let releaseOldFull;
    S.fullGate = new Promise((r) => { releaseOldFull = r; });
    const oldFull = SA.loadFullSessions();
    await tick(10);

    // Server restarts into srv-2 (and 'srv1-only' vanished before srv-2 booted):
    S.fullGate = null;
    restart('srv-2');
    S.put({ id: 'srv2-fresh', title: 'Born on srv-2', state: 'saved', updated: iso(20) });

    // Poll with srv-1 revision hits srv-2 -> gets full array from srv-2, marks complete!
    await SA.loadSessions();
    expect(store.get().sessionsIncomplete).toBe(false);
    expect(store.get().sessions['srv2-fresh']?.title).toBe('Born on srv-2');
    expect(store.get().sessions.open?.title).toBe('On screen');
    expect(JSON.stringify(store.get().tileTree)).toContain('"open"');

    // Now the stale srv-1 full response finally finishes: must be discarded!
    S.items.set('ghost-srv1', { id: 'ghost-srv1' }); // even if old full had extra items, old full already built obs.list
    releaseOldFull();
    await oldFull;
    expect(store.get().sessions['srv2-fresh']?.title).toBe('Born on srv-2');
    expect(store.get().sessions.open?.serverInstance).toBe('srv-2');

    // With #9074 on main, 'open' (on screen across restart) was automatically reopened on srv-2,
    // while 'child' (off screen across restart) settled to 'saved':
    await tick(20);
    expect(S.items.get('open').state).toBe('idle');
    expect(store.get().sessions.open.state).toBe('idle');
    expect(store.get().sessions.child.state).toBe('saved');

    // 2. R14: if reopening 'open' after a restart fails (e.g. 500) and the user moves on,
    // 'open' does not stay falsely 'idle' in the sidebar:
    const realFetchSrv = S.fetch;
    globalThis.fetch = async (u, o) => (String(u).endsWith('/open/resume') ? new Response('boom', { status: 500 }) : realFetchSrv(u, o));
    restart('srv-2b');
    S.put({ id: 'child', state: 'idle' });
    await SA.loadSessions();
    await tick(20);
    globalThis.fetch = realFetchSrv;
    openSession('child');
    await tick(10);
    await SA.loadSessions();
    expect(S.items.get('open').state).toBe('saved');
    expect(store.get().sessions.open.state).toBe('saved');

    // 3. Restart AFTER full is loaded (R10), on mobile with owner child on screen (R1b):
    setState({ isMobile: true });
    openSession('child');
    await tick(10);
    restart('srv-3');
    await SA.loadSessions();
    expect(store.get().activeSession).toBe('child');
    expect(store.get().sessions.child?.title).toBe('Owner child');
    // Never goes back to short list on restart:
    const sessionGets = S.log.filter((c) => c.method === 'GET' && c.url.startsWith('/api/sessions'));
    expect(sessionGets[sessionGets.length - 1].url).toBe('/api/sessions?include=owners');
  });

  test('server restart where loadFullSessions itself hits srv-2 before any poll', async () => {
    seed(25);
    await SA.loadSessions({ lite: true });
    expect(store.get().sessionsIncomplete).toBe(true);
    restart('srv-2');
    await SA.loadFullSessions();
    expect(store.get().sessionsIncomplete).toBe(false);
    expect(store.get().sessions['sv-24']?.serverInstance).toBe('srv-2');
  });

  test('old server returning array to cold-start short request marks complete and requests no second full list', async () => {
    seed(25);
    S.legacyMode = true;
    await SA.loadSessions({ lite: true });
    expect(store.get().sessionsIncomplete).toBe(false);
    expect(Object.keys(store.get().sessions)).toHaveLength(25);
    const countBefore = S.log.length;
    await SA.loadFullSessions();
    expect(S.log.length).toBe(countBefore);
  });

  test('poll without valid revision returning full array marks complete and ends wait', async () => {
    seed(25);
    await SA.loadSessions({ lite: true });
    expect(store.get().sessionsIncomplete).toBe(true);
    // Simulate server evicting tombstones / unrecognized revision by forcing full array on next poll:
    const real = S.fetch;
    globalThis.fetch = async (u, o) => real(u, { ...o, headers: { ...(o?.headers || {}), 'X-Moa-Sessions-Since': 'bogus:owners:999' } });
    await SA.loadSessions({ backgroundFull: true });
    globalThis.fetch = real;
    expect(store.get().sessionsIncomplete).toBe(false);
    expect(Object.keys(store.get().sessions)).toHaveLength(25);
  });

  test('also after cold start (push-navigation tap before full arrives): only gap-fills and never advances revision past deletes', async () => {
    seed(40);
    S.put({ id: 'live-1', title: 'Original', state: 'idle', updated: iso(0) });
    await SA.loadSessions({ lite: true });
    expect(store.get().sessions['sv-38']).toBeUndefined();

    // Server deletes 'sv-0' (which WAS in the short list!) and renames 'live-1' at rev 2:
    S.remove('sv-0');
    S.put({ id: 'live-1', title: 'Server newer', state: 'running', updated: iso(0) });

    // Local WS updates live-1 streaming text / state, and a push notification taps 'sv-38' before any delta poll:
    const opened = await openSessionInPlace('sv-38');
    expect(opened).toBe(true);
    expect(store.get().activeSession).toBe('sv-38');
    expect(store.get().sessions['sv-38']?.title).toBe('Saved 38');
    expect(store.get().sessionsIncomplete).toBe(true);
    // Known row 'live-1' was NOT overwritten by `also`, and revision stayed at rev 1!
    expect(store.get().sessions['live-1'].title).toBe('Original');

    // Now the next delta poll runs from rev 1: it MUST still receive 'sv-0' in `deleted` and 'live-1' in `upserted`!
    await SA.loadSessions({ backgroundFull: true });
    expect(store.get().sessions['sv-0']).toBeUndefined();
    expect(store.get().sessions['live-1'].title).toBe('Server newer');
  });

  test('#356 protections: cold-start ?session= link to saved session sets setAsleep (no offline warning), and unsent messages of unincluded saved sessions survive', async () => {
    seed(40);
    const unsentEntry = {
      id: 'msg-u1', steerId: 'st-u1', sessionId: 'sv-39', text: 'do not lose me',
      at: Date.now(), attachments: [], draft: { text: 'do not lose me' }, state: 'failed', saved: true,
    };
    setState({ unsent: [unsentEntry] });

    // Cold start with includeIds=['sv-36'] (as useBootstrap passes for ?session=sv-36):
    await SA.loadSessions({ lite: true, includeIds: ['sv-36'] });
    expect(store.get().sessions['sv-36']?.state).toBe('saved');
    // Unsent message of sv-39 (absent from short list!) is untouched:
    expect(store.get().unsent.map((u) => u.id)).toEqual(['msg-u1']);
    // link is null (no false offline state):
    expect(store.get().link).toBeNull();

    // Even after full list arrives, sv-39's unsent message is still intact:
    await SA.loadFullSessions();
    expect(store.get().unsent.map((u) => u.id)).toEqual(['msg-u1']);
  });

  test('no sidebar or owner dormancy jumps when full list arrives', async () => {
    seed(40);
    // Owner whose own session is 10d old (> 7d dormancy), with a saved child 2d old (< 7d -> NOT dormant!):
    const ownersList = [
      { id: 'o-recent-child', name: 'Alpha', root: '/proj/alpha', session_id: 'own-a', session_state: 'idle' },
      { id: 'o-truly-dormant', name: 'Beta', root: '/proj/beta', session_id: 'own-b', session_state: 'idle' },
    ];
    S.put({ id: 'own-a', kind: 'owner', state: 'idle', cwd: '/proj/alpha', updated: iso(240) });
    S.put({ id: 'own-b', kind: 'owner', state: 'idle', cwd: '/proj/beta', updated: iso(240) });
    S.put({ id: 'kid-a', title: 'Child A', state: 'saved', origin: 'owner', owner_id: 'o-recent-child', cwd: '/proj/alpha', updated: iso(48) });
    S.put({ id: 'kid-b', title: 'Child B', state: 'saved', origin: 'owner', owner_id: 'o-truly-dormant', cwd: '/proj/beta', updated: iso(300) });
    S.put({ id: 'live-a', title: 'Live A', state: 'idle', cwd: '/proj/alpha', updated: iso(0) });

    setState({
      owners: { list: ownersList, loaded: true, error: null, retrying: false },
      drawerCollapsed: { '/proj/gamma': true, '/proj/beta': true },
    });
    // '/proj/gamma' has only an old saved session outside the 12 recents:
    S.put({ id: 'sv-gamma', title: 'Old gamma', state: 'saved', cwd: '/proj/gamma', updated: iso(500) });

    await SA.loadSessions({ lite: true });

    // Persisted collapsed folder '/proj/gamma' survived short-list prune!
    expect(store.get().drawerCollapsed['/proj/gamma']).toBe(true);

    const snap = () => {
      const st = store.get();
      const d = selectDesktopChrome({ ...st, isMobile: false });
      const m = selectMobileChrome({ ...st, isMobile: true }, true);
      const savedTotal = st.sessionsIncomplete ? st.savedCounts.total : d.saved.length;
      const byProj = st.sessionsIncomplete
        ? st.savedCounts.by_project
        : d.saved.reduce((acc, x) => ({ ...acc, [projectKey(x.cwd)]: (acc[projectKey(x.cwd)] || 0) + 1 }), {});
      return {
        savedTotal,
        byProj,
        mobileSavedCount: m.savedCount,
        recentSaved: m.recentSaved.map((r) => r.id),
        dormancy: d.owners.map((o) => [o.id, isDormantOwner(o)]),
      };
    };

    const beforeFull = snap();
    expect(beforeFull.dormancy).toEqual([
      ['o-recent-child', false],
      ['o-truly-dormant', true],
    ]);

    await SA.loadFullSessions();
    const afterFull = snap();
    expect(afterFull).toEqual(beforeFull);
  });

  test('UI guards before vs after full list arrives: Tasks, Inbox, MentionedText, Palette, SavedLevel, OwnerOverview, and R15 Owner For you', async () => {
    seed(40);
    const ownersList = [{ id: 'o1', name: 'Moa', root: '/proj/alpha', session_id: 'own', session_state: 'idle' }];
    S.put({ id: 'own', kind: 'owner', state: 'idle', title: 'Moa' });
    S.put({ id: 'kid', title: 'Old child', state: 'saved', origin: 'owner', owner_id: 'o1', updated: iso(200) });
    S.forYouRefs.add('kid'); // 7-day read news is included by server's forYouReferencedSessionIDs
    setState({ owners: { list: ownersList, loaded: true, error: null, retrying: false } });

    await SA.loadSessions({ lite: true });
    expect(store.get().sessionsIncomplete).toBe(true);
    expect(store.get().sessions['sv-39']).toBeUndefined();

    // --- BEFORE FULL LIST ARRIVES ---
    // 1. Tasks (R4): neither existing-but-unloaded ('sv-39') nor missing ('gone') is called "Deleted session"
    expect(sessionName(selectSessionDirectory(store.get()), 'sv-39')).toBe('Session');
    expect(targetName({ kind: 'session', id: 'sv-39' }, selectSessionDirectory(store.get()), ownersList)).toBe('Session');

    // SchedDetail does not mark unloaded target `.sch-gone`:
    render(
      <SchedDetail
        isNew
        init={{ draft: { title: 'Job', description: '', when: null, target: { kind: 'session', id: 'sv-39' } } }}
        sessions={selectSessionDirectory(store.get())}
        owners={ownersList}
        slice={store.get().tasks}
        tz="UTC"
      />,
      root,
    );
    await tick(10);
    expect(root.querySelector('.sch-gone')).toBeNull();
    render(null, root);

    // MoveList project row without loaded sessions says "Loading sessions…", never "No sessions",
    // and filter while incomplete says "Loading sessions…", never "Nothing matches."
    render(
      <MoveList
        sessions={selectSessionDirectory(store.get())}
        owners={[]}
        projects={[{ key: '/proj/unloaded', label: 'unloaded', cwd: '/proj/unloaded', cwds: ['/proj/unloaded'] }]}
        mode="move"
        onPick={() => {}}
      />,
      root,
    );
    await tick(10);
    expect(root.textContent).toContain('Loading sessions');
    expect(root.textContent).not.toContain('No sessions');
    const moveInput = root.all((n) => n.localName === 'input')[0];
    moveInput.value = 'Saved 39';
    moveInput.dispatch('input');
    await tick(10);
    expect(root.textContent).toContain('Loading sessions');
    expect(root.textContent).not.toContain('Nothing matches.');
    render(null, root);

    // 2. Inbox (R12): routed event to 'sv-39' does NOT say "no longer exists"
    const ev = [{ id: 'e1', title: 'CI failed', state: 'routed', routed_to: 'sv-39', created: iso(1), source: 'ci' }];
    const [cardBefore] = inboxCards(store.get().sessions, ev, ownersList);
    expect(cardBefore.routedToAvailable).toBe(true);
    render(<InboxView groups={inboxGroups([cardBefore])} loaded onOpenSession={() => {}} />, root);
    await tick(10);
    expect(root.textContent).not.toContain('no longer exists');
    render(null, root);

    // 3. MentionedText: @mention to 'sv-39' has no "deleted" tag
    render(<MentionedText text="See @Saved39" mentions={[{ type: 'session', id: 'sv-39', label: 'Saved39' }]} />, root);
    await tick(10);
    expect(root.textContent).not.toContain('deleted');
    expect(root.querySelector('.is-deleted')).toBeNull();
    render(null, root);

    // 4. CommandPalette: query for 'Saved 39' says "Loading saved sessions…", never "No results"
    render(<CommandPalette open onClose={() => {}} context="conversation" />, root);
    await tick(30);
    const palInput = globalThis.document.body.all((n) => n.localName === 'input')[0];
    palInput.value = 'Saved 39';
    palInput.dispatch('input');
    await tick(20);
    expect(globalThis.document.body.textContent).toContain('Loading saved sessions');
    expect(globalThis.document.body.textContent).not.toContain('No results');
    render(null, root);

    // CommandPalette create step: unmatched project query says "Loading saved sessions…", never "No matching projects"
    render(<CommandPalette open initialStep="create" onClose={() => {}} context="conversation" />, root);
    await tick(30);
    const createInput = globalThis.document.body.all((n) => n.localName === 'input')[0];
    createInput.value = 'unloaded-proj';
    createInput.dispatch('input');
    await tick(20);
    expect(globalThis.document.body.textContent).toContain('Loading saved sessions');
    expect(globalThis.document.body.textContent).not.toContain('No matching projects');
    render(null, root);

    // 5. SavedLevel: says "Loading saved sessions…", never "No saved sessions"
    render(
      <SavedLevel
        edge={{ dragging: false, screenRef: { current: null }, swipeBind: {}, back() {} }}
        phone
        sessions={[]}
        totalCount={40}
        loading
        renderRow={() => null}
        onOpen={() => {}}
      />,
      root,
    );
    await tick(10);
    expect(root.textContent).toContain('Loading saved sessions');
    expect(root.textContent).not.toContain('No saved sessions');
    render(null, root);

    // 6. OwnerOverview: says "Loading saved sessions…", never "No session has run in this project yet.",
    // and never claims a partial "All · 1" when saved children are unloaded.
    render(<OwnerOverview owner={{ id: 'o1', name: 'Moa', session_id: 'own', children: [], savedChildrenCount: 1 }} onOpenChild={() => {}} />, root);
    await tick(10);
    expect(root.textContent).toContain('Loading saved sessions');
    expect(root.textContent).not.toContain('No session has run in this project yet.');
    render(null, root);

    const runningChild = { id: 'c-run', title: 'Active task', state: 'running', running: true, saved: false };
    render(<OwnerOverview owner={{ id: 'o1', name: 'Moa', session_id: 'own', children: [runningChild], savedChildrenCount: 20 }} onOpenChild={() => {}} />, root);
    await tick(10);
    expect(root.textContent).toContain('All · 21');
    expect(root.textContent).not.toContain('All · 1');
    render(null, root);

    render(<OwnerOverview owner={{ id: 'o1', name: 'Moa', session_id: 'own', children: [runningChild] }} onOpenChild={() => {}} />, root);
    await tick(10);
    expect(root.textContent).not.toContain('All · 1');
    render(null, root);

    // 7. R15 Owner For you: read news of saved child 'kid' is present BEFORE full arrives!
    const fyStateBefore = {
      ...store.get(),
      forYou: { items: [], news: [{ id: 'n1', session_id: 'kid', title: 'Deployed', read_at: 1 }], loaded: true },
    };
    expect(forYouForSession(fyStateBefore, 'own', ownersList).news).toHaveLength(1);

    // --- AFTER FULL LIST ARRIVES ---
    await SA.loadFullSessions();
    expect(store.get().sessionsIncomplete).toBe(false);

    // 1. Tasks: 'sv-39' resolves to 'Saved 39'; genuinely missing 'gone-forever' says 'Deleted session'
    const dirAfter = selectSessionDirectory(store.get());
    expect(sessionName(dirAfter, 'sv-39')).toBe('Saved 39');
    expect(sessionName(dirAfter, 'gone-forever')).toBe('Deleted session');
    expect(targetName({ kind: 'session', id: 'sv-39' }, dirAfter, ownersList)).toBe('Saved 39');
    expect(targetName({ kind: 'session', id: 'gone-forever' }, dirAfter, ownersList)).toBe('Deleted session');

    // 2. Inbox: 'sv-39' shows 'Saved 39'; 'gone-forever' says unavailable
    const [cardExisting] = inboxCards(store.get().sessions, ev, ownersList);
    expect(cardExisting.routedToAvailable).toBe(true);
    expect(cardExisting.routedToTitle).toBe('Saved 39');
    const [cardDeleted] = inboxCards(store.get().sessions, [{ ...ev[0], routed_to: 'gone-forever' }], ownersList);
    expect(cardDeleted.routedToAvailable).toBe(false);

    // 3. MentionedText: 'sv-39' is openable; 'gone-forever' gets 'deleted' tag
    render(
      <MentionedText
        text="See @Saved39 and @Gone"
        mentions={[
          { type: 'session', id: 'sv-39', label: 'Saved39' },
          { type: 'session', id: 'gone-forever', label: 'Gone' },
        ]}
      />,
      root,
    );
    await tick(10);
    const pills = root.querySelectorAll('.md-mention');
    expect(pills[0].getAttribute('class')).not.toContain('is-deleted');
    expect(pills[0].dataset.open).toBe('sv-39');
    expect(pills[1].getAttribute('class')).toContain('is-deleted');
    expect(root.textContent).toContain('deleted');
    render(null, root);

    // 4. R15 Owner For you STILL lists read news of saved child 'kid' AFTER full arrives!
    const fyStateAfter = {
      ...store.get(),
      forYou: { items: [], news: [{ id: 'n1', session_id: 'kid', title: 'Deployed', read_at: 1 }], loaded: true },
    };
    expect(forYouForSession(fyStateAfter, 'own', ownersList).news).toHaveLength(1);

    // 5. CommandPalette after full arrives: finds 'Saved 39' AND says "No results" / "No matching projects" for unmatched queries!
    render(<CommandPalette open onClose={() => {}} context="conversation" />, root);
    await tick(30);
    const palInputAfter = globalThis.document.body.all((n) => n.localName === 'input')[0];
    palInputAfter.value = 'Saved 39';
    palInputAfter.dispatch('input');
    await tick(20);
    expect(globalThis.document.body.textContent).toContain('Saved 39');
    expect(globalThis.document.body.textContent).not.toContain('Loading saved sessions');
    palInputAfter.value = 'zzzz-nonexistent-query';
    palInputAfter.dispatch('input');
    await tick(350);
    expect(globalThis.document.body.textContent).toContain('No results');
    render(null, root);

    render(<CommandPalette open initialStep="create" onClose={() => {}} context="conversation" />, root);
    await tick(30);
    const createInputAfter = globalThis.document.body.all((n) => n.localName === 'input')[0];
    createInputAfter.value = 'unloaded-proj';
    createInputAfter.dispatch('input');
    await tick(20);
    expect(globalThis.document.body.textContent).toContain('No matching projects');
    render(null, root);

    render(
      <MoveList
        sessions={selectSessionDirectory(store.get())}
        owners={[]}
        projects={[{ key: '/proj/unloaded', label: 'unloaded', cwd: '/proj/unloaded', cwds: ['/proj/unloaded'] }]}
        mode="move"
        onPick={() => {}}
      />,
      root,
    );
    await tick(10);
    expect(root.textContent).toContain('No sessions');
    render(null, root);

    // 6. OwnerOverview after full arrives: genuinely empty owner says "No session has run in this project yet."
    render(<OwnerOverview owner={{ id: 'o-empty', name: 'Empty', session_id: 'own', children: [] }} onOpenChild={() => {}} />, root);
    await tick(10);
    expect(root.textContent).toContain('No session has run in this project yet.');
    render(null, root);
  });

  test('useBootstrap: ?session= saved deep link via also, secondary loads wait behind WS init, and full list follows automatically', async () => {
    const { useBootstrap } = await import('../app.jsx?fpr-boot');
    function BootHarness() {
      useBootstrap();
      return null;
    }

    const sockets = [];
    class FakeWS {
      constructor(url) {
        this.url = String(url);
        this.readyState = 1;
        sockets.push(this);
      }
      send() {}
      close() { this.readyState = 3; this.onclose?.(); }
    }
    const prevLoc = globalThis.location;
    const prevHist = globalThis.history;
    const prevWS = globalThis.WebSocket;
    const prevMQ = globalThis.window.matchMedia;
    globalThis.WebSocket = FakeWS;
    globalThis.window.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
    globalThis.history = { replaceState(_s, _t, url) { globalThis.location.search = url.includes('?') ? '?' + url.split('?')[1] : ''; } };

    try {
      // 1. Live session + 30 saved sessions + persisted tile with a deleted ID ('deleted-pane'):
      seed(30);
      S.put({ id: 'live-main', title: 'Live main', state: 'running', updated: iso(0) });
      globalThis.location = { protocol: 'http:', host: 'moa.test', pathname: '/', search: '' };
      setState({
        isMobile: false,
        sessionsLoaded: false,
        tileTree: {
          type: 'split',
          direction: 'row',
          ratio: 0.5,
          children: [
            { type: 'tile', id: 1, sessionId: 'live-main' },
            { type: 'tile', id: 2, sessionId: 'deleted-pane' },
          ],
        },
        focusedTile: 1,
      });

      render(<BootHarness />, root);
      await tick(40);

      // Short list requested with `also=live-main,deleted-pane`; incoming-call feed is already open; NO bogus WS opened for `deleted-pane`!
      const firstBootSessions = S.log.find((c) => c.url.startsWith('/api/sessions'));
      expect(firstBootSessions.url).toContain('saved=counts');
      expect(firstBootSessions.url).toContain('deleted-pane');
      expect(sockets.map((w) => w.url)).toEqual([
        'ws://moa.test/api/voice/requests/ws',
        'ws://moa.test/api/sessions/live-main/ws?init_chunks=1&stream=2',
      ]);
      // Deleted pane was cleared as soon as the short roster answered, without waiting for full list:
      expect(JSON.stringify(store.get().tileTree)).not.toContain('deleted-pane');
      // Secondary loads and full list are still waiting behind live-main's WS init:
      expect(S.log.some((c) => c.url === '/api/models')).toBe(false);
      expect(S.log.some((c) => c.url === '/api/sessions?include=owners' && !c.sinceHeader)).toBe(false);
      expect(store.get().sessionsIncomplete).toBe(true);

      // Deliver WS init for live-main: secondary loads run now, and full list runs right after idle!
      const liveWS = sockets.find((w) => w.url.includes('/api/sessions/live-main/ws'));
      liveWS.onmessage({
        data: JSON.stringify({
          type: 'init',
          data: { messages: [], subagents: [], server_instance: 'srv-1', attention_namespace: 'srv-1:1' },
        }),
      });
      await tick(260);

      expect(S.log.some((c) => c.url === '/api/models')).toBe(true);
      expect(S.log.some((c) => c.url === '/api/for-you')).toBe(true);
      expect(store.get().sessionsIncomplete).toBe(false);
      expect(store.get().sessions['sv-29']?.title).toBe('Saved 29');
      expect(JSON.stringify(store.get().tileTree)).not.toContain('deleted-pane');

      render(null, root);
      syncConnections([]);
      sockets.length = 0;

      // 2. Cold start with `?session=sv-28` (saved session outside top 12): fetched in first request via `also` and auto-resumed!
      __resetBootForTests();
      SA.__resetSessionsForTests();
      S.log.length = 0;
      S.resumed.length = 0;
      globalThis.location = { protocol: 'http:', host: 'moa.test', pathname: '/', search: '?session=sv-28' };
      globalThis.window.matchMedia = () => ({ matches: true, addEventListener() {}, removeEventListener() {} });
      setState({ sessions: {}, sessionsLoaded: false, activeSession: null, isMobile: true });

      render(<BootHarness />, root);
      await tick(60);

      const firstSessionsCall = S.log.find((c) => c.url.startsWith('/api/sessions?'));
      expect(firstSessionsCall.url).toContain('saved=counts');
      expect(firstSessionsCall.url).toContain('also=sv-28');
      expect(store.get().activeSession).toBe('sv-28');
      expect(S.resumed).toContain('sv-28');
      expect(store.get().link).toBeNull();
    } finally {
      render(null, root);
      syncConnections([]);
      globalThis.location = prevLoc;
      globalThis.history = prevHist;
      globalThis.WebSocket = prevWS;
      globalThis.window.matchMedia = prevMQ;
    }
  });

  test('persisted desktop pane pointing to a deleted conversation lands on a live conversation in single and grid views', async () => {
    const { useBootstrap } = await import('../app.jsx?fpr-boot');
    function BootHarness() {
      useBootstrap();
      return null;
    }

    const sockets = [];
    class FakeWS {
      constructor(url) {
        this.url = String(url);
        this.readyState = 1;
        sockets.push(this);
      }
      send() {}
      close() { this.readyState = 3; this.onclose?.(); }
    }
    const prevLoc = globalThis.location;
    const prevHist = globalThis.history;
    const prevWS = globalThis.WebSocket;
    const prevMQ = globalThis.window.matchMedia;
    globalThis.WebSocket = FakeWS;
    globalThis.window.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
    globalThis.history = { replaceState() {} };

    try {
      for (const grid of [false, true]) {
        __resetBootForTests();
        SA.__resetSessionsForTests();
        S = createMockSessionsServer();
        globalThis.fetch = S.fetch;
        seed(25);
        S.put({ id: 'live-1', title: 'Live 1', state: 'running', updated: iso(0) });
        S.put({ id: 'live-2', title: 'Live 2', state: 'idle', updated: iso(0.1) });

        globalThis.location = {
          protocol: 'http:',
          host: 'moa.test',
          pathname: '/',
          search: grid ? '?view=grid' : '',
        };
        const deletedTile = { type: 'tile', id: 1, sessionId: 'aaaaaaaaaaaaaaaaaaaaaaaa' };
        setState({
          sessions: {},
          isMobile: false,
          view: grid ? 'grid' : null,
          sessionsLoaded: false,
          focusedTile: 1,
          tileTree: grid
            ? {
              type: 'split',
              direction: 'row',
              ratio: [1, 1],
              children: [deletedTile, { type: 'tile', id: 2, sessionId: 'live-2' }],
            }
            : deletedTile,
        });

        render(<BootHarness />, root);
        await tick(40);

        // Immediately after the short roster (before WS init / full roster), tile 1 is refilled with live-1!
        expect(store.get().sessionsIncomplete).toBe(true);
        const beforeFullTree = store.get().tileTree;
        if (grid) {
          expect(beforeFullTree.children[0].sessionId).toBe('live-1');
          expect(beforeFullTree.children[1].sessionId).toBe('live-2');
        } else {
          expect(beforeFullTree.sessionId).toBe('live-1');
        }

        // Complete WS init + full roster: panes remain populated and never fall back to empty!
        for (const ws of sockets.filter((w) => w.url.includes('/api/sessions/'))) {
          ws.onmessage?.({
            data: JSON.stringify({
              type: 'init',
              data: { messages: [], subagents: [], server_instance: 'srv-1', attention_namespace: 'srv-1:1' },
            }),
          });
        }
        await tick(260);
        expect(store.get().sessionsIncomplete).toBe(false);
        const afterFullTree = store.get().tileTree;
        if (grid) {
          expect(afterFullTree.children[0].sessionId).toBe('live-1');
          expect(afterFullTree.children[1].sessionId).toBe('live-2');
        } else {
          expect(afterFullTree.sessionId).toBe('live-1');
        }

        render(null, root);
        syncConnections([]);
        sockets.length = 0;
      }
    } finally {
      render(null, root);
      syncConnections([]);
      globalThis.location = prevLoc;
      globalThis.history = prevHist;
      globalThis.WebSocket = prevWS;
      globalThis.window.matchMedia = prevMQ;
    }
  });
});
