// tasks.js — the global tasks on the client: one store slice, the REST calls,
// and the /api/tasks/ws invalidation.
//
// The database is the authority. The socket only says "something changed"
// (tasks_changed); every answer to it, and every reconnect, is a fresh GET, so
// losing the socket loses nothing. What is on screen asks to be kept fresh:
// the list is always loaded (the sidebar counts from it), a session's tasks
// while its conversation or panel is showing, a task's detail while it is open.

import { api } from './api.js';
import { store, setState, TASKS_INITIAL } from './store.js';
import { conflictCurrent, sessionRecords } from './tasks-model.js';
import { rosterSessions } from './roster.js';

export { TASKS_INITIAL };

export function tasksSlice(state) {
  return state?.tasks || TASKS_INITIAL;
}

function patch(next) {
  setState((s) => ({ tasks: { ...tasksSlice(s), ...(typeof next === 'function' ? next(tasksSlice(s)) : next) } }));
}

// ── Reads ─────────────────────────────────────────────────────────────────

let listSeq = 0;
let summarySeq = 0;
let fullLoadInFlight = null;
let fullWanted = false;
let staleRefreshForRev = 0;
let lastTasksSyncRev = '';
let lastTasksFilterKey = '';

function scheduleStaleRefresh(targetRev) {
  if (targetRev > 0 && staleRefreshForRev !== targetRev) {
    staleRefreshForRev = targetRev;
    refreshTasks();
  }
}

export function loadTasks() {
  fullWanted = true;
  const seq = ++listSeq;
  const currentSlice = tasksSlice(store.get());
  const agents = currentSlice.agents;
  const filterKey = agents ? 'agents' : 'owners';
  const sinceRev = currentSlice.loaded && lastTasksFilterKey === filterKey ? lastTasksSyncRev : '';
  let responseRev = '';
  const p = api('GET', `/api/tasks?${agents ? 'include_agents=1' : 'include_owners=1'}`, null, {
    ...(sinceRev ? { headers: { 'X-Moa-Tasks-Since': sinceRev }, cache: 'no-store' } : {}),
    onResponseHeaders: (h) => { responseRev = h?.get?.('X-Moa-Tasks-Rev') || ''; },
  })
    .then((res) => {
      if (seq !== listSeq) return;
      const respRev = res?.revision ?? 0;
      const curNow = tasksSlice(store.get());
      if (respRev < curNow.revision) {
        lastTasksSyncRev = '';
        scheduleStaleRefresh(curNow.revision);
        return;
      }
      const isDelta = res?.delta === true && Array.isArray(res.upserted) && Array.isArray(res.deleted);
      lastTasksSyncRev = responseRev || (isDelta ? (res.sync_rev || '') : '');
      lastTasksFilterKey = filterKey;
      const revChanged = respRev !== curNow.revision;
      if (isDelta) {
        patch((cur) => {
          let nextList = cur.list;
          if (res.upserted.length > 0 || res.deleted.length > 0) {
            const deletedSet = new Set(res.deleted);
            const upsertedMap = new Map(res.upserted.map((t) => [t.id, t]));
            nextList = [];
            for (const item of cur.list) {
              if (deletedSet.has(item.id)) continue;
              if (upsertedMap.has(item.id)) {
                nextList.push(upsertedMap.get(item.id));
                upsertedMap.delete(item.id);
              } else {
                nextList.push(item);
              }
            }
            for (const added of upsertedMap.values()) nextList.push(added);
            nextList.sort((a, b) => (a.id || 0) - (b.id || 0));
          }
          return {
            list: nextList,
            counts: res?.counts || TASKS_INITIAL.counts,
            revision: res?.revision ?? cur.revision,
            titles: syncTitles(cur.titles, res.upserted, res.deleted),
            loaded: true,
            summaryLoaded: true,
            error: null,
          };
        });
      } else {
        const nextTasks = Array.isArray(res?.tasks) ? res.tasks : [];
        patch((cur) => ({
          list: nextTasks,
          counts: res?.counts || TASKS_INITIAL.counts,
          revision: respRev,
          titles: syncTitles(cur.titles, nextTasks, null),
          loaded: true,
          summaryLoaded: true,
          error: null,
        }));
      }
      if (respRev >= staleRefreshForRev) staleRefreshForRev = 0;
      if (revChanged) refreshTaskTitles();
    })
    .catch((error) => {
      if (seq !== listSeq) return;
      patch({ error: String(error?.message || error) });
    })
    .finally(() => {
      if (fullLoadInFlight === p) fullLoadInFlight = null;
    });
  fullLoadInFlight = p;
  return p;
}

