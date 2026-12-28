import { basename, expandHome, isRecentSession, projectKey, projectLabel, projectName, sessionTitle } from "../../data/util/format.js";
import { ordinarySessions, searchText } from "../../data/util/project-sessions.js";
import { ownerPaletteFacts, recentRank } from "./command-palette-model.js";

// Keep this independent of the query. A single keystroke can match the entire
// roster; fold the strings once, and only decorate the visible page of hits.
export function conversationIndex(sessions, owners) {
  const rows = [];
  function add(id, title, cwd, updated, sess, owner, saved) {
    const label = projectLabel(cwd);
    rows.push({
      id, title, cwd, label, updated, sess, owner, saved,
      name: searchText(title), place: searchText(label), path: searchText(cwd),
      model: searchText(owner ? "" : sess.model),
    });
  }
  for (const sess of Object.values(sessions)) {
    if (sess.kind === "owner") continue;
    add(sess.id, sessionTitle(sess), sess.cwd || "", sess.updated || 0, sess, null, sess.state === "saved");
  }
  for (const owner of owners || []) {
    if (!owner.session_id) continue;
    const { updated, sess, saved } = ownerPaletteFacts(owner, sessions);
    add(owner.session_id, owner.name, owner.root || "", updated, sess, owner, saved);
  }
  return rows;
}

const newest = (a, b) => b.updated - a.updated;
const best = (a, b) => b.score - a.score || newest(a.row, b.row);

function quality(text, phrase, terms) {
  if (text === phrase) return 5;
  if (text.startsWith(phrase)) return 4;
  if (text.includes(phrase)) return 3;
  return terms.every((term) => text.includes(term)) ? 2 : 1;
}

export function conversationMatches(index, terms, sharing) {
  if (!terms.length) {
    // Owner-launched sessions are reachable by typing, never in Recent.
    const recent = index.filter((r) => r.owner ? sharing || isRecentSession(r)
      : r.sess.origin !== "owner" && isRecentSession(r));
    const rows = sharing
      ? [...recent.filter((r) => r.owner).sort(newest), ...recent.filter((r) => !r.owner).sort(newest).slice(0, 8)]
      : recent.sort((a, b) => recentRank(b.sess) - recentRank(a.sess) || newest(a, b)).slice(0, 8);
    return { names: rows, other: [] };
  }
  const names = [], other = [];
  let modelHit = false;
  const phrase = terms.join(" ");
  for (const row of index) {
    const { name, place, path, model, owner } = row;
    if (terms.every((t) => name.includes(t))) {
      names.push({ row, score: quality(name, phrase, terms) + (owner ? 5 : 0) });
    } else if (terms.every((t) => name.includes(t) || place.includes(t) || path.includes(t) || model.includes(t))) {
      if (terms.some((t) => model.includes(t) && !path.includes(t))) modelHit = true;
      other.push({ row, score: Math.max(quality(place, phrase, terms), quality(model, phrase, terms), quality(path, phrase, terms)) });
    }
  }
  return { modelHit, names: names.sort(best).map((hit) => hit.row), other: other.sort(best).map((hit) => hit.row) };
}

// Home is not known on first open. An unresolved ~ is never an invitation to
// browse /, even if the user has already started typing a path.
export function browsePath(query, home) {
  const isPath = query.startsWith("/") || query.startsWith("~");
  if (query.startsWith("~") && (!home || (query !== "~" && !query.startsWith("~/")))) {
    return { isPath, dir: "", filter: "", request: "" };
  }
  const path = isPath ? expandHome(query, home) : home;
  if (!path) return { isPath, dir: "", filter: "", request: "" };
  // Without a trailing slash the server lists prefix matches AND validates
  // the exact input. Only that exact directory can become the create target.
  const request = !isPath || query === "~" ? `${path.replace(/\/+$/, "")}/` : path;
  const cut = request.lastIndexOf("/");
  return { isPath, dir: projectKey(request.slice(0, cut)) || "/", filter: request.slice(cut + 1), request };
}

export function recentProjects(sessions, owners, workspaceRoot) {
  const byPath = new Map();
  const byId = new Map(owners.map((o) => [o.id, o]));
  function add(path, updated, owner) {
    const cwd = projectKey(path);
    if (!cwd) return;
    const old = byPath.get(cwd);
    byPath.set(cwd, { cwd, updated: Math.max(old?.updated || 0, updated || 0), owner: owner || old?.owner });
  }
  for (const sess of ordinarySessions(Object.values(sessions))) add(sess.cwd, sess.updated, byId.get(sess.ownerId || sess.owner_id));
  for (const owner of owners) add(owner.root, sessions[owner.session_id]?.updated, owner);
  add(workspaceRoot);
  const rows = [...byPath.values()].sort((a, b) =>
    Number(b.cwd === workspaceRoot) - Number(a.cwd === workspaceRoot) || newest(a, b));
  // Only fold paths when the server associates them with the same project.
  // Identical folder names or a common parent are not evidence of that.
  const groups = new Map();
  for (const row of rows) {
    const key = row.owner || row.cwd;
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(row);
  }
  const projects = [...groups.values()];
  const counts = new Map();
  for (const group of projects) {
    const first = group[0];
    const root = group.findIndex((r) => r.cwd === first.owner?.root);
    if (root > 0 && first.cwd !== workspaceRoot) {
      group.unshift(...group.splice(root, 1));
      group[0].updated = first.updated;
    }
    const main = group[0];
    main.name = projectName(main.owner?.root || main.cwd) || "/";
    for (const row of group.slice(1)) row.name = basename(row.cwd);
    // Count suffixes so even two identically named projects under two
    // identically named parents can be told apart without their full paths.
    let suffix = main.name;
    for (const part of main.cwd.split("/").slice(0, -1).reverse()) {
      counts.set(suffix, (counts.get(suffix) || 0) + 1);
      suffix = `${part}/${suffix}`;
    }
  }
  for (const [main] of projects) {
    let suffix = main.name;
    for (const part of main.cwd.split("/").slice(0, -1).reverse()) {
      if (!(counts.get(suffix) > 1)) break;
      main.context = part || "/";
      suffix = `${part}/${suffix}`;
    }
  }
  return projects;
}


// A model can be listed twice (pinned and under its provider), and a stream
// block can own both a verification and an error milestone.
export function optionKey(item) {
  if (!item) return null;
  if (item.kind === "model") return `model:${item.pinned ? "pin" : "list"}:${item.spec.id}`;
  if (item.kind === "milestone") return `milestone:${item.msKind}:${item.id}`;
  return `${item.kind}:${item.id ?? item.cwd ?? item.path ?? item.query}`;
}

export function createErrorDetail(error) {
  const reason = (error?.userMessage || error?.message || "").replace(/^\d{3}:\s*/, "").trim();
  if (/^invalid working directory/i.test(reason)) return "Check the folder and try again.";
  if (/^invalid model/i.test(reason)) return "That model isn’t available. Choose another model.";
  if (/no space left on device/i.test(reason)) return "There isn’t enough disk space to save a session.";
  if (error?.unanswered || /failed to fetch|networkerror|load failed|timed out/i.test(reason)) return "Check your connection and try again.";
  if (error?.status === 401) return "Sign in again to create a session.";
  if (error?.status === 403) return "You don’t have permission to create a session.";
  // The endpoint also returns plain-text causes (e.g. provider errors).
  // Never show a raw JSON error, proxy HTML or a stack trace in the toast.
  const line = reason.split(/\r?\n/, 1)[0];
  if (line && line.length <= 180 && !/[{}<>]/.test(line)) return line;
  return "The server couldn’t start a session. Try again in a moment.";
}
