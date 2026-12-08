// The listener stays up once opened; closing the panel never takes it down
// (another device may be using it). Each browser reaches it through its own host,
// rather than reusing another device's saved address.

const REQUEST = { "Content-Type": "application/json", "X-Moa-Request": "1" };

// Same scheme and host as Moa, with the separately exposed preview port.
export function suggestPublicURL(location, port) {
  if (!location || !port) return "";
  const protocol = location.protocol === "https:" ? "https:" : "http:";
  const host = location.hostname;
  if (!host) return "";
  const bracketed = host.includes(":") && !host.startsWith("[") ? `[${host}]` : host;
  return `${protocol}//${bracketed}:${port}`;
}

// probe asks the backend to also dial the dev server (`target_reachable`);
// sessionId asks for the address last previewed from that session
// (`session_url`), which is stored on the server so every device shares it.
export async function fetchPreviewStatus(fetchImpl = fetch, { probe = false, sessionId = "" } = {}) {
  const query = new URLSearchParams();
  if (probe) query.set("probe", "1");
  if (sessionId) query.set("session_id", sessionId);
  const qs = query.toString();
  const response = await fetchImpl(qs ? `/api/preview/target?${qs}` : "/api/preview/target", { cache: "no-store", credentials: "same-origin" });
  if (!response.ok) throw new Error("preview status failed");
  return response.json();
}

// activatePreview opens the listener (if it is not already up) and points it at
// the dev server, in one request: there is no state where the port is open but
// nothing is being previewed.
export async function activatePreview(fetchImpl, { url, publicURL, port, parentOrigin, sessionId }) {
  const body = { url, parent_origin: parentOrigin };
  if (sessionId) body.session_id = sessionId;
  if (publicURL) body.public_url = publicURL;
  if (port) body.port = port;
  const response = await fetchImpl("/api/preview/target", {
    method: "PUT",
    headers: REQUEST,
    body: JSON.stringify(body),
    cache: "no-store",
    credentials: "same-origin",
  });
  if (!response.ok) {
    const detail = (await response.text().catch(() => "")).trim();
    throw new Error(detail || "The preview proxy could not be started.");
  }
  return response.json();
}

// An opaque no-CORS response is enough: the capability-protected listener
// answers even unauthenticated requests, while a closed or unexposed port fails.
export async function checkPreviewReachable(fetchImpl, publicURL, timeoutMs = 5000) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    await fetchImpl(publicURL, { mode: "no-cors", credentials: "omit", cache: "no-store", signal: controller.signal });
  } finally {
    clearTimeout(timer);
  }
}

// A machine listens on more than web servers (databases, agents, other tools),
// and the backend cannot tell which speak HTTP. The ports dev servers use come
// first, then anything with a known process, then the rest by port.
const DEV_PORTS = [[3000, 3999], [4000, 5999], [8000, 8999]];
const devRank = (s) => (DEV_PORTS.some(([lo, hi]) => s.port >= lo && s.port <= hi) ? 0 : s.process ? 1 : 2);
export function sortServers(list) {
  return [...list].sort((a, b) => devRank(a) - devRank(b) || a.port - b.port);
}

// fetchPreviewServers lists the local servers that are listening, so the panel
// can offer them instead of asking for an address. A backend that cannot list
// them (or an old one) answers with nothing to offer.
export async function fetchPreviewServers(fetchImpl = fetch) {
  try {
    const response = await fetchImpl("/api/preview/servers", { cache: "no-store", credentials: "same-origin" });
    if (!response.ok) return [];
    const body = await response.json();
    return Array.isArray(body?.servers) ? sortServers(body.servers.filter((s) => s && typeof s.url === "string" && s.url)) : [];
  } catch {
    return [];
  }
}

// INSPECTOR_NOTICE — shown when the inspector in the previewed page never
// answered. The old wording explained the mechanism ("add the inspector
// script"); what the user needs is the next action.
export const INSPECTOR_NOTICE = "Reload the preview. If the notice stays, open Preview options and check the app URL.";