export function loadTasksSummary() {
  const seq = ++summarySeq;
  const currentSlice = tasksSlice(store.get());
  const agents = currentSlice.agents;
  const filterKey = agents ? 'agents' : 'owners';
  let responseRev = '';
  return api('GET', `/api/tasks?${agents ? 'include_agents=1' : 'include_owners=1'}&summary=1`, null, {
    onResponseHeaders: (h) => { responseRev = h?.get?.('X-Moa-Tasks-Rev') || ''; },
  })
    .then((res) => {
      if (seq !== summarySeq) return;
      const respRev = res?.revision || 0;
      const cur = tasksSlice(store.get());
      // A full load won the race while this summary was in flight.
      if (cur.loaded) {
        if (respRev > cur.revision) refreshTasks();
        return;
      }
      // Older servers ignore summary=1 and return the full task list; accept it
      // cleanly so rollbacks keep working without a second round-trip.
      if (Array.isArray(res?.tasks)) {
        if (respRev < cur.revision) {
          lastTasksSyncRev = '';
          scheduleStaleRefresh(cur.revision);
          return;
        }
        lastTasksSyncRev = responseRev;
        lastTasksFilterKey = filterKey;
        patch((t) => ({
          list: res.tasks,
          counts: res?.counts || TASKS_INITIAL.counts,
          revision: respRev,
          titles: syncTitles(t.titles, res.tasks, null),
          loaded: true,
          summaryLoaded: true,
          error: null,
        }));
        if (respRev >= staleRefreshForRev) staleRefreshForRev = 0;
        if (respRev !== cur.revision) refreshTaskTitles();
        return;
      }
      if (respRev < cur.revision) {
        scheduleStaleRefresh(cur.revision);
        return;
      }
      if (respRev >= staleRefreshForRev) staleRefreshForRev = 0;
      const revChanged = respRev !== cur.revision;
      const watch = Array.isArray(res?.recurring_watch) ? res.recurring_watch : [];
      patch({
        counts: res?.counts || TASKS_INITIAL.counts,
        revision: respRev,
        recurringWatch: watch,
        summaryLoaded: true,
        // Never clear a pending full-load error with a summary response.
        error: fullWanted ? cur.error : null,
      });
      if (revChanged) refreshTaskTitles();
    })
    .catch((error) => {
      if (seq !== summarySeq) return;
      if (tasksSlice(store.get()).loaded || fullWanted) return;
      patch({ error: String(error?.message || error) });
    });
}

// ensureTasksLoaded upgrades from the cold-start summary to the full task list
// once a view that needs the list (Tasks screen, task detail) mounts.
export function ensureTasksLoaded() {
  fullWanted = true;
  if (tasksSlice(store.get()).loaded) return Promise.resolve();
  if (fullLoadInFlight) return fullLoadInFlight;
  return loadTasks();
}

// ── On-demand titles for chat rows (cold start & archived/filtered tasks) ─

const MAX_TITLE_IDS = 200;
const requestedTitles = new Set();
const liveTitles = new Set();
const pendingTitleIds = new Set();
const titleReqSeq = new Map();
let nextTitleSeq = 0;
let titleFlushQueued = false;

function hasTitleInStore(slice, id) {
  if (slice.details?.[id]?.title || slice.titles?.[id]) return true;
  if (slice.list?.length && slice.list.some((t) => t.id === id && t.title)) return true;
  return false;
}

function fetchTaskTitlesChunk(ids) {
  if (!ids.length) return Promise.resolve();
  const seq = ++nextTitleSeq;
  for (const id of ids) titleReqSeq.set(id, seq);
  return api('GET', `/api/tasks/titles?ids=${ids.join(',')}`)
    .then((res) => {
      const map = res?.titles;
      if (!map || typeof map !== 'object') return;
      patch((t) => {
        const next = { ...(t.titles || {}) };
        let changed = false;
        for (const id of ids) {
          if (titleReqSeq.get(id) !== seq) continue;
          const val = map[String(id)];
          if (typeof val === 'string') {
            liveTitles.add(id);
            if (next[id] !== val) {
              next[id] = val;
              changed = true;
            }
          } else {
            liveTitles.delete(id);
            if (id in next) {
              delete next[id];
              changed = true;
            }
          }
        }
        return changed ? { titles: next } : {};
      });
    })
    .catch(() => { /* best effort: chat rows fall back to #id */ });
}

