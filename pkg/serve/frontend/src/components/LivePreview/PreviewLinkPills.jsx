import { Globe } from "lucide-preact";
import { findLocalURLs } from "../../data/util/local-urls.js";
import { displayURL } from "./PreviewSetup.jsx";
import "./LivePreview.css";

// PreviewLinkPills — under a turn that mentions a local dev server, one tap
// opens it in Live Preview. `onOpen(url)` is the chat's way in
// (openLivePreview); nothing is rendered when the text names no local address.
export function PreviewLinkPills({ text, onOpen }) {
  const urls = findLocalURLs(text);
  if (urls.length === 0 || !onOpen) return null;
  return (
    <div class="lp-link-pills">
      {urls.map((url) => (
        <button key={url} type="button" class="lp-link-pill" onClick={() => onOpen(url)} title={`Open ${displayURL(url)} in Live Preview`}>
          <Globe size={14} aria-hidden="true" />
          Open in Live Preview
          <span class="lp-link-pill-url">{displayURL(url)}</span>
        </button>
      ))}
    </div>
  );
}
