// moa inspector — drop this file into the app you preview inside moa and load
// it with <script src="/inspector.js"></script>.
//
// Protocol (postMessage, both ways):
//   moa  → app : { type: 'moa-inspect', enabled: true|false }
//   moa  → app : { type: 'moa-hello', navigationEpoch }   // "are you there?"
//   app  → moa : { type: 'moa-ready' }                    // the bridge exists
//   app  → moa : { type: 'moa-route', path }              // pathname + search,
//                                                         // on every navigation
//   moa  → app : { type: 'moa-reload' }                   // location.reload()
//   app  → moa : { type: 'moa-reloading' }                // ack, sent just before
//   app  → moa : { type: 'moa-preview-navigation', navigationEpoch,
//                  supported, canGoBack }
//   moa  → app : { type: 'moa-preview-back', navigationEpoch }
//   app  → moa : { type: 'moa-element', tag, id, classes, text, attrs,
//                  ancestors, selector, rect, url, path }
//   app  → moa : { type: 'moa-escape' }
//
// Touch, scroll and zoom are NOT here: the iframe is a normal browser surface
// and the phone's native scroll, keyboard and gestures reach the app untouched.
// Inspect is the one mode that listens, and it does so with a capture-phase
// `click` inside this document, so a tap or a click selects an element without
// anything laid over the app.
//
// Back is the app's OWN Navigation API and nothing else. `window.navigation`
// belongs to this document's browsing context, so `canGoBack` is a fact about
// this frame; `history.back()`/`history.length` are joint with the shell's own
// session history and would let a preview button consume a moa entry, so they
// are never used here. Where the API is missing the bridge says so and the
// shell keeps its button disabled — it does not simulate a reload.
//
// Vanilla, no build step, no imports. Does nothing when not inside an iframe.
(function () {
  if (typeof window === 'undefined' || window.parent === window) return;

  var enabled = false;
  var shellOrigin = document.currentScript && document.currentScript.getAttribute('data-moa-origin');
  if (!shellOrigin) return;
  var overlay = null;
  var pinned = null;
  var hovered = null;

  if (typeof navigator !== 'undefined' && navigator.serviceWorker) {
    navigator.serviceWorker.getRegistrations().then(function (registrations) {
      registrations.forEach(function (registration) { registration.unregister(); });
    }).catch(function () {});
  }

  function ensureOverlay() {
    if (overlay) return overlay;
    overlay = document.createElement('div');
    overlay.setAttribute('data-moa-inspector', 'overlay');
    var s = overlay.style;
    s.position = 'fixed';
    s.pointerEvents = 'none';
    s.zIndex = '2147483647';
    s.border = '2px solid #cba6f7';
    s.background = 'rgba(203, 166, 247, 0.18)';
    s.borderRadius = '2px';
    s.transition = 'all 60ms linear';
    s.display = 'none';
    document.documentElement.appendChild(overlay);
    return overlay;
  }

  function paint(el) {
    if (!el || !el.getBoundingClientRect) return;
    var r = el.getBoundingClientRect();
    var o = ensureOverlay();
    o.style.display = 'block';
    o.style.top = r.top + 'px';
    o.style.left = r.left + 'px';
    o.style.width = r.width + 'px';
    o.style.height = r.height + 'px';
  }

  function isOwn(el) {
    return !!(el && el.getAttribute && el.getAttribute('data-moa-inspector'));
  }

  function describe(el) {
    var tag = el.tagName.toLowerCase();
    var id = el.id || '';
    var out = tag + (id ? '#' + id : '');
    var cls = classList(el);
    for (var i = 0; i < cls.length && i < 3; i++) out += '.' + cls[i];
    return out;
  }

  function classList(el) {
    var raw = el.getAttribute ? el.getAttribute('class') || '' : '';
    return raw.split(/\s+/).filter(function (c) { return c.length > 0; });
  }

  function ancestorsOf(el) {
    var out = [];
    var node = el.parentElement;
    while (node && out.length < 4) {
      var tag = node.tagName.toLowerCase();
      if (tag === 'html' || tag === 'body') break;
      out.unshift(describe(node));
      node = node.parentElement;
    }
    return out;
  }

  // A readable-enough CSS path: id wins, otherwise tag + first class, plus
  // :nth-child when the parent has several similar children.
  function selectorOf(el) {
    var parts = [];
    var node = el;
    var depth = 0;
    while (node && node.nodeType === 1 && depth < 6) {
      var tag = node.tagName.toLowerCase();
      if (tag === 'html' || tag === 'body') break;
      if (node.id) {
        parts.unshift('#' + node.id);
        break;
      }
      var part = tag;
      var cls = classList(node);
      if (cls.length) part += '.' + cls[0];
      var parent = node.parentElement;
      if (parent) {
        var same = 0;
        var index = 0;
        for (var i = 0; i < parent.children.length; i++) {
          var child = parent.children[i];
          if (child.tagName === node.tagName) {
            same++;
            if (child === node) index = same;
          }
        }
        if (same > 1) part += ':nth-of-type(' + index + ')';
      }
      parts.unshift(part);
      node = parent;
      depth++;
    }
    return parts.join(' > ');
  }

  function attrsOf(el) {
    var out = {};
    var count = 0;
    var attrs = el.attributes || [];
    for (var i = 0; i < attrs.length && count < 6; i++) {
      var name = attrs[i].name;
      var keep = name.indexOf('data-') === 0
        || name === 'aria-label'
        || name === 'name'
        || name === 'href'
        || name === 'type'
        || name === 'role';
      if (!keep) continue;
      var value = attrs[i].value || '';
      out[name] = value.length > 60 ? value.slice(0, 60) + '…' : value;
      count++;
    }
    return out;
  }

  function payload(el) {
    var text = (el.textContent || '').replace(/\s+/g, ' ').trim();
    var rect = el.getBoundingClientRect();
    return {
      type: 'moa-element',
      tag: el.tagName.toLowerCase(),
      id: el.id || '',
      classes: classList(el),
      text: text.length > 80 ? text.slice(0, 80) + '…' : text,
      attrs: attrsOf(el),
      ancestors: ancestorsOf(el),
      selector: selectorOf(el),
      rect: { x: rect.left, y: rect.top, width: rect.width, height: rect.height },
      url: window.location.href,
      path: window.location.pathname + window.location.search
    };
  }

  function targetFrom(event) {
    var el = event.target;
    if (event.touches && event.touches.length) {
      el = document.elementFromPoint(event.touches[0].clientX, event.touches[0].clientY);
    } else if (event.changedTouches && event.changedTouches.length) {
      el = document.elementFromPoint(event.changedTouches[0].clientX, event.changedTouches[0].clientY);
    }
    if (!el || el.nodeType !== 1 || isOwn(el)) return null;
    return el;
  }

  function onOver(event) {
    var el = targetFrom(event);
    if (!el) return;
    hovered = el;
    paint(el);
  }

  function select(event) {
    var el = targetFrom(event) || hovered;
    if (!el) return;
    event.preventDefault();
    event.stopPropagation();
    pinned = el;
    paint(el);
    send(payload(el));
  }

  function onKeyDown(event) {
    if (event.key !== 'Escape') return;
    event.preventDefault();
    event.stopPropagation();
    send({ type: 'moa-escape' });
  }

  function onScrollOrResize() {
    if (pinned) paint(pinned);
    else if (overlay) overlay.style.display = 'none';
  }

  function enable() {
    if (enabled) return;
    enabled = true;
    document.addEventListener('mouseover', onOver, true);
    document.addEventListener('click', select, true);
    window.addEventListener('scroll', onScrollOrResize, true);
    window.addEventListener('resize', onScrollOrResize);
    document.documentElement.style.cursor = 'crosshair';
  }

  function disable() {
    if (!enabled) return;
    enabled = false;
    document.removeEventListener('mouseover', onOver, true);
    document.removeEventListener('click', select, true);
    window.removeEventListener('scroll', onScrollOrResize, true);
    window.removeEventListener('resize', onScrollOrResize);
    document.documentElement.style.cursor = '';
    pinned = null;
    hovered = null;
    if (overlay && overlay.parentNode) overlay.parentNode.removeChild(overlay);
    overlay = null;
  }

  function send(msg) {
    try {
      window.parent.postMessage(msg, shellOrigin);
    } catch (e) { /* the shell went away */ }
  }


  // ── Back, through this document's own Navigation API ──────────────────
  //
  // Feature-gated on every member actually used, not on a browser name. The
  // epoch is learned ONLY from an authenticated hello: a report minted by the
  // document being replaced carries the old one and the shell drops it.
  var previewNavigation = window.navigation;
  var navigationSupported = !!previewNavigation
    && typeof previewNavigation.back === 'function'
    && typeof previewNavigation.addEventListener === 'function'
    && 'canGoBack' in previewNavigation;
  var navigationEpoch = null;

  function reportNavigation(backError) {
    if (navigationEpoch === null) return;
    var report = {
      type: 'moa-preview-navigation',
      navigationEpoch: navigationEpoch,
      supported: navigationSupported,
      canGoBack: navigationSupported ? previewNavigation.canGoBack === true : false,
    };
    // `canGoBack` can remain true when WebKit rejects a sandboxed native
    // traversal. Tell the shell about that distinct, terminal capability
    // failure rather than making it offer the same action forever.
    if (backError === 'SecurityError') report.backError = backError;
    send(report);
  }

  // A same-document traversal or an SPA route change: the entry list moved
  // without a new document, so nothing else would tell the shell.
  if (navigationSupported) {
    previewNavigation.addEventListener('currententrychange', function () {
      reportNavigation();
      reportRoute();
    });
  }

  function goBack(epoch) {
    // Not the current handshake, no API, or nothing to go back to: say what is
    // true now so the shell's button never stays stuck waiting.
    if (navigationEpoch === null || epoch !== navigationEpoch) return;
    if (!navigationSupported || previewNavigation.canGoBack !== true) {
      reportNavigation();
      return;
    }
    var result;
    try {
      result = previewNavigation.back();
    } catch (e) {
      reportNavigation(e && e.name);
      return;
    }
    // A traversal can be cancelled or fail; either way the shell has to leave
    // its busy state. A successful one answers through currententrychange (same
    // document) or through the next document's hello. Never a legacy fallback.
    watch(result && result.committed);
    watch(result && result.finished);
  }

  function watch(promise) {
    if (!promise || typeof promise.then !== 'function') return;
    promise.then(null, function (e) { reportNavigation(e && e.name); });
  }


  // ── The live route ────────────────────────────────────────────────────
  // What the shell's address bar shows and what Reload and "Open in a tab"
  // keep. A single-page app changes it without a new document, so the history
  // methods are wrapped as well as listened to.
  var lastRoute = null;
  function reportRoute() {
    var path = window.location.pathname + window.location.search;
    if (path === lastRoute) return;
    lastRoute = path;
    send({ type: 'moa-route', path: path });
  }
  function afterHistory(name) {
    var history = window.history;
    var original = history && history[name];
    if (typeof original !== 'function') return;
    history[name] = function () {
      var result = original.apply(this, arguments);
      try { reportRoute(); } catch (e) { /* never break the app's own navigation */ }
      return result;
    };
  }
  afterHistory('pushState');
  afterHistory('replaceState');
  window.addEventListener('popstate', reportRoute);
  window.addEventListener('hashchange', reportRoute);

  // Reload asks THIS document to reload, which keeps its route. The ack lets
  // the shell know the bridge answered; a shell that hears nothing remounts.
  function reloadSelf() {
    send({ type: 'moa-reloading' });
    setTimeout(function () { window.location.reload(); }, 30);
  }

  window.addEventListener('message', function (event) {
    if (event.source !== window.parent || event.origin !== shellOrigin) return;
    var data = event.data;
    if (!data || !data.type) return;
    if (data.type === 'moa-inspect') {
      if (data.enabled) enable();
      else disable();
      return;
    }
    if (data.type === 'moa-hello') {
      send({ type: 'moa-ready' });
      lastRoute = null;
      reportRoute();
      // The hello is what mints the epoch this document answers under, and the
      // report that follows it is the only thing that can enable Back.
      if (Number.isFinite(data.navigationEpoch)) {
        navigationEpoch = data.navigationEpoch;
        reportNavigation();
      }
      return;
    }
    if (data.type === 'moa-preview-back') {
      goBack(data.navigationEpoch);
      return;
    }
    if (data.type === 'moa-reload') {
      reloadSelf();
    }
  });

  document.addEventListener('keydown', onKeyDown, true);

  send({ type: 'moa-ready' });
  reportRoute();
})();
