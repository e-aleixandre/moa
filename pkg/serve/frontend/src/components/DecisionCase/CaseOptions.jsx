import { useLayoutEffect, useRef } from "preact/hooks";
import { MicButton } from "../MicButton/MicButton.jsx";
import { useVoiceGesture } from "../../hooks/useVoiceGesture.js";
import { useCanTranscribe } from "../../hooks/useCanTranscribe.js";
import { keepUnits } from "../../data/decision-case.js";

export const LETTERS = "ABCDEFGHIJ";

function autosize(el) {
  if (!el) return;
  el.style.height = "auto";
  el.style.height = `${el.scrollHeight}px`;
}

// GrowingField — the one text field of a case: 16px, one line until it needs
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

// CaseOptions — the decision itself, the one raised surface of a case: every
// option with what follows from it, and the user's own words as the last one.
// Nothing is chosen until the user does it.
export function CaseOptions({ options, updated = [], choice, onChoose, own, onOwn, ownRef, disabled, onVoiceError }) {
  const ownChosen = !!choice?.own;
  return (
    <div class="dc-options" role="radiogroup" aria-label="Your decision">
      {options.map((o, i) => {
        const on = choice?.option === i;
        return (
          <button
            key={i}
            type="button"
            role="radio"
            aria-checked={on}
            aria-keyshortcuts={LETTERS[i]}
            class={`dc-option${on ? " is-on" : ""}`}
            data-option={i}
            disabled={disabled}
            onClick={() => onChoose({ option: i })}
          >
            <span class="dc-key" aria-hidden="true">{LETTERS[i]}</span>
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
        class={`dc-option is-own${ownChosen ? " is-on" : ""}`}
        data-option="own"
        onClick={(e) => { if (!disabled && !e.target.closest("button")) ownRef.current?.focus(); }}
      >
        <span class="dc-key" aria-hidden="true">{LETTERS[options.length]}</span>
        <GrowingField
          fieldRef={ownRef}
          value={own}
          disabled={disabled}
          placeholder="Something else…"
          label="Answer in your own words"
          onFocus={() => onChoose({ own: true })}
          onChange={(text) => { onOwn(text); onChoose({ own: true }); }}
          onVoiceError={onVoiceError}
        />
      </div>
    </div>
  );
}
