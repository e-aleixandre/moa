import { afterEach, beforeEach, describe, expect, mock, test } from 'bun:test';
import { h, render } from 'preact';
import { installMiniDom } from '../testing/mini-dom.js';

globalThis.requestAnimationFrame ??= (fn) => setTimeout(fn, 0);
globalThis.cancelAnimationFrame ??= (id) => clearTimeout(id);
const realHooks = { ...(await import('../../node_modules/preact/hooks/dist/hooks.module.js')) };
mock.module('preact/hooks', () => realHooks);

const { store, setState } = await import('./store.js');
const SA = await import('./session-actions.js');
const { syncConnections } = await import('./api.js');
const { __resetBootForTests } = await import('./tile-actions.js');
const { useBootstrap } = await import('../app.jsx?boot-calls');

const realFetch = globalThis.fetch;
const tick = (ms = 25) => new Promise((r) => setTimeout(r, ms));

describe('useBootstrap incoming call feed and hidden quota guard', () => {
  let uninstallDom;
  let savedWindow;
  let root;

  beforeEach(() => {
    uninstallDom = installMiniDom();
    const docListeners = {};
    globalThis.document.documentElement = globalThis.document.createElement('html');
    globalThis.document.addEventListener = (t, fn) => { (docListeners[t] ||= []).push(fn); };
    globalThis.document.removeEventListener = (t, fn) => { docListeners[t] = (docListeners[t] || []).filter((f) => f !== fn); };
    globalThis.document.__emit = (t) => { for (const fn of docListeners[t] || []) fn({ type: t }); };
    savedWindow = globalThis.window;
    globalThis.window ??= {
      innerWidth: 390,
      innerHeight: 844,
      setTimeout: (...a) => setTimeout(...a),
      clearTimeout: (id) => clearTimeout(id),
      addEventListener() {},
      removeEventListener() {},
    };
    root = globalThis.document.createElement('div');
    globalThis.document.body.appendChild(root);
    __resetBootForTests();
    SA.__resetSessionsForTests();
  });

  afterEach(() => {
    render(null, root);
    syncConnections([]);
    globalThis.fetch = realFetch;
    if (savedWindow === undefined) delete globalThis.window;
    else globalThis.window = savedWindow;
    uninstallDom();
  });

  test('incoming call feed connects immediately without waiting for short roster or session WS init, and hidden document skips usage poll', async () => {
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

    let releaseShort;
    const shortGate = new Promise((r) => { releaseShort = r; });
    const requests = [];
    globalThis.fetch = async (input) => {
      const url = String(input);
      requests.push(url);
      if (url.startsWith('/api/sessions?')) {
        await shortGate;
        if (url.includes('saved=counts')) {
          return Response.json({
            sessions: [{
              id: 'live-1', title: 'Live', state: 'running', cwd: '/p', model: 'm',
              created: '2026-12-28T10:00:00Z', updated: '2026-12-28T12:00:00Z', server_instance: 'srv-1',
            }],
            revision: 'srv-1:owners:1',
            saved_counts: { total: 0, all_ordinary: 0, by_project: {}, by_owner: {} },
          }, { headers: { 'X-Moa-Sessions-Rev': 'srv-1:owners:1' } });
        }
        return Response.json([], { headers: { 'X-Moa-Sessions-Rev': 'srv-1:owners:1' } });
      }
      if (url === '/api/owners') return Response.json({ owners: [] });
      if (url === '/api/voice/requests') return Response.json({ requests: [] });
      if (url === '/api/version') return Response.json({ version: 'test' });
      return Response.json({});
    };

    const prevLoc = globalThis.location;
    const prevHist = globalThis.history;
    const prevWS = globalThis.WebSocket;
    const prevMQ = globalThis.window.matchMedia;
    globalThis.WebSocket = FakeWS;
    globalThis.location = { protocol: 'http:', host: 'moa.test', pathname: '/', search: '' };
    globalThis.history = { replaceState() {} };
    globalThis.window.matchMedia = () => ({ matches: true, addEventListener() {}, removeEventListener() {} });
    setState({ sessions: {}, sessionsLoaded: false, activeSession: null, isMobile: true, callRequests: { list: [], loaded: false } });

    try {
      render(<BootHarness />, root);
      await tick(20);

      // Even while the short roster itself is still hanging, the incoming-call feed is already live!
      const voiceWS = sockets.find((w) => w.url === 'ws://moa.test/api/voice/requests/ws');
      expect(voiceWS).toBeDefined();
      expect(requests).toContain('/api/voice/requests');

      // Now let the short roster land, opening the session WS (whose init does NOT arrive yet):
      releaseShort();
      await tick(30);
      const sessionWS = sockets.find((w) => w.url.includes('/api/sessions/live-1/ws'));
      expect(sessionWS).toBeDefined();
      expect(requests).not.toContain('/api/models');

      // An owner rings BEFORE session WS init arrives -> delivered immediately!
      voiceWS.onmessage({
        data: JSON.stringify({
          type: 'call_requests',
          requests: [{ id: 'cr-ring', owner_id: 'o1', session_id: 'own-1', status: 'ringing' }],
        }),
      });
      expect(store.get().callRequests.list.map((r) => r.id)).toEqual(['cr-ring']);

      // Hide the app BEFORE session WS init arrives; when init lands while hidden, /api/usage must not fire:
      Object.defineProperty(globalThis.document, 'hidden', { configurable: true, get: () => true });
      Object.defineProperty(globalThis.document, 'visibilityState', { configurable: true, get: () => 'hidden' });
      globalThis.document.__emit('visibilitychange');
      requests.length = 0;

      sessionWS.onmessage({
        data: JSON.stringify({
          type: 'init',
          data: { messages: [], subagents: [], server_instance: 'srv-1', attention_namespace: 'srv-1:1' },
        }),
      });
      await tick(40);
      expect(requests).toContain('/api/models');
      expect(requests).not.toContain('/api/usage');
    } finally {
      globalThis.location = prevLoc;
      globalThis.history = prevHist;
      globalThis.WebSocket = prevWS;
      globalThis.window.matchMedia = prevMQ;
    }
  });
});
