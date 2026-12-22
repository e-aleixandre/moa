// What the Hooks screen says, without a DOM.

export const RATE_DEFAULT = 10;

const OWNER_ID = /^own_/;

// problemText names what is wrong with the destination; "" when it is fine.
export function problemText(hook) {
  const name = hook?.target?.name || "";
  switch (hook?.problem) {
    case "owner_missing":
      return name && !OWNER_ID.test(name) ? `There is no owner called ${name}` : "Its owner no longer exists";
    case "owner_ambiguous": return `Several owners are called ${name}`;
    case "session_missing": return "Its session no longer exists";
    case "session_closed": return "Its session is closed";
    case "project_missing": return "Its folder no longer exists";
    case "invalid": return "Its settings are not valid";
    default: return hook?.problem ? "It has nowhere to deliver" : "";
  }
}

// problemEffect is what happens to its events meanwhile.
export function problemEffect(hook) {
  if (hook?.problem === "invalid") return "New events are refused until you fix it.";
  if (hook?.problem === "session_closed") return "Open it or choose another destination. Until then, new events wait in Events.";
  return "New events wait in Events until you choose a destination.";
}

export function baseName(path) {
  return String(path || "").split("/").filter(Boolean).pop() || "/";
}

export function targetLabel(target) {
  switch (target?.kind) {
    case "owner": return target.name || "Owner";
    case "session": return target.name || "Untitled";
    case "project": return baseName(target.path);
    default: return "Only in Events";
  }
}

// behaviour: what an arrival does, in the list's second line.
export function behaviour(hook) {
  if (hook.target.kind === "inbox") return "Waits for you";
  return hook.autorun ? "Starts on its own" : "Doesn't start on its own";
}

export function lastEventLine(at, now = Date.now()) {
  const ms = Date.parse(at || "");
  if (!Number.isFinite(ms)) return "No recent events";
  const min = Math.floor((now - ms) / 60000);
  if (min < 1) return "Last event just now";
  if (min < 60) return `Last event ${min}m ago`;
  if (min < 24 * 60) return `Last event ${Math.floor(min / 60)}h ago`;
  return `Last event ${Math.floor(min / 1440)}d ago`;
}

export function sortHooks(hooks = []) {
  return [...hooks].sort((a, b) => Number(Boolean(b.problem)) - Number(Boolean(a.problem)));
}

export function brokenHooks(hooks = []) {
  return hooks.filter((hook) => hook.problem);
}

export function hooksValue(slice) {
  if (!slice?.loaded) return slice?.error ? "Unavailable" : "…";
  const broken = brokenHooks(slice.hooks).length;
  if (broken) return `${broken} to fix`;
  return slice.hooks.length ? String(slice.hooks.length) : "None";
}

// The reasons an event waits because its hook had no destination for it. A
// busy session or a full rate is not one: that destination is right.
const UNPLACED = new Set(["inbox", "no_session", "many_sessions", "session_unavailable", "owner_unavailable"]);

// followOffer decides whether a waiting event can also set where its hook
// sends the next ones. A hook that is broken now is offered with the switch
// on: nothing arrives through it, so there is no working choice to replace.
export function followOffer(event, hooks = []) {
  const hook = hooks.find((h) => h.name === event?.source);
  if (!hook || hook.problem === "invalid") return null;
  if (!hook.problem && (hook.target.kind === "owner" || !UNPLACED.has(event.pending_reason))) return null;
  return { hook, on: Boolean(hook.problem) };
}

// projectChoices: the folders moa already knows, for a project destination.
export function projectChoices(owners = [], sessions = []) {
  const paths = new Set([...owners.map((o) => o.root), ...sessions.map((s) => s.cwd)].filter(Boolean));
  return [...paths].sort((a, b) => baseName(a).localeCompare(baseName(b)) || a.localeCompare(b));
}

export function nameProblem(name, hooks = []) {
  const text = name.trim();
  if (!text) return "";
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(text) || text.length > 64) {
    return "Use letters, numbers, dots, dashes or underscores, without spaces.";
  }
  if (hooks.some((h) => h.name === text)) return "You already have a hook with this name.";
  return "";
}
