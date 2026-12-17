import { useEffect, useRef, useState } from "preact/hooks";
import { RotateCcw, Square, X } from "lucide-preact";
import { Field } from "../../primitives/Field/Field.jsx";
import { Sheet } from "../Sheet/Sheet.jsx";
import { MicButton } from "../MicButton/MicButton.jsx";
import { useVoiceGesture } from "../../hooks/useVoiceGesture.js";
import { useCanTranscribe } from "../../hooks/useCanTranscribe.js";
import { addToast } from "../../data/notifications.js";
import { cwdLabel, quickShell, closeQuickShell, typedRequest } from "../../data/quick-shell.js";
import "./QuickShell.css";

function useShellState(controller) {
  const [state, setState] = useState(controller.get());
  useEffect(() => {
    setState(controller.get());
    return controller.subscribe(setState);
  }, [controller]);
  return state;
}

function CommandLine({ cwd, command, running }) {
  return (
    <div class="qs-cmd">
      <span class="qs-path">{cwdLabel(cwd)}</span> <span class="qs-prompt">$</span> {command}
      {running && <span class="qs-running" role="status" aria-label="Running"><i /><i /><i /></span>}
    </div>
  );
}

function StepView({ step, cwd }) {
  return (
    <div class="qs-step">
      <CommandLine cwd={cwd} command={step.command} />
      {step.stdout && <pre class="qs-out" aria-label="stdout">{step.stdout}</pre>}
      {step.stderr && <pre class="qs-out is-err" aria-label="stderr">{step.stderr}</pre>}
      {step.exitCode !== 0 && <div class="qs-error">exit {step.exitCode}</div>}
      {step.timedOut && <div class="qs-error">timed out</div>}
      {step.truncated && <div class="qs-flag">output truncated</div>}
    </div>
  );
}

function EntryView({ entry }) {
  return (
    <section class="qs-entry">
      {entry.mode === "natural" ? <div class="qs-request">{entry.text}</div>
        : !entry.steps.length && !entry.live && <CommandLine cwd={entry.cwd} command={entry.text} />}
      {entry.steps.map((step, i) => <StepView key={i} step={step} cwd={entry.cwd} />)}
      {entry.live && <div class="qs-step"><CommandLine cwd={entry.cwd} command={entry.live.command} running /></div>}
      {entry.running && !entry.live && <div role="status">Running…</div>}
      {entry.error && <div class="qs-error" role="alert">{entry.error}</div>}
    </section>
  );
}

export function QuickShellPanel({ controller = quickShell, onClose }) {
  const s = useShellState(controller);
  const canTranscribe = useCanTranscribe();
  const fieldRef = useRef(null);
  const logRef = useRef(null);
  const panelRef = useRef(null);
  const lines = s.draft.split("\n").length;
  const voice = useVoiceGesture({
    onTranscript: (text) => controller.submitVoice(text),
    onError: (msg) => addToast({ title: "Voice input", detail: msg, type: "error" }),
  });
  const dictating = voice.recording || voice.transcribing;

  useEffect(() => {
    if (globalThis.matchMedia?.("(pointer: fine) and (min-width: 769px)").matches) {
      // Let the Sheet put focus inside its trap first.
      const frame = requestAnimationFrame(() => fieldRef.current?.focus({ preventScroll: true }));
      return () => cancelAnimationFrame(frame);
    }
  }, []);
  useEffect(() => {
    // iOS shrinks only the visual viewport when the user taps the prompt.
    const viewport = globalThis.visualViewport;
    if (!viewport) return;
    const sheet = panelRef.current.closest(".qs-sheet");
    if (!sheet) return;
    const sync = () => {
      if (viewport.scale !== 1) return;
      sheet.style.setProperty("--qs-height", `${viewport.height}px`);
      sheet.style.setProperty("--qs-top", `${viewport.offsetTop}px`);
    };
    sync();
    viewport.addEventListener("resize", sync);
    viewport.addEventListener("scroll", sync);
    return () => {
      viewport.removeEventListener("resize", sync);
      viewport.removeEventListener("scroll", sync);
    };
  }, []);
  useEffect(() => {
    const el = logRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [s.entries]);

  const onKeyDown = (e) => {
    if (e.isComposing || dictating) return;
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      // A held Enter must not confirm a proposal that just arrived.
      if (!e.repeat) controller.submit();
    } else if ((!s.draft || s.histPos >= 0) && (e.key === "ArrowUp" || e.key === "ArrowDown")) {
      e.preventDefault();
      controller.recall(e.key === "ArrowUp" ? -1 : 1);
    }
  };

  return (
    <div class="qs" ref={panelRef}>
      <header class="qs-bar">
        <h3>Quick terminal</h3>
        <span class="qs-cwd" title={s.cwd || "Home"}>{cwdLabel(s.cwd)}</span>
        <button type="button" class="qs-reset" aria-label="Reset" title="Back to home, clear output"
          disabled={dictating || (!s.entries.length && !s.cwd && !s.draft)} onClick={() => controller.reset()}>
          <RotateCcw size={16} />
        </button>
        <button type="button" class="zl-x" aria-label="Close" onClick={onClose}><X size={18} /></button>
      </header>
      <div class="qs-log" ref={logRef} role="log" aria-label="Terminal output">
        {s.entries.map((entry) => <EntryView key={entry.id} entry={entry} />)}
      </div>
      {s.pending && <div class="qs-note" role="status">{lines > 1
        ? `This command has ${lines} lines. Read all of them, then press Run.`
        : "Review the command, then press Run."}</div>}
      <form class="qs-form" onSubmit={(e) => { e.preventDefault(); if (!dictating) controller.submit(); }}>
        <Field as="textarea" mono size="lg" rows={Math.min(8, lines)} leading="$"
          inputRef={fieldRef} class="qs-field" value={s.draft} readOnly={s.busy || dictating}
          onInput={(e) => controller.setDraft(e.currentTarget.value)} onKeyDown={onKeyDown}
          aria-label="Command or request" placeholder="Ask or !command"
          autocapitalize="off" autocomplete="off" autocorrect="off" spellcheck={false} />
        {canTranscribe && voice.supported && <MicButton voice={voice} disabled={s.busy} idleTitle="Ask by voice" />}
        {s.busy ? (
          <button key="stop" type="button" class="qs-go" aria-label="Stop"
            onClick={(e) => { e.preventDefault(); controller.stop(); }}>
            <Square size={15} />
          </button>
        ) : (
          <button key="run" type="submit" class="qs-go" disabled={dictating || !typedRequest(s.draft).text}>Run</button>
        )}
      </form>
    </div>
  );
}

export function QuickShell({ open, onClose = closeQuickShell }) {
  return (
    <Sheet viewer open={open} onClose={onClose} ariaLabel="Quick terminal" class="qs-sheet">
      {open && <QuickShellPanel onClose={onClose} />}
    </Sheet>
  );
}
