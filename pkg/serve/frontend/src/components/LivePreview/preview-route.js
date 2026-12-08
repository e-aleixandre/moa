// preview-route.js — the page the app is showing, as the address bar says it.
// The inspector reports `pathname + search`; the proxy origin is the frame's.

// routeOf — a reported route, or "" when it is not a plain same-origin path.
export function routeOf(path) {
  if (typeof path !== "string" || !path.startsWith("/") || path.startsWith("//")) return "";
  return path.length > 2000 ? "" : path;
}

// routeURL — the proxied address of `route` under the frame's origin. Anything
// that would leave that origin is refused (returns ""), so a typed
// "//evil.test" or a full URL can never point the frame elsewhere.
export function routeURL(frameURL, route) {
  if (!frameURL) return "";
  let base;
  try {
    base = new URL(frameURL);
  } catch {
    return "";
  }
  const text = String(route || "").trim();
  const path = text === "" ? "/" : text.startsWith("/") ? text : `/${text}`;
  if (path.startsWith("//")) return "";
  try {
    const next = new URL(path, base.origin);
    return next.origin === base.origin ? next.href : "";
  } catch {
    return "";
  }
}

// cleanFrameURL — the proxied start page without the one-hop capability: a
// second tab or a remount must not replay a token that was already spent (the
// cookies it set are what carry the session).
export function cleanFrameURL(frameURL) {
  try {
    const url = new URL(frameURL);
    url.searchParams.delete("preview_token");
    return url.href;
  } catch {
    return frameURL || "";
  }
}
