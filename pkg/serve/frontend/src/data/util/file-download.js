async function fetchBlob(url) {
  const resp = await fetch(url);
  if (!resp.ok) throw new Error(`download failed: ${resp.status}`);
  return resp.blob();
}

// Blob URL + anchor, so standalone PWAs do not navigate away to the browser's
// full-screen download view.
function saveBlob(blob, name) {
  const blobUrl = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = blobUrl;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(blobUrl), 30000);
}

// downloadHref — the file URL asking the server for `attachment` even for an
// image (?download=1, pkg/serve/sendfile.go), so a plain link saves it.
export function downloadHref(url) {
  return `${url}${url.includes('?') ? '&' : '?'}download=1`;
}

// iOS webviews (Safari, the Capacitor app) ignore <a download> on same-origin
// links or navigate away from the app; there the share sheet is the way to
// "Save to Files". Android webviews hand a download link to the system
// DownloadManager, and desktop browsers save it directly.
function isIOS() {
  if (typeof navigator === 'undefined') return false;
  return /iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
}

// saveFile is what a "Download" action promises: the file ends up on disk.
//   web desktop / Android: a direct HTTP link with download=1 (no blob copy,
//     so large files stream and nothing depends on blob: URL support)
//   iOS (Safari, installed PWA, native app): the share sheet when it can carry
//     the file, since <a download> does not save there; else the same link.
export async function saveFile({ name, mime, url }) {
  if (isIOS() && canShareFiles()) {
    await shareFile({ name, mime, url });
    return;
  }
  const a = document.createElement('a');
  a.href = downloadHref(url);
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
}

// shareFile hands the file to the native share sheet when the browser can
// share files, and saves it otherwise.
export async function shareFile({ name, mime, url }) {
  const blob = await fetchBlob(url);
  const file = new File([blob], name, { type: mime || blob.type });
  if (navigator.canShare && navigator.canShare({ files: [file] })) {
    try {
      await navigator.share({ files: [file] });
      return;
    } catch (error) {
      // An AbortError means the user dismissed the share sheet, which should
      // not silently turn into a download. Some installed mobile PWAs instead
      // reject an unavailable share sheet with NotAllowedError; fall through
      // to the normal blob download in that case.
      if (error?.name === 'AbortError') throw error;
    }
  }
  saveBlob(blob, name);
}

// downloadFile is the file card's action: share sheet on supported mobile
// browsers, blob download elsewhere.
export const downloadFile = shareFile;

// canShareFiles — whether Share would open a native sheet. The reader hides
// its Share button otherwise: there Download already does the job.
export function canShareFiles() {
  return typeof navigator !== 'undefined' && typeof navigator.canShare === 'function'
    && typeof navigator.share === 'function'
    && navigator.canShare({ files: [new File([''], 'x.txt', { type: 'text/plain' })] });
}