function fetchTaskTitles(ids) {
  const uniq = [...new Set(ids.map(Number).filter((n) => Number.isInteger(n) && n > 0))];
  if (!uniq.length) return Promise.resolve();
  const chunks = [];
  for (let i = 0; i < uniq.length; i += MAX_TITLE_IDS) {
    chunks.push(uniq.slice(i, i + MAX_TITLE_IDS));
  }
  return Promise.all(chunks.map(fetchTaskTitlesChunk));
}

export function requestTaskTitle(id) {
  const n = Number(id);
  if (!Number.isInteger(n) || n <= 0) return;
  const slice = tasksSlice(store.get());
  if (hasTitleInStore(slice, n)) return;
  if (requestedTitles.has(n)) return;
  requestedTitles.add(n);
  liveTitles.add(n);
  pendingTitleIds.add(n);
  if (titleFlushQueued) return;
  titleFlushQueued = true;
  queueMicrotask(() => {
    titleFlushQueued = false;
    if (pendingTitleIds.size === 0) return;
    const cur = tasksSlice(store.get());
    const batch = [...pendingTitleIds].filter((tid) => !hasTitleInStore(cur, tid));
    pendingTitleIds.clear();
    if (batch.length === 0) return;
    fetchTaskTitles(batch);
  });
}

function syncTitles(curTitles, records, deletedIds) {
  let next = curTitles;
  let cloned = false;
  const ensureClone = () => {
    if (!cloned) {
      next = { ...(curTitles || {}) };
      cloned = true;
    }
  };
  if (Array.isArray(records)) {
    for (const rec of records) {
      if (!rec?.id) continue;
      const numId = Number(rec.id);
      const tracked = (curTitles && (rec.id in curTitles)) || liveTitles.has(numId);
      if (!tracked) continue;
      titleReqSeq.set(numId, ++nextTitleSeq);
      if (typeof rec.title === 'string' && next?.[rec.id] !== rec.title) {
        ensureClone();
        next[rec.id] = rec.title;
      }
    }
  }
  if (Array.isArray(deletedIds)) {
    for (const id of deletedIds) {
      const numId = Number(id);
      const tracked = (curTitles && (id in curTitles)) || liveTitles.has(numId);
      if (!tracked) continue;
      titleReqSeq.set(numId, ++nextTitleSeq);
      liveTitles.delete(numId);
      requestedTitles.delete(numId);
      if (next && (id in next)) {
        ensureClone();
        delete next[id];
      }
    }
  }
  return next;
}

function refreshTaskTitles() {
  if (liveTitles.size === 0) return;
  const slice = tasksSlice(store.get());
  let ids = [...liveTitles];
  if (slice.loaded && slice.list?.length) {
    const inList = new Set(slice.list.map((t) => t.id));
    ids = ids.filter((id) => !inList.has(id));
  }
  if (ids.length === 0) return;
  fetchTaskTitles(ids);
}

export function setTasksAgents(on) {
  patch({ agents: !!on });
  return loadTasks();
}

export function loadTaskProjects() {
  return api('GET', '/api/tasks/projects')
    .then((res) => patch({ projects: Array.isArray(res?.projects) ? res.projects : [] }))
    .catch(() => {});
}

const sessionLoads = new Set();
const sessionSeq = new Map();
const taskSeq = new Map();
const failedSessions = new Set();
const failedTasks = new Set();
const failedThreads = new Set();

