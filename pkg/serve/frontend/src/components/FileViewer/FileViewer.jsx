import { useEffect, useRef, useState } from 'preact/hooks';
import { Download, Loader2, Maximize2, Minimize2 } from 'lucide-preact';
import { MediaView } from '../MediaView/MediaView.jsx';
import { Sheet } from '../Sheet/Sheet.jsx';
import { renderMarkdown } from '../../data/util/markdown.js';
import { downloadFile } from '../../data/util/file-download.js';
import { readCapped, previewRoute, probeImage, imageSrc, MAX_PREVIEW_SIZE, MAX_HIGHLIGHT_SIZE } from '../../data/util/file-preview.js';
import { buildHTMLSrcdoc, HTML_PREVIEW_SANDBOX, HTML_PREVIEW_VIEWPORT } from '../../data/util/html-preview.js';
import { previewKind, looksBinary, mediaKind } from '../../data/util/file-card.js';
import { usePinchZoom } from '../../hooks/usePinchZoom.js';
import './FileViewer.css';

// FileViewer — in-app preview of a send_file result (image/HTML/markdown/
// plain text), rendered inside the shared Sheet container. Fetches the file
// fresh (never trusts the possibly-stale size from send_file) and caps the
// read at MAX_PREVIEW_SIZE (text only; images load natively) so a large or rewritten-in-place file never blows
// up memory on mobile.
export function FileViewer({ open = true, name, mime, url, size, onClose }) {
  const [state, setState] = useState({ kind: 'loading' });
  const [downloading, setDownloading] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const { containerRef, contentRef, zoomed } = usePinchZoom();
  const probeCancelRef = useRef(null);

  // Scroll-lock only — closing (Escape, backdrop, X) belongs to the Sheet this
  // component renders into (components/Sheet/Sheet.jsx), not duplicated here.
  useEffect(() => {
    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      document.body.style.overflow = previousOverflow;
    };
  }, []);

  useEffect(() => {
    let cancelled = false;
    probeCancelRef.current?.();
    probeCancelRef.current = null;
    const kind = previewKind(name, mime);
    const route = previewRoute(kind);
    const openedAt = Date.now();
    if (route === 'media') {
      setState({ kind: 'media' });
      return undefined;
    }
    if (route === 'image') {
      // Images are decoded by the browser from the URL, not read into JS, so
      // the text cap does not apply. HEAD only runs on error to recover the
      // expired (404) message without adding a round trip on the happy path.
      setState({ kind: 'image', url: imageSrc(url, openedAt) });
      return () => {
        probeCancelRef.current?.();
        probeCancelRef.current = null;
      };
    }
    setState({ kind: 'loading' });
    if (size > MAX_PREVIEW_SIZE) {
      setState({ kind: 'too-large' });
      return undefined;
    }

    fetch(url).then(async (resp) => {
      if (!resp.ok) {
        throw Object.assign(new Error(`preview failed: ${resp.status}`), { status: resp.status });
      }
      // Enforce the cap against the *actual* response, not the (possibly stale)
      // size from send_file: the file on disk may have grown/been rewritten in
      // place since it was shared, so trusting old metadata would let a large
      // body through and blow up memory on mobile.
      const blob = await readCapped(resp, MAX_PREVIEW_SIZE);
      const text = await blob.text();
      if (cancelled) return;
      if (looksBinary(text)) {
        setState({ kind: 'binary' });
        return;
      }
      setState({ kind: 'document', srcdoc: buildSrcdoc(kind, text) });
    }).catch((error) => {
      if (cancelled) return;
      if (error?.tooLarge) setState({ kind: 'too-large' });
      else setState({ kind: error.status === 404 ? 'expired' : 'error' });
    });

    return () => { cancelled = true; };
  }, [name, mime, size, url]);

  const handleDownload = async () => {
    if (downloading) return;
    setDownloading(true);
    try {
      await downloadFile({ name, mime, url });
    } catch (error) {
      if (error?.name !== 'AbortError') console.error('FileViewer download failed:', error);
    } finally {
      setDownloading(false);
    }
  };

  const handleImageError = () => {
    probeCancelRef.current?.();
    let cancelled = false;
    probeCancelRef.current = () => { cancelled = true; };
    setState({ kind: 'loading' });
    probeImage(url).then(() => {
      if (!cancelled) setState({ kind: 'error' });
    }).catch((error) => {
      if (cancelled) return;
      setState({ kind: error?.status === 404 ? 'expired' : 'error' });
    });
  };

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title={name}
      ariaLabel={`Preview ${name}`}
      viewer
      class={`file-viewer-sheet${expanded ? ' is-expanded' : ''}`}
    >
      <div class="file-viewer-toolbar">
        <button
          class="file-viewer-action"
          onClick={() => setExpanded((v) => !v)}
          title={expanded ? 'Exit full screen' : 'View full screen'}
          aria-pressed={expanded}
        >
          {expanded ? <Minimize2 /> : <Maximize2 />}
          <span class="file-viewer-action-label">{expanded ? 'Exit' : 'Full screen'}</span>
        </button>
        <button class="file-viewer-action" onClick={handleDownload} disabled={downloading} title="Download or share">
          {downloading ? <Loader2 class="spin" /> : <Download />}
          <span class="file-viewer-action-label">Download</span>
        </button>
      </div>
      <div class="file-viewer-body">
        {state.kind === 'loading' && <div class="file-viewer-status"><Loader2 class="spin" /> Loading preview…</div>}
        {state.kind === 'media' && <MediaView kind={mediaKind(name, mime)} name={name} url={url} />}
        {state.kind === 'image' && (
          <div class={`file-viewer-image-wrap${zoomed ? ' is-zoomed' : ''}`} ref={containerRef}>
            <img src={state.url} alt={name} ref={contentRef} draggable={false} onError={handleImageError} />
          </div>
        )}
        {state.kind === 'document' && (
          <iframe class="file-viewer-frame" sandbox={HTML_PREVIEW_SANDBOX} srcdoc={state.srcdoc} referrerpolicy="no-referrer" title={name} />
        )}
        {state.kind === 'expired' && <StatusMessage>Link expired — ask the agent to resend it</StatusMessage>}
        {state.kind === 'too-large' && <StatusMessage>Too large to preview</StatusMessage>}
        {state.kind === 'binary' && <StatusMessage>Cannot preview (looks binary)</StatusMessage>}
        {state.kind === 'error' && <StatusMessage>Could not load the preview</StatusMessage>}
        {['expired', 'too-large', 'binary', 'error'].includes(state.kind) && (
          <button class="file-viewer-download-button" onClick={handleDownload} disabled={downloading}>
            {downloading ? <Loader2 class="spin" /> : <Download />} Download
          </button>
        )}
      </div>
    </Sheet>
  );
}

