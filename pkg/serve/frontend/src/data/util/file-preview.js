// Preview limits live next to readCapped — the only thing that can enforce
// them against a real response — so the file viewer and the artifacts reader
// cap the same bytes instead of drifting apart.
export const MAX_PREVIEW_SIZE = 2 * 1024 * 1024;
export const MAX_HIGHLIGHT_SIZE = 150 * 1024;

export async function readCapped(resp, max) {
  const declared = Number(resp.headers.get('content-length'));
  if (declared && declared > max) throw Object.assign(new Error('too large'), { tooLarge: true });
  const type = resp.headers.get('content-type') || '';
  const reader = resp.body?.getReader?.();
  if (!reader) {
    const blob = await resp.blob();
    if (blob.size > max) throw Object.assign(new Error('too large'), { tooLarge: true });
    return blob;
  }
  const chunks = [];
  let total = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    total += value.length;
    if (total > max) {
      reader.cancel();
      throw Object.assign(new Error('too large'), { tooLarge: true });
    }
    chunks.push(value);
  }
  return new Blob(chunks, { type });
}

// previewRoute decides HOW a file is opened. Media and images are loaded by the
// browser from their URL (streamed or decoded natively, never held in JS), so
// the text read cap does not apply to them; only text, markdown and HTML are
// read into memory and capped.
export function previewRoute(kind) {
  if (kind === 'video' || kind === 'audio' || kind === 'pdf') return 'media';
  if (kind === 'image') return 'image';
  return 'text';
}

// probeImage is the cheap HEAD that lets an <img> keep the 404/410 messages a
// failed fetch used to give: an <img> onerror carries no status. It does NOT
// guarantee fresh bytes for the <img> that follows (the browser may reuse its
// in-memory image for the same URL): imageSrc makes the URL itself change.
export async function probeImage(url, fetchImpl = fetch) {
  const response = await fetchImpl(url, { method: 'HEAD', cache: 'no-store' });
  if (!response.ok) {
    throw Object.assign(new Error(`image failed: ${response.status}`), { status: response.status });
  }
}

// imageSrc versions the <img> URL so a republished file (same URL, new bytes)
// is never served from the browser's image cache. The server ignores the query.
export function imageSrc(url, version) {
  return `${url}${url.includes('?') ? '&' : '?'}v=${encodeURIComponent(version)}`;
}