export function loadSessionTasks(sessionId) {
  if (!sessionId) return Promise.resolve();
  const seq = (sessionSeq.get(sessionId) || 0) + 1;
  sessionSeq.set(sessionId, seq);
  sessionLoads.add(sessionId);
  return api('GET', `/api/sessions/${encodeURIComponent(sessionId)}/tasks`)
    .then((res) => {
      if (sessionSeq.get(sessionId) !== seq) return;
      failedSessions.delete(sessionId);
      patch((t) => ({
        bySession: { ...t.bySession, [sessionId]: { requests: res?.requests || [], checklist: res?.checklist || [], scheduled: res?.scheduled || [], loaded: true } },
      }));
    })
    .catch(() => {
      if (sessionSeq.get(sessionId) !== seq) return;
      failedSessions.add(sessionId);
    })
    .finally(() => {
      if (sessionSeq.get(sessionId) === seq) sessionLoads.delete(sessionId);
    });
}

export function loadTask(id) {
  if (!id) return Promise.resolve(null);
  const seq = (taskSeq.get(id) || 0) + 1;
  taskSeq.set(id, seq);
  return api('GET', `/api/tasks/${id}`)
    .then((rec) => {
      if (taskSeq.get(id) !== seq) return rec;
      failedTasks.delete(id);
      storeTask(rec);
      return rec;
    })
    .catch((error) => {
      if (taskSeq.get(id) !== seq) return null;
      if (error?.status === 404) {
        failedTasks.delete(id);
        patch((t) => ({ details: { ...t.details, [id]: { id, gone: true } } }));
      } else {
        failedTasks.add(id);
      }
      return null;
    });
}

function storeTask(rec) {
  if (!rec?.id) return;
  patch((t) => {
    const curDetail = t.details[rec.id];
    const curRow = t.list.find((x) => x.id === rec.id);
    const curWatch = (t.recurringWatch || []).find((x) => x.id === rec.id);
    const knownRev = Math.max(curDetail?.revision || 0, curRow?.revision || 0, curWatch?.revision || 0);
    if (rec.revision != null && rec.revision < knownRev) return {};
    let titles = t.titles;
    if (rec.title && t.titles?.[rec.id] !== undefined) {
      titleReqSeq.set(Number(rec.id), ++nextTitleSeq);
      titles = { ...t.titles, [rec.id]: rec.title };
    }
    return {
      details: { ...t.details, [rec.id]: rec },
      list: curRow ? t.list.map((x) => (x.id === rec.id ? { ...x, ...rec } : x)) : t.list,
      recurringWatch: curWatch ? t.recurringWatch.map((x) => (x.id === rec.id ? { ...x, ...rec } : x)) : t.recurringWatch,
      titles,
    };
  });
}

// ── What stays fresh ─────────────────────────────────────────────────────

const watchedSessions = new Map();
const watchedTasks = new Map();
const watchedThreads = new Map();

function watch(map, key, load) {
  map.set(key, (map.get(key) || 0) + 1);
  load(key);
  return () => {
    const n = (map.get(key) || 1) - 1;
    if (n <= 0) map.delete(key); else map.set(key, n);
  };
}

// Several views of one session mount together (its panel, the pinned line, the
// status). The first reads the tasks; the others join it instead of asking for
// the same list again, since a watched session is re-read on every
// tasks_changed anyway. A failed first read leaves nothing loaded and nothing
// in flight, so the next mount asks again.
export function watchSessionTasks(sessionId) {
  if (!sessionId) return () => {};
  const joins = watchedSessions.has(sessionId)
    && (sessionLoads.has(sessionId) || !!tasksSlice(store.get()).bySession?.[sessionId]?.loaded);
  return watch(watchedSessions, sessionId, joins ? () => {} : loadSessionTasks);
}

export function watchTask(id) {
  if (!id) return () => {};
  return watch(watchedTasks, id, loadTask);
}

// A comment does not move the task's revision, so the thread is read again
// on every tasks_changed while its detail shows.
export function watchThread(id) {
  if (!id) return () => {};
  return watch(watchedThreads, id, loadThread);
}

let refreshTimer = null;
export function refreshTasks() {
  clearTimeout(refreshTimer);
  refreshTimer = setTimeout(() => {
    const slice = tasksSlice(store.get());
    if (fullWanted || slice.loaded || fullLoadInFlight) {
      loadTasks();
    } else {
      loadTasksSummary();
    }
    for (const id of watchedSessions.keys()) loadSessionTasks(id);
    for (const id of watchedTasks.keys()) loadTask(id);
    for (const id of watchedThreads.keys()) loadThread(id);
  }, 120);
}

// ── The invalidation socket ──────────────────────────────────────────────

