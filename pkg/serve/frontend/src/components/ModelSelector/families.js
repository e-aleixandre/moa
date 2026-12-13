import { supportsDaybreak } from "../Daybreak/daybreak-model.js";

const providers = {
  anthropic: "Anthropic",
  openai: "OpenAI",
  antigravity: "Antigravity",
  opencode: "OpenCode",
  xai: "xAI",
  meta: "Meta",
};
export const providerName = (id, label) => label || providers[id] || id;
export const familyName = (m) => (m.codename || m.name || m.id).replace(/ \(Antigravity\)$/, "");

// The catalog has no version column. Use the same residual name as the status
// strip, minus context size and access qualifiers. Keep variants like Flash
// Lite and Pro distinct even when their version numbers coincide.
export function version(m) {
  return (m.sub || "")
    .replace(/(?:^| · )[\d.]+[KM] ctx$/, "")
    .replace(/^Google AI Ultra plan · /i, "")
    .replace(/(?: · Antigravity| \(OpenCode\)| \(contributor, data shared\))$/i, "")
    .replace(/^default$/, "Default");
}

export function route(m) {
  if (m.route) return m.route;
  if (m.catalogId?.endsWith("-contributor")) return "Contributor · data shared";
  if (m.provider === "opencode" && /Google AI Ultra|^oc\.google\./i.test(`${m.catalogId} ${m.name}`))
    return "AI Ultra";
  return providerName(m.provider, m.providerName);
}

export function matchesSearch(m, query) {
  const compact = (s) => s.toLowerCase().replace(/[\s\-‑./_·]+/g, "");
  const fields = [
    m.id,
    m.name,
    m.codename,
    m.alias,
    m.provider,
    m.providerName,
    m.sub,
    route(m),
    supportsDaybreak(m) && "Daybreak",
  ]
    .filter(Boolean)
    .map(compact);
  return query
    .trim()
    .split(/\s+/)
    .every((word) => fields.some((field) => field.includes(compact(word))));
}

// Pin order defines family order. Only the drill-down is sorted; each release
// holds all of its access routes, not another copy of the version.
export function families(models) {
  const groups = new Map();
  for (const model of models) {
    const name = familyName(model);
    if (!groups.has(name)) groups.set(name, new Map());
    const releases = groups.get(name);
    const label = version(model);
    if (!releases.has(label)) releases.set(label, []);
    releases.get(label).push(model);
  }
  return Array.from(groups, ([name, releases]) => ({
    name,
    releases: [...releases.values()].sort(([a], [b]) =>
      version(b).localeCompare(version(a), "en", { numeric: true }),
    ),
  }));
}

// Store the exact spec (version AND provider) on this device. A removed route,
// a retired model or an inaccessible storage area must never break selection.
const memoryKey = (name) => `moa.modelFamily.${name}`;
export function remember(model) {
  try {
    localStorage.setItem(memoryKey(familyName(model)), model.id);
  } catch {
    /* storage disabled */
  }
}

export function preferred({ name, releases }, selected, blocked, catalog) {
  const items = releases.flat();
  let last;
  try {
    last = localStorage.getItem(memoryKey(name));
  } catch {
    /* storage disabled */
  }
  return (
    items.find((m) => m.id === selected) ||
    // Pins determine which families appear, not which remembered route can
    // be resumed. Provider pages still stay inside their own list.
    (catalog || items).find((m) => m.id === last && familyName(m) === name && !blocked(m)) ||
    items.find((m) => !blocked(m)) ||
    items[0]
  );
}
