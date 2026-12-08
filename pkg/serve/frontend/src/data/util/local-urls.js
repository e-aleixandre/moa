// local-urls.js — the dev-server addresses a chat message mentions, so the
// turn can offer to open one in Live Preview with a single tap.

const LOCAL = /\bhttps?:\/\/(?:localhost|127\.0\.0\.1|\[::1\]):(\d{2,5})(?:\/[^\s<>"'`)\]]*)?/gi;

// Sentence punctuation that follows an address but is not part of it.
const TRAILING = /[.,;:!?'"*_]+$/;

// findLocalURLs — distinct local addresses in the order they appear, at most
// `limit`. Only a port makes it a dev server; a bare "localhost" is prose.
export function findLocalURLs(text, limit = 2) {
  if (typeof text !== "string" || !text.includes(":")) return [];
  const seen = new Set();
  const out = [];
  for (const match of text.matchAll(LOCAL)) {
    const url = match[0].replace(TRAILING, "");
    const port = Number(match[1]);
    if (!(port >= 1 && port <= 65535) || seen.has(url)) continue;
    seen.add(url);
    out.push(url);
    if (out.length >= limit) break;
  }
  return out;
}