let socket = null;
let backoff = 1000;
let retry = null;
let started = false;
// The server greets every new socket with the current revision. The greeting
// only triggers a re-read if the client does not already hold that revision;
// when a foreground/online caller just refreshed the roster itself, it passes
// skipGreetingRoster so the greeting does not trigger a duplicate roster round.
let onRosterChange;
let firstRead = null;
let greetingPending = false;
let bootstrapGreeting = false;
let skipNextGreetingRoster = false;

function connect({ skipGreetingRoster = false, bootstrap = false } = {}) {
  clearTimeout(retry);
  if (typeof WebSocket === 'undefined' || typeof location === 'undefined') return;
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  let ws;
  try {
    ws = new WebSocket(`${proto}//${location.host}/api/tasks/ws`);
  } catch (_) {
    schedule();
    return;
  }
  socket = ws;
  greetingPending = true;
  bootstrapGreeting = bootstrap;
  skipNextGreetingRoster = skipGreetingRoster;
  ws.onmessage = (e) => {
    if (socket !== ws) return;
    backoff = 1000;
    let evt = null;
    try { evt = JSON.parse(e.data); } catch (_) { return; }
    if (evt?.type === 'roster_changed') {
      onRosterChange?.();
      return;
    }
    if (evt?.type !== 'tasks_changed') return;
    // The same database also holds questions, requests and news.
    if (greetingPending) {
      greetingPending = false;
      const isBootstrap = bootstrapGreeting;
      bootstrapGreeting = false;
      const skipRoster = skipNextGreetingRoster;
      skipNextGreetingRoster = false;
      Promise.resolve(firstRead).then(() => {
        const slice = tasksSlice(store.get());
        if (!(slice.loaded || slice.summaryLoaded) || slice.error || slice.revision !== evt.revision) {
          refreshTasks();
          if (!skipRoster) onRosterChange?.();
          return;
        }
        for (const id of watchedSessions.keys()) {
          if ((!slice.bySession?.[id]?.loaded || failedSessions.has(id)) && !(isBootstrap && sessionLoads.has(id))) {
            loadSessionTasks(id);
          }
        }
        for (const id of watchedTasks.keys()) {
          if (!slice.details?.[id] || failedTasks.has(id)) loadTask(id);
        }
        for (const id of watchedThreads.keys()) {
          if (!slice.threads?.[id]?.loaded || failedThreads.has(id)) loadThread(id);
        }
      });
      return;
    }
    refreshTasks();
    onRosterChange?.();
  };
  ws.onclose = () => {
    if (socket !== ws) return;
    socket = null;
    schedule();
  };
}

function schedule() {
  if (!started) return;
  clearTimeout(retry);
  retry = setTimeout(() => connect(), backoff);
  backoff = Math.min(backoff * 2, 30000);
}

// startTasksSync — once, at bootstrap. The server answers every connection
// with the current revision, which is itself an invalidation: a reconnect
// re-reads whenever the revision moved. Outside the Tasks view, only the tiny
// summary (counts + revision) is fetched until the user opens Tasks.
export function startTasksSync(invalidateRoster, { full = false } = {}) {
  if (started) return;
  started = true;
  onRosterChange = invalidateRoster;
  patch({ newSince: readSeen() });
  if (full) fullWanted = true;
  firstRead = fullLoadInFlight || ((full || fullWanted) ? loadTasks() : loadTasksSummary());
  connect({ skipGreetingRoster: false, bootstrap: true });
}

// Back in the foreground or on the network: dial a new socket at once. The
// old one may be closed, or silently half-open (iOS keeps a dead socket OPEN
// after a network switch), and the new socket's greeting re-reads the list
// when its revision moved.
// keep: the session sockets just proved the link is alive after a short
// absence, so only a socket that closed meanwhile is replaced.
export function resumeTasksSync({ keep = false, skipGreetingRoster = false } = {}) {
  if (!started) return;
  if (keep && socket && socket.readyState <= 1) return;
  const old = socket;
  socket = null; // its late onclose must not schedule a competing retry
  try { old?.close(); } catch (_) { /* already gone */ }
  backoff = 1000;
  connect({ skipGreetingRoster });
}

// ── Writes ────────────────────────────────────────────────────────────────
// Each returns the server's answer and rejects with api()'s error, so the
// caller can read a 409 (conflictCurrent) and keep what the owner typed.

