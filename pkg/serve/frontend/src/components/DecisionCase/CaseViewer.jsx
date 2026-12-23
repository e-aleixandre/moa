import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { ChevronLeft, ChevronRight, X } from "lucide-preact";
import { Sheet } from "../Sheet/Sheet.jsx";
import { MOTION, prefersReducedMotion } from "../../hooks/motion.js";
import { usePinchZoom } from "../../hooks/usePinchZoom.js";
import { useSheetDismiss } from "../../hooks/useSheetDismiss.js";
import { buildHTMLSrcdoc, HTML_PREVIEW_SANDBOX } from "../../data/util/html-preview.js";
import { keepUnits } from "../../data/decision-case.js";
import "./CaseViewer.css";

// travel — the picture grows out of its thumbnail and goes back into it: the
// transform that lays `img` (drawn whole in the viewer) over `from`.
function travel(img, from) {
  const to = img?.getBoundingClientRect();
  const at = from?.isConnected ? from.getBoundingClientRect() : null;
  if (!to?.width || !at?.width || at.bottom < 0 || at.top > window.innerHeight || at.right < 0 || at.left > window.innerWidth) return null;
  const scale = at.width / to.width;
  const dx = at.left + at.width / 2 - (to.left + to.width / 2);
  const dy = at.top + at.height / 2 - (to.top + to.height / 2);
  return `translate(${dx}px, ${dy}px) scale(${scale})`;
}

function Slide({ image, onZoom, imgRef }) {
  const { containerRef, contentRef, zoomed } = usePinchZoom();
  const [failed, setFailed] = useState(false);
  useEffect(() => { onZoom(zoomed); }, [zoomed]);
  return (
    <div class={`dcv-slide${zoomed ? " is-zoomed" : ""}`} ref={containerRef}>
      {failed
        ? <p class="dcv-failed">Couldn't load this image.</p>
        : <img src={image.url} alt={image.name} draggable={false} ref={(el) => { contentRef(el); imgRef(el); }} onError={() => setFailed(true)} />}
    </div>
  );
}

