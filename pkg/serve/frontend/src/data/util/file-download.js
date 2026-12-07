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

// saveFile always saves to disk and never opens a share sheet: what a
// "Download" action promises, even on a phone that could share.
export async function saveFile({ name, url }) {
  saveBlob(await fetchBlob(url), name);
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