function after(rec) {
  if (rec?.id) storeTask(rec);
  refreshTasks();
  return rec;
}

export function createTask(body) {
  return api('POST', '/api/tasks', body).then(after);
}

export function patchTask(id, body) {
  return api('PATCH', `/api/tasks/${id}`, body).then(after);
}

export function deleteTaskAt(path, id) {
  return api('DELETE', path).then(() => {
    const numId = Number(id);
    titleReqSeq.set(numId, ++nextTitleSeq);
    liveTitles.delete(numId);
    patch((t) => {
      const details = { ...t.details };
      delete details[id];
      let titles = t.titles;
      if (titles && id in titles) {
        titles = { ...titles };
        delete titles[id];
      }
      return {
        details,
        titles,
        list: t.list.filter((x) => x.id !== id),
        recurringWatch: (t.recurringWatch || []).filter((x) => x.id !== id),
      };
    });
    refreshTasks();
  });
}

// ── Threads and tasks between owners ────────────────────────────────────

export function threadOf(slice, id) {
  return (slice.threads || {})[id] || null;
}

// Each thread read and each confirmed comment takes a number; only the answer
// to the latest read of a task is applied. An older GET (out of order, or in
// flight when a comment was confirmed) would otherwise show the thread as it
// was before that comment.
const threadSeq = new Map();
const nextThreadSeq = (id) => {
  const seq = (threadSeq.get(id) || 0) + 1;
  threadSeq.set(id, seq);
  return seq;
};

export function loadThread(id) {
  if (!id) return Promise.resolve(null);
  const seq = nextThreadSeq(id);
  return api('GET', `/api/tasks/${id}/comments`)
    .then((res) => {
      const comments = Array.isArray(res?.comments) ? res.comments : [];
      if (seq !== threadSeq.get(id)) return comments;
      failedThreads.delete(id);
      patch((t) => ({ threads: { ...(t.threads || {}), [id]: { comments, loaded: true } } }));
      return comments;
    })
    .catch(() => {
      if (seq === threadSeq.get(id)) failedThreads.add(id);
      return null;
    });
}

export function postComment(id, body) {
  return api('POST', `/api/tasks/${id}/comments`, { body }).then((c) => {
    if (c?.id) {
      nextThreadSeq(id);
      patch((t) => {
        const cur = (t.threads || {})[id]?.comments || [];
        const comments = cur.some((x) => x.id === c.id) ? cur : [...cur, c];
        return { threads: { ...(t.threads || {}), [id]: { comments, loaded: true } } };
      });
    }
    refreshTasks();
    return c;
  });
}

export function threadDraftOf(slice, id) {
  return (slice.threadDrafts || {})[id] || '';
}

export function setThreadDraft(id, text) {
  patch((t) => ({ threadDrafts: { ...(t.threadDrafts || {}), [id]: text } }));
}

// sendThreadDraft posts the reply typed for a task. Its success empties the
// reply only if that is still exactly what was sent: the field stays editable
// while the POST is out, and what was typed since is not sent yet.
export function sendThreadDraft(id) {
  const typed = threadDraftOf(tasksSlice(store.get()), id);
  const body = typed.trim();
  if (!body) return Promise.resolve(null);
  return postComment(id, body).then((c) => {
    if (threadDraftOf(tasksSlice(store.get()), id) === typed) setThreadDraft(id, '');
    return c;
  });
}

// resolveHandoff answers a request to send a task to another owner. A stale
// revision (409) stores the task as it is now before rejecting, so the
// detail shows the current answer instead of the one it read.
export function resolveHandoff(task, action) {
  return api('POST', `/api/tasks/${task.id}/handoff`, { action, revision: task.revision })
    .then(after)
    .catch((error) => {
      const current = conflictCurrent(error);
      if (current) storeTask(current);
      refreshTasks();
      throw error;
    });
}

// ── Scheduled tasks ──────────────────────────────────────────────────────
// A template's controls answer the committed record or run; a 409 carries
// the current one (conflictCurrent), like every other write here.

export function parseWhen(text, tz) {
  return api('POST', '/api/tasks/when/parse', { text, tz });
}

function control(path, body, id) {
  return api('POST', path, body).then((res) => {
    if (id) loadTask(id);
    refreshTasks();
    return res;
  });
}

