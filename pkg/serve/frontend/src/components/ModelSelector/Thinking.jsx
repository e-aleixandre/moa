import { useRef, useState } from "preact/hooks";
import { addToast } from "../../data/notifications.js";
import { tap } from "../../data/haptics.js";

const MARKS_PER_STEP = 12;

// The slider and the picker's arrow shortcuts need the same position while
// configureSession is waiting for its PATCH. It updates the session before
// resolving. An earlier reply must not clear a newer selection.
export function useThinkingSelection(model, confirmed, onChange) {
  const [pending, setPending] = useState(null);
  const value = pending && pending.model === model ? pending.value : confirmed;
  const select = async (next) => {
    if (next === value || !onChange) return;
    const request = { model, value: next };
    setPending(request);
    try {
      await onChange(next);
    } catch (error) {
      addToast({ type: "error", title: "Could not change thinking", detail: error.message });
    } finally {
      setPending((current) => current === request ? null : current);
    }
  };
  return [value, select];
}

// Thinking — a detented slider. Touch/mouse scrubbing previews a level locally
// and ticks once per level change; onChange (the session write) fires only on
// release. Keyboard moves commit immediately: there is no gesture to release.
// `options` are {label, value}, already adjusted for the model.
export function Thinking({ options = [], value, onChange }) {
  const [preview, setPreview] = useState(-1);
  const drag = useRef(null);
  const last = useRef(-1);
  const count = options.length;
  const at = options.findIndex((o) => o.value === value);
  const active = preview >= 0 ? preview : at;
  if (count === 0) return null;

  const indexAt = (e) => {
    const box = e.currentTarget.getBoundingClientRect();
    if (!box.width) return Math.max(at, 0);
    return Math.max(0, Math.min(count - 1, Math.floor(((e.clientX - box.x) * count) / box.width)));
  };
  const reset = () => {
    drag.current = null;
    last.current = -1;
    setPreview(-1);
  };
  const scrub = (i) => {
    if (i !== last.current) {
      last.current = i;
      tap("select");
    }
    setPreview(i);
  };
  const commit = (i) => {
    if (i !== at) onChange?.(options[i].value);
  };

  const onKeyDown = (e) => {
    const from = at < 0 ? 0 : at;
    let to = from;
    if (e.key === "ArrowLeft" || e.key === "ArrowDown") to = Math.max(0, from - 1);
    else if (e.key === "ArrowRight" || e.key === "ArrowUp") to = Math.min(count - 1, from + 1);
    else if (e.key === "Home") to = 0;
    else if (e.key === "End") to = count - 1;
    else return;
    e.preventDefault();
    if (to !== at) tap("select");
    commit(to);
    e.currentTarget.querySelectorAll?.('[role="radio"]')[to]?.focus?.();
  };

  return (
    <div
      class="effort"
      role="radiogroup"
      aria-label="Thinking level"
      style={{ "--n": count, "--step": Math.max(active, 0), touchAction: "none" }}
      onKeyDown={onKeyDown}
      // The sheet's drag-to-dismiss listens for touches bubbling up; a scrub
      // here must never start it.
      onTouchStart={(e) => e.stopPropagation()}
      onTouchMove={(e) => e.stopPropagation()}
      onPointerDown={(e) => {
        if (e.button !== 0 || e.isPrimary === false) return;
        drag.current = e.pointerId;
        last.current = at;
        e.currentTarget.setPointerCapture?.(e.pointerId);
        scrub(indexAt(e));
      }}
      onPointerMove={(e) => {
        if (drag.current === e.pointerId) scrub(indexAt(e));
      }}
      onPointerUp={(e) => {
        if (drag.current !== e.pointerId) return;
        const i = indexAt(e);
        scrub(i);
        reset();
        commit(i);
      }}
      onPointerCancel={reset}
      onLostPointerCapture={reset}
    >
      <div class="ruler" aria-hidden="true">
        {Array.from({ length: count * MARKS_PER_STEP + 1 }, (_, i) => (
          <i
            key={i}
            class={(i % MARKS_PER_STEP === MARKS_PER_STEP / 2 ? "major " : "") + (i <= active * MARKS_PER_STEP + MARKS_PER_STEP / 2 ? "lit" : "")}
          />
        ))}
      </div>
      <div class="cursor" />
      {options.map((o, i) => (
        <button
          key={o.value}
          type="button"
          role="radio"
          tabIndex={(at < 0 ? i === 0 : at === i) ? 0 : -1}
          aria-checked={at === i}
          class={active === i ? "active" : ""}
          onClick={(e) => {
            if (e.detail === 0 && i !== at) {
              tap("select");
              commit(i);
            }
          }}
        >
          {o.label}
        </button>
      ))}
    </div>
  );
}
