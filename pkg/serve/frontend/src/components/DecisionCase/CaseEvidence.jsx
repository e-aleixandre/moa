import { useState } from "preact/hooks";
import { AppWindow, ChevronRight, Columns2, Images, ListChecks, Maximize2, RotateCw } from "lucide-preact";
import { keepUnits } from "../../data/decision-case.js";

// Fold — one line that opens in place. The row says what is inside; opening
// it only fades the content in, it never animates the height of text.
function Fold({ icon: Icon, title, meta, children, testid }) {
  const [open, setOpen] = useState(false);
  return (
    <div class={`dc-fold${open ? " is-open" : ""}`} data-fold={testid}>
      <button type="button" class="dc-row" aria-expanded={open} onClick={() => setOpen(!open)}>
        <Icon size={18} class="dc-row-ico" aria-hidden="true" />
        <span class="dc-row-t">{title}</span>
        <span class="dc-row-meta">{meta}</span>
        <ChevronRight size={16} class="dc-row-chev" aria-hidden="true" />
      </button>
      {open && <div class="dc-fold-body">{children}</div>}
    </div>
  );
}

function Facts({ facts }) {
  return (
    <ul class="dc-facts">
      {facts.map((f, i) => (
        <li key={i}>
          <span class="dc-fact">{keepUnits(f.text)}</span>
          {f.source && <span class="dc-source">{f.source}</span>}
        </li>
      ))}
    </ul>
  );
}

// Comparison — two or three alternatives, criterion by criterion. Narrow, the
// criterion takes its own line so each value has the width to be read; wide,
// it is the first column of a plain table (container query in the sheet).
export function Comparison({ columns, rows }) {
  return (
    <div class="dc-cmp" role="table" style={{ "--dc-cols": columns.length }}>
      <div class="dc-cmp-row is-head" role="row">
        <span class="dc-cmp-label" role="columnheader"><span class="dc-sr">Criterion</span></span>
        {columns.map((c) => <span key={c} class="dc-cmp-v" role="columnheader">{c}</span>)}
      </div>
      {rows.map((r) => (
        <div class="dc-cmp-row" role="row" key={r.label}>
          <span class="dc-cmp-label" role="rowheader">{keepUnits(r.label)}</span>
          {r.values.map((v, i) => (
            <span key={i} class={`dc-cmp-v${r.best === i ? " is-best" : ""}`} role="cell">
              {keepUnits(v)}{r.best === i && <span class="dc-sr"> (better)</span>}
            </span>
          ))}
        </div>
      ))}
    </div>
  );
}

// Picture — an image that holds its place while it loads and says so when it
// cannot, with a way to try again.
export function Picture({ image, onOpen, index }) {
  const [state, setState] = useState("loading");
  const [attempt, setAttempt] = useState(0);
  const src = attempt ? `${image.url}${image.url.includes("?") ? "&" : "?"}retry=${attempt}` : image.url;
  if (state === "failed") {
    return (
      <button type="button" class="dc-shot is-failed" onClick={() => { setAttempt(attempt + 1); setState("loading"); }}>
        <span class="dc-shot-frame"><RotateCw size={18} aria-hidden="true" /><span>Couldn't load. Try again</span></span>
        <span class="dc-shot-name">{image.name}</span>
      </button>
    );
  }
  return (
    <button type="button" class={`dc-shot is-${state}`} data-shot={index} aria-label={`Open ${image.name}`} onClick={(e) => onOpen(e.currentTarget.querySelector("img"))}>
      <span class="dc-shot-frame">
        <img src={src} alt="" draggable={false} onLoad={() => setState("ready")} onError={() => setState("failed")} />
      </span>
      <span class="dc-shot-name">{image.name}</span>
    </button>
  );
}

function plural(n, one) { return `${n} ${one}${n === 1 ? "" : "s"}`; }

// CaseEvidence — what was checked and the material, one line each. A page
// (HTML) has nothing worth showing small, so its line opens it full screen.
export function CaseEvidence({ facts, attachments, onView }) {
  if (!facts.length && !attachments.length) return null;
  return (
    <section class="dc-evidence" aria-label="Evidence">
      {facts.length > 0 && (
        <Fold icon={ListChecks} title="What was checked" meta={plural(facts.length, "fact")} testid="facts">
          <Facts facts={facts} />
        </Fold>
      )}
      {attachments.map((a) => {
        if (a.kind === "images") {
          return (
            <Fold key={a.id} icon={Images} title={keepUnits(a.title)} meta={plural(a.images.length, "image")} testid="images">
              <div class="dc-shots">
                {a.images.map((image, i) => <Picture key={image.url} image={image} index={i} onOpen={(img) => onView(a, i, img)} />)}
              </div>
            </Fold>
          );
        }
        if (a.kind === "comparison") {
          return (
            <Fold key={a.id} icon={Columns2} title={keepUnits(a.title)} meta="Table" testid="comparison">
              <Comparison columns={a.columns} rows={a.rows} />
              {a.note && <p class="dc-note">{keepUnits(a.note)}</p>}
            </Fold>
          );
        }
        return (
          <button key={a.id} type="button" class="dc-row dc-row-page" data-fold="page" onClick={() => onView(a, 0, null)}>
            <AppWindow size={18} class="dc-row-ico" aria-hidden="true" />
            <span class="dc-row-t">{keepUnits(a.title)}</span>
            <span class="dc-row-meta">Page</span>
            <Maximize2 size={14} class="dc-row-chev" aria-hidden="true" />
          </button>
        );
      })}
    </section>
  );
}