export function runScheduleNow(task) {
  return control(`/api/tasks/${task.id}/run-now`, { revision: task.revision, due_at: task.next }, task.id);
}

export function skipScheduleNext(task) {
  return control(`/api/tasks/${task.id}/skip`, { revision: task.revision, due_at: task.next }, task.id);
}

export function pauseSchedule(task) {
  return control(`/api/tasks/${task.id}/pause`, { revision: task.revision }, task.id).then(after);
}

export function resumeSchedule(task) {
  return control(`/api/tasks/${task.id}/resume`, { revision: task.revision }, task.id).then(after);
}

// keepSchedule — For you's Keep: the user reviewed a recurring task that runs
// on its own and lets it go on.
export function keepSchedule(task) {
  return control(`/api/tasks/${task.id}/keep`, { revision: task.revision }, task.id).then(after);
}

export function confirmRun(run, action, taskId) {
  return control(`/api/tasks/occurrences/${run.id}/confirm`, { revision: run.revision, action }, taskId);
}

export function rerouteRun(run, sessionId, taskId) {
  return control(`/api/tasks/occurrences/${run.id}/reroute`, { revision: run.revision, session_id: sessionId }, taskId);
}

export function deliverNotice(noticeId) {
  return api('POST', `/api/tasks/notices/${encodeURIComponent(noticeId)}/deliver`).then((n) => {
    refreshTasks();
    return n;
  });
}

// ── What is new ──────────────────────────────────────────────────────────
// A request is new until the owner has looked at the Tasks view once since it
// arrived. The mark is per device, like the inbox's arrivals.

const SEEN_KEY = 'moa-tasks-seen-at';

function readSeen() {
  try { return Number(localStorage.getItem(SEEN_KEY)) || 0; } catch (_) { return 0; }
}

// markTasksSeen — opening the global view: what arrived before now stops
// being new the NEXT time, so the dots survive the visit that shows them.
export function markTasksSeen() {
  return markListSeen('');
}

// ── Done since you last looked ───────────────────────────────────────────
// Each list (the global view, and each session's checklist) keeps its own
// mark, on this device: opening one never makes another's news old. What was
// completed after the mark stays out of the Done fold during the visit, and
// the mark moves to now so the next visit folds it. A list never opened counts
// as last seen a day ago.

const DAY = 24 * 60 * 60 * 1000;
const markKey = (listId) => (listId ? `${SEEN_KEY}:${listId}` : SEEN_KEY);

function readMark(listId) {
  try { return Number(localStorage.getItem(markKey(listId))) || 0; } catch (_) { return 0; }
}

// listMark — the moment from which a list's finished tasks are news.
export function listMark(marks, listId = '', now = Date.now()) {
  return marks?.[listId] || readMark(listId) || now - DAY;
}

// rawMark — the stored mark as it is (0 when never opened): what the dots of
// new requests count from.
export function rawMark(listId = '') {
  return readMark(listId);
}

// A visit lasts from opening a list until leaving it: the pages it walks (a
// task's detail and back) are the same visit, so what was new stays new.
const activeVisits = new Set();

// markListSeen — opening a list. Returns the mark the visit counts from; asked
// again inside the same visit it changes nothing.
export function markListSeen(listId = '') {
  if (activeVisits.has(listId)) return tasksSlice(store.get()).visits[listId];
  activeVisits.add(listId);
  const now = Date.now();
  const raw = readMark(listId);
  const before = raw || now - DAY;
  try { localStorage.setItem(markKey(listId), String(now)); } catch (_) { /* ignore */ }
  patch((t) => ({
    marks: { ...t.marks, [listId]: now },
    visits: { ...t.visits, [listId]: before },
    rawVisits: { ...t.rawVisits, [listId]: raw },
    ...(listId === '' ? { newSince: raw } : {}),
  }));
  return before;
}

// endListVisit — leaving the list: the next opening starts a new visit.
export function endListVisit(listId = '') {
  activeVisits.delete(listId);
}

export function isNewRequest(task, newSince) {
  return !!task && task.place === 'you' && !!task.requester_session_id && task.status !== 'done'
    && (task.created_at || 0) > (newSince || 0);
}

