import { useEffect, useRef, useState } from "preact/hooks";
import { Play, RotateCcw, Send, Square } from "lucide-preact";
import { Field } from "../../primitives/Field/Field.jsx";
import { Sheet } from "../Sheet/Sheet.jsx";
import { Segmented } from "../Segmented/Segmented.jsx";
import { MicButton } from "../MicButton/MicButton.jsx";
import { useVoiceGesture } from "../../hooks/useVoiceGesture.js";
import { useCanTranscribe } from "../../hooks/useCanTranscribe.js";
import { addToast } from "../../data/notifications.js";
import { cwdLabel, quickShell, closeQuickShell } from "../../data/quick-shell.js";
import "./QuickShell.css";

const MODES = [
  { value: "command", label: "Command" },
  { value: "natural", label: "Ask" },
];

function useShellState(controller) {
  const [state, setState] = useState(controller.get());
  useEffect(() => {
    setState(controller.get());
    return controller.subscribe(setState);
  }, [controller]);
  return state;
}

export function StepView({ step }) {
  const failed = step.exitCode !== 0 || step.timedOut;
  return (
    <div class="qs-step">
      <div class="qs-cmd"><span class="qs-prompt" aria-hidden="true">$</span> {step.command}</div>
      {step.stdout && <pre class="qs-out" aria-label="stdout">{step.stdout}</pre>}
      {step.stderr && <pre class="qs-out is-err" aria-label="stderr">{step.stderr}</pre>}
      <div class="qs-meta">
        <span class={`qs-exit${failed ? " is-fail" : ""}`}>exit {step.exitCode}</span>
        {step.timedOut && <span class="qs-flag is-fail">timed out</span>}
        {step.truncated && <span class="qs-flag">output truncated</span>}
      </div>
    </div>
  );
}

export function EntryView({ entry }) {
  // In direct mode a step repeats the command, so the line above shows it only
  // while there is no step yet (running, or failed before running).
  const showText = entry.mode !== "command" || entry.steps.length === 0;
  return (
    <section class="qs-entry" aria-label={entry.text}>
      <div class="qs-ask">
        <span class="qs-ask-cwd zl-data">{cwdLabel(entry.cwd)}</span>
        {showText && <span class="qs-ask-text">{entry.mode === "command" ? `$ ${entry.text}` : entry.text}</span>}
      </div>
      {entry.steps.map((s, i) => <StepView key={i} step={s} />)}
      {entry.running && <div class="qs-running" role="status">Running…</div>}
      {entry.error && <div class="qs-error" role="alert">{entry.error}</div>}
    </section>
  );
}

// QuickShellPanel — the sheet's content. Mounted only while the sheet is open
// (Sheet unmounts it), and the controller forgets everything on close.
export function QuickShellPanel({ controller = quickShell }) {
  const s = useShellState(controller);
  const canTranscribe = useCanTranscribe();
  const fieldRef = useRef(null);
  const logRef = useRef(null);
  const natural = s.mode === "natural";
  const text = s.drafts[s.mode];

  const voice = useVoiceGesture({
    onTranscript: (t) => controller.insertTranscript(t),
    onError: (msg) => addToast({ title: "Voice input", detail: msg, type: "error" }),
  });

  useEffect(() => { fieldRef.current?.focus?.({ preventScroll: true }); }, [s.focusSeq, s.mode]);
  useEffect(() => {
    const el = logRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [s.entries]);

  const onKeyDown = (e) => {
    if (e.isComposing) return;
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      // A held Enter repeats: only a fresh press may run or send.
      if (!e.repeat) controller.submit();
    } else if (!natural && e.key === "ArrowUp") {
      e.preventDefault();
      controller.recall(-1);
    } else if (!natural && e.key === "ArrowDown") {
      e.preventDefault();
      controller.recall(1);
    }
  };

  const fieldProps = {
    inputRef: fieldRef,
    class: "qs-field",
    value: text,
    readOnly: s.busy,
    onInput: (e) => controller.setDraft(e.currentTarget.value),
    onKeyDown,
    "aria-label": natural ? "Ask in your own words" : "Command",
    placeholder: natural ? "Describe what you want to check" : "Command",
    autocapitalize: "off",
    autocomplete: "off",
    autocorrect: "off",
    spellcheck: false,
  };

  return (
    <div class="qs">
      <div class="qs-bar">
        <span class="qs-cwd zl-data" title={s.cwd || "Home"}>{cwdLabel(s.cwd)}</span>
        <Segmented
          disabled={s.busy}
          className="qs-modes"
          options={MODES}
          value={s.mode}
          onChange={(m) => controller.setMode(m)}
          aria-label="Mode"
        />
        <button
          type="button"
          class="qs-reset"
          onClick={() => controller.reset()}
          disabled={s.entries.length === 0 && !s.cwd}
          aria-label="Reset"
          title="Back to home, clear output"
        >
          <RotateCcw size={15} />
        </button>
      </div>
      <div class="qs-log" ref={logRef} aria-live="polite">
        {s.entries.length === 0
          ? <p class="qs-empty">{natural ? "Ask what you want to look at." : "Run a command in your home directory."}</p>
          : s.entries.map((e) => <EntryView key={e.id} entry={e} />)}
      </div>
      {s.note && <div class="qs-note" role="status">{s.note}</div>}
      <form
        class="qs-form"
        onSubmit={(e) => { e.preventDefault(); controller.submit(); }}
      >
        <Field as="textarea" mono size="lg" rows={Math.min(8, Math.max(natural ? 2 : 1, text.split("\n").length))} {...fieldProps} />
        {canTranscribe && voice.supported && <MicButton voice={voice} disabled={s.busy} />}
        {s.busy ? (
          <button type="button" class="qs-go" onClick={() => controller.stop()} aria-label="Stop">
            <Square size={15} />
          </button>
        ) : (
          <button type="submit" class="qs-go" disabled={!text.trim()} aria-label={natural ? "Send" : "Run"}>
            {natural ? <Send size={15} /> : <Play size={15} />}
            <span>{natural ? "Send" : "Run"}</span>
          </button>
        )}
      </form>
    </div>
  );
}

export function QuickShell({ open, onClose = closeQuickShell }) {
  return (
    <Sheet open={open} onClose={onClose} title="Quick terminal" class="qs-sheet">
      <QuickShellPanel />
    </Sheet>
  );
}
