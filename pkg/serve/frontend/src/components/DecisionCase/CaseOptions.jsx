import { useLayoutEffect, useRef } from "preact/hooks";
import { Check } from "lucide-preact";
import { MicButton } from "../MicButton/MicButton.jsx";
import { useVoiceGesture } from "../../hooks/useVoiceGesture.js";
import { useCanTranscribe } from "../../hooks/useCanTranscribe.js";
import { keepUnits, ownCounts } from "../../data/decision-case.js";

export const LETTERS = "ABCDEFGHIJKLMNOPQRSTUVWXYZ";

function autosize(el) {
  if (!el) return;
  el.style.height = "auto";
  el.style.height = `${el.scrollHeight}px`;
}

// GrowingField — the one text field of a question: 16px, one line until it needs
// more, with the composer's mic beside it where the server can transcribe.
export function GrowingField({ value, onChange, placeholder, label, disabled, maxLength, fieldRef, onFocus, onKeyDown, onVoiceError, children }) {
  const own = useRef(null);
  const latest = useRef(value);
  latest.current = value;
  const set = (el) => { own.current = el; if (fieldRef) fieldRef.current = el; };
  useLayoutEffect(() => autosize(own.current), [value]);
  const canTranscribe = useCanTranscribe();
  const voice = useVoiceGesture({
    onTranscript: (text) => onChange([latest.current.trim(), text.trim()].filter(Boolean).join(" ")),
    onError: onVoiceError,
  });
  const mic = canTranscribe && voice.supported && (!value.trim() || !children || voice.recording || voice.transcribing);
  return (
    <>
      <textarea
        ref={set}
        class="dc-field"
        rows={1}
        placeholder={placeholder}
        aria-label={label || placeholder}
        disabled={disabled}
        maxLength={maxLength}
        value={value}
        onFocus={onFocus}
        onKeyDown={onKeyDown}
        onInput={(e) => onChange(e.currentTarget.value)}
      />
      {mic ? <MicButton voice={voice} disabled={disabled} /> : children}
    </>
  );
}

// CaseOptions — the answer itself, the one raised surface of a question: every
// option with what follows from it, and the user's own words as the last one.
// Nothing is chosen until the user does it, and passing through the field with
// Tab is not choosing it. Where several fit, the letter of each one chosen
// becomes a tick. Without options only the field is left.
export function CaseOptions({ q, updated = [], choice, onPick, onPickOwn, onOwnFocus, own, onOwn, ownRef, disabled, onVoiceError }) {
  const alone = q.options.length === 0;
  const ownChosen = !alone && ownCounts(q, choice, own);
  const mark = (i, on) => <span class="dc-key" aria-hidden="true">{q.multiple && on ? <Check size={14} strokeWidth={2.6} /> : LETTERS[i]}</span>;
  return (
    <>
      {q.multiple && !alone && <p class="dc-hint">Choose one or more.</p>}
      <div class="dc-options" role={q.multiple || alone ? "group" : "radiogroup"} aria-label={q.question}>
        {q.options.map((o, i) => {
          const on = choice.picks.includes(i);
          return (
            <button
              key={i}
              type="button"
              role={q.multiple ? "checkbox" : "radio"}
              aria-checked={on}
              aria-keyshortcuts={LETTERS[i]}
              class={`dc-option${on ? " is-on" : ""}`}
              data-option={i}
              disabled={disabled}
              onClick={() => onPick(i)}
            >
              {mark(i, on)}
              <span class="dc-option-main">
                <span class="dc-option-label">{keepUnits(o.label)}{o.recommended && <span class="dc-rec">Recommended</span>}</span>
                {updated.includes(i) && <span class="dc-updated">Updated just now</span>}
                {o.consequence && <span class="dc-option-then">{keepUnits(o.consequence)}</span>}
                {o.recommended && o.why && <span class="dc-option-why">{keepUnits(o.why)}</span>}
              </span>
            </button>
          );
        })}
        <div
          class={`dc-option is-own${ownChosen ? " is-on" : ""}${alone ? " is-alone" : ""}`}
          data-option="own"
          onClick={(e) => { if (!disabled && !e.target.closest("button")) onPickOwn(); }}
        >
          {!alone && mark(q.options.length, ownChosen)}
          <GrowingField
            fieldRef={ownRef}
            value={own}
            disabled={disabled}
            placeholder={alone ? "Write your answer…" : "Something else…"}
            label={alone ? q.question : "Answer in your own words"}
            onFocus={onOwnFocus}
            onChange={onOwn}
            onVoiceError={onVoiceError}
          />
        </div>
      </div>
    </>
  );
}