function ImageStage({ images, index, onIndex, origin, onClose, closeRef }) {
  const track = useRef(null);
  const imgs = useRef([]);
  const [zoomed, setZoomed] = useState(false);
  const frame = useRef(null);
  // Dragging the picture down puts it away; zoomed in, the finger is panning.
  const { sheetRef, veilRef, dragging, dragBind } = useSheetDismiss({ onClose });
  const own = (handlers) => Object.fromEntries(Object.entries(handlers).map(([k, fn]) => [k, (e) => { e.stopPropagation(); if (!zoomed) fn(e); }]));

  useLayoutEffect(() => {
    const el = track.current;
    el.scrollLeft = index * el.clientWidth;
    const img = imgs.current[index];
    if (prefersReducedMotion() || !img) return;
    const play = () => {
      const from = travel(img, origin(index));
      if (from) img.animate([{ transform: from }, { transform: "none" }], { duration: MOTION.base, easing: MOTION.ease });
    };
    if (img.complete) play();
  }, []);

  // The way out, asked for by ✕, Escape or a press outside the picture.
  closeRef.current = (done) => {
    const img = imgs.current[index];
    const to = !zoomed && !prefersReducedMotion() && travel(img, origin(index));
    if (!to) { done(); return; }
    frame.current.classList.add("is-closing");
    const run = img.animate([{ transform: "none" }, { transform: to }], { duration: MOTION.exitBase, easing: MOTION.ease, fill: "forwards" });
    run.onfinish = done;
    run.oncancel = done;
  };

  const go = (step) => {
    const next = Math.max(0, Math.min(images.length - 1, index + step));
    const el = track.current;
    el.scrollTo({ left: next * el.clientWidth, behavior: prefersReducedMotion() ? "auto" : "smooth" });
  };
  const goRef = useRef(go);
  goRef.current = go;
  useEffect(() => {
    const onKey = (e) => {
      if (e.key !== "ArrowRight" && e.key !== "ArrowLeft") return;
      e.preventDefault();
      goRef.current(e.key === "ArrowRight" ? 1 : -1);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);
  useEffect(() => {
    const keep = () => { const el = track.current; if (el) el.scrollLeft = index * el.clientWidth; };
    window.addEventListener("resize", keep);
    return () => window.removeEventListener("resize", keep);
  }, [index]);

  const image = images[index];
  return (
    <div class={`dcv-images${dragging ? " is-dragging" : ""}`} ref={frame}>
      <div class="dcv-bg" ref={veilRef} />
      <div
        class={`dcv-track${zoomed ? " is-zoomed" : ""}`}
        ref={(el) => { track.current = el; sheetRef.current = el; }}
        onScroll={(e) => {
          const el = e.currentTarget;
          const i = Math.round(el.scrollLeft / Math.max(1, el.clientWidth));
          if (i !== index && images[i]) onIndex(i);
        }}
        {...own(dragBind)}
      >
        {images.map((img, i) => (
          <Slide key={img.url} image={img} imgRef={(el) => { imgs.current[i] = el; }} onZoom={(z) => { if (i === index) setZoomed(z); }} />
        ))}
      </div>
      <p class="dcv-caption" key={index}>
        <strong>{image.name}</strong>
        {image.caption && <span>{keepUnits(image.caption)}</span>}
      </p>
      {images.length > 1 && (
        <>
          <button type="button" class="dcv-step is-prev" aria-label="Previous image" disabled={index === 0} onClick={() => go(-1)}><ChevronLeft size={20} aria-hidden="true" /></button>
          <button type="button" class="dcv-step is-next" aria-label="Next image" disabled={index === images.length - 1} onClick={() => go(1)}><ChevronRight size={20} aria-hidden="true" /></button>
        </>
      )}
    </div>
  );
}

// PageStage — an HTML page of the case. The server only hands it over as a
// download; it runs here, in the same isolated frame as any HTML preview.
function PageStage({ page }) {
  const [html, setHtml] = useState(null);
  const [failed, setFailed] = useState(false);
  const [ready, setReady] = useState(false);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let on = true;
    setFailed(false);
    fetch(page.url).then((res) => (res.ok ? res.text() : Promise.reject(new Error(String(res.status)))))
      .then((text) => { if (on) setHtml(text); }, () => { if (on) setFailed(true); });
    return () => { on = false; };
  }, [page.url, attempt]);
  if (failed) {
    return (
      <div class="dcv-page is-failed" role="alert">
        <p class="dcv-failed">Couldn't load this page.</p>
        <button type="button" class="dc-btn" onClick={() => setAttempt(attempt + 1)}>Try again</button>
      </div>
    );
  }
  return (
    <div class={`dcv-page${ready ? " is-ready" : ""}`}>
      {html !== null && <iframe sandbox={HTML_PREVIEW_SANDBOX} referrerpolicy="no-referrer" srcdoc={buildHTMLSrcdoc(html, "")} title={page.title} onLoad={() => setReady(true)} />}
    </div>
  );
}

// CaseViewer — the material of a case at full size: the images as a strip to
// swipe, or a page. A viewer, so on the phone it closes by dragging down; and
// a full page, so the sheet it may be opened from stays under it: a picture
// travels out of its thumbnail and back.
// `view` is { attachment, index } or null; `origin(i)` finds the
// thumbnail a picture came from.
export function CaseViewer({ view, origin, onIndex, onClose }) {
  const last = useRef(null);
  if (view) last.current = view;
  const shown = view || last.current;
  const wayOut = useRef(null);
  const closing = useRef(false);
  useEffect(() => { closing.current = false; }, [!!view]);
  if (!shown) return null;
  const { attachment, index } = shown;
  const images = attachment.kind === "images" ? attachment.images : null;
  const close = () => {
    if (closing.current) return;
    closing.current = true;
    if (images && wayOut.current) wayOut.current(onClose);
    else onClose();
  };
  return (
    <Sheet open={!!view} onClose={close} viewer page class={`dcv is-${attachment.kind}`} ariaLabel={attachment.title}>
      <div class="dcv-head">
        <span class="dcv-title">{images ? `${index + 1} of ${images.length}` : keepUnits(attachment.title)}</span>
        <button type="button" class="dcv-x" aria-label="Close" onClick={close}><X size={18} aria-hidden="true" /></button>
      </div>
      {images
        ? <ImageStage images={images} index={index} onIndex={onIndex} origin={origin} onClose={onClose} closeRef={wayOut} />
        : <PageStage page={attachment} />}
    </Sheet>
  );
}