function StatusMessage({ children }) {
  return <div class="file-viewer-status file-viewer-error">{children}</div>;
}

function escapeHtml(text) {
  return text.replace(/[&<>"']/g, (char) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[char]));
}

export function buildSrcdoc(kind, content) {
  let body;
  if (kind === 'html') {
    // HTML previews intentionally support interactive, externally styled
    // mockups. The iframe still has an opaque sandboxed origin and cannot
    // access moa's DOM, cookies, or storage.
    return buildHTMLSrcdoc(content, iframeStyles);
  } else if (kind === 'markdown' && content.length <= MAX_HIGHLIGHT_SIZE) {
    body = `<article class="msg-assistant">${renderMarkdown(content)}</article>`;
  } else {
    // Avoid highlighting large mobile previews.
    body = `<pre class="plain-text">${escapeHtml(content)}</pre>`;
  }
  return `<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; img-src data:">${HTML_PREVIEW_VIEWPORT}<style>${iframeStyles}</style></head><body>${body}</body></html>`;
}

const iframeStyles = `
:root{color-scheme:light}*{box-sizing:border-box}body{background:#fff;color:#111;margin:16px;font-family:system-ui,-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;line-height:1.6;word-break:break-word}.msg-assistant{font-size:14px;max-width:100%}.msg-assistant p{margin:0 0 12px}.msg-assistant ul,.msg-assistant ol{padding-left:24px;margin:0 0 12px}.msg-assistant li{margin-bottom:4px}.msg-assistant blockquote{border-left:3px solid #8839ef;padding-left:14px;color:#555;margin:0 0 12px}.msg-assistant strong,.msg-assistant h1,.msg-assistant h2,.msg-assistant h3{color:#111}.msg-assistant h1,.msg-assistant h2,.msg-assistant h3{margin:18px 0 8px}.msg-assistant h1{font-size:20px}.msg-assistant h2{font-size:17px}.msg-assistant h3{font-size:15px}.msg-assistant h1:first-child,.msg-assistant h2:first-child,.msg-assistant h3:first-child{margin-top:0}.msg-assistant a{color:#c75d00}.msg-assistant code{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12.5px;background:#f1f1f1;padding:2px 5px;border-radius:4px}.msg-assistant pre,.plain-text{margin:10px 0;padding:12px;overflow:auto;background:#f5f5f5;border-radius:6px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12.5px;line-height:1.55;white-space:pre-wrap}.msg-assistant pre code{padding:0;background:none}.msg-assistant table{border-collapse:collapse;font-size:13px}.msg-assistant th,.msg-assistant td{border:1px solid #ccc;padding:6px 10px;text-align:left}.msg-assistant th{background:#eee}.md-table-wrap{overflow-x:auto;margin:10px 0}.code-block{margin:10px 0}.code-block-header{display:none}`;