// ── The sessions a task can name ─────────────────────────────────────────
// Rows name the session that asked, Move lists where a task can go, and a
// notice needs to know whether that session is loaded. The roster changes on
// every streamed token, so this keeps one reference until something a task
// shows (id, title, state, folder, kind) actually changes.

// Owners' own conversations are left out of the session roster
// (GET /api/sessions), yet a task can be asked by, or assigned to, an owner:
// the owners roster fills them in, named after the owner, so a task never
// calls one of them a deleted session.

let directory = { sessions: null, owners: null, incomplete: false, sig: '', value: {} };

export function selectSessionDirectory(state) {
  const sessions = rosterSessions(state?.sessions || {});
  const owners = state?.owners?.list || [];
  const incomplete = !!state?.sessionsIncomplete;
  if (sessions === directory.sessions && owners === directory.owners && incomplete === directory.incomplete) return directory.value;
  const ownerOf = new Map(owners.filter((o) => o?.session_id).map((o) => [o.session_id, o]));
  const entry = (s) => {
    const own = ownerOf.get(s.id);
    return {
      id: s.id, title: own?.name || s.title || '', state: s.state || '', cwd: s.cwd || own?.root || '',
      kind: own ? 'owner' : (s.kind || ''), updated: s.updated || 0,
    };
  };
  const all = Object.values(sessions).filter((s) => s?.id).map(entry);
  for (const own of ownerOf.values()) {
    if (!sessions[own.session_id]) all.push({ ...entry({ id: own.session_id }), state: own.session_state || 'saved' });
  }
  const rows = all.map((s) => [s.id, s.title, s.state, s.cwd, s.kind, s.updated]);
  const sig = `${incomplete ? 1 : 0}:${JSON.stringify(rows)}`;
  if (sig !== directory.sig) {
    const value = {};
    for (const s of all) value[s.id] = s;
    directory = { sessions, owners, incomplete, sig, value };
  } else {
    directory = { ...directory, sessions, owners, incomplete };
  }
  return directory.value;
}

export function selectSessionTasks(state, sessionId) {
  return tasksSlice(state).bySession[sessionId] || null;
}

// knownTasks — every task the client holds, freshest read first: the details
// (they carry unblocks), the global list, and the sessions' own lists. The
// dependency picker offers from it and checks cycles against it.
export function knownTasks(slice) {
  const out = [];
  for (const t of Object.values(slice.details || {})) if (t && !t.gone) out.push(t);
  out.push(...(slice.list || []));
  for (const [sid, data] of Object.entries(slice.bySession || {})) {
    const { requests, checklist } = sessionRecords(data, sid);
    out.push(...requests, ...checklist);
  }
  return out;
}

// ── An editor's draft across its own pages ───────────────────────────────
// On the phone "Waits for" is a page of the same sheet, so the editor is
// unmounted while it shows. Its unsaved draft waits here and is taken back
// when the editor mounts again. Keyed by task id, or 'new'.

const drafts = new Map();

export function stashDraft(key, entry) {
  drafts.set(String(key), entry);
}

export function peekDraft(key) {
  return drafts.get(String(key)) || null;
}

export function takeDraft(key) {
  const entry = drafts.get(String(key)) || null;
  drafts.delete(String(key));
  return entry;
}

export function addDraftWait(key, id) {
  const entry = drafts.get(String(key));
  if (!entry || entry.draft.waits_for.includes(id)) return;
  drafts.set(String(key), { ...entry, draft: { ...entry.draft, waits_for: [...entry.draft.waits_for, id] } });
}

// setDraftDest — Where, chosen on its own page (phone) for a task still being
// written: the stashed draft keeps it until the editor takes the draft back.
// patchDraft — a scheduled task's When or Send to, chosen on its own page
// (phone): the stashed draft keeps it until the editor takes it back.
export function patchDraft(key, fields) {
  const entry = drafts.get(String(key));
  if (!entry) return;
  drafts.set(String(key), { ...entry, draft: { ...entry.draft, ...fields } });
}

export function setDraftDest(key, dest) {
  const entry = drafts.get(String(key));
  if (!entry) return;
  drafts.set(String(key), { ...entry, dest });
}

// setTasksSession — narrow the Tasks view to one session's tasks (what it
// asked of you and its checklist), or widen it back with null.
export function setTasksSession(sessionId) {
  patch({ session: sessionId || null });
}
