import { useLayoutEffect, useRef } from 'preact/hooks';
import { ArrowUp, Check, X } from 'lucide-preact';
import { prefersReducedMotion } from '../../hooks/motion.js';
import { prepareLevelContext, startLevelLoop } from './aurora-wash.js';

// Write at 55 CSS px/s. Keep only the visible pressure samples; the sound
// already written stays still until the nib reaches the right margin.
function inkWriter(svg, start) {
  const samples = [];
  return (level, now) => {
    const stop = Math.max(0, now - start) * 0.055;
    const past = stop - svg.clientWidth + 13;
    const origin = Math.abs(past) < 10 ? (past + 10) ** 2 / 40 : Math.max(0, past);
    // A suspended tab has no samples. Don't extrapolate a single syllable
    // over the entire gap when it becomes visible again.
    const last = samples.at(-1);
    if (last && stop - last.x > 10) samples.push({ x: last.x + 2, level: 0 }, { x: stop - 2, level: 0 });
    samples.push({ x: stop, level });
    while (samples.length > 1 && samples[1].x < origin) samples.shift();
    let d = '';
    for (let x = Math.ceil(origin), i = 0; x <= stop; x++) {
      while (i + 1 < samples.length && samples[i + 1].x <= x) i++;
      const a = samples[i], b = samples[i + 1] || a;
      const mix = b === a ? 0 : Math.max(0, (x - a.x) / (b.x - a.x));
      const pressure = (a.level + (b.level - a.level) * mix) * Math.min(1, (stop - x) / 3);
      const ripple = Math.sin(x * .98 + .72 * Math.sin(x * .255));
      const y = 17 + pressure * (13.7 * ripple + .94 * Math.sin(x * .5));
      d += `${d ? 'L' : 'M'}${x},${y.toFixed(1)}`;
    }
    svg.style.setProperty('--fade', Math.min(20, origin * 2) + 'px');
    svg.firstElementChild.setAttribute('d', d);
    svg.firstElementChild.setAttribute('transform', `translate(${-origin})`);
    svg.lastElementChild.setAttribute('x1', stop - origin + 5);
    svg.lastElementChild.setAttribute('x2', stop - origin + 5);
  };
}

export function prepareDictationMeter() {
  return prefersReducedMotion() ? null : prepareLevelContext();
}

// Start only when MediaRecorder owns a stream, not while asking permission.
export function startDictation(svg, clock, getStream, meter, env) {
  const time = env || globalThis;
  clock.textContent = '0:00';
  const start = time.performance.now();
  const timer = time.setInterval(() => {
    const seconds = Math.floor((time.performance.now() - start) / 1000);
    clock.textContent = `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`;
  }, 1000);
  const stop = meter && startLevelLoop(svg, {
    getStream, context: meter.context, paint: inkWriter(svg, start), attack: .016, release: .043,
    env,
  });
  return () => {
    time.clearInterval(timer);
    if (stop) stop();
  };
}

// LiveDraft — what the field shows while dictating with a live preview: the
// draft as it was when recording began, with the words heard so far at the
// caret, provisional (dimmed, with a cursor) until the final transcription of
// the whole recording replaces them.
export function LiveDraft({ anchor, text }) {
  const value = anchor?.value || '';
  const before = value.slice(0, anchor?.start ?? value.length);
  const after = value.slice(anchor?.end ?? value.length);
  const lead = before && !/\s$/.test(before) ? ' ' : '';
  const trail = after && !/^\s/.test(after) ? ' ' : '';
  return (
    <div class="zl-ta zl-ta-live" aria-hidden="true" ref={(el) => { if (el) el.scrollTop = el.scrollHeight; }}>
      {before}{lead}<span class="zl-live-text">{text}</span><i class="zl-live-caret" />{trail}{after}
    </div>
  );
}

// onSend, when given, adds the ↑: stop and send the recording as it is.
export function DictationStrip({ leaving, getStream, meter, onCancel, onConfirm, onSend }) {
  const ink = useRef(null);
  const clock = useRef(null);
  useLayoutEffect(() => {
    if (getStream) return startDictation(ink.current, clock.current, getStream, meter);
  }, [getStream, meter]);

  function onKeyDown(e) {
    if (e.key === 'Escape') onCancel();
    else if ((e.metaKey || e.altKey) && !e.ctrlKey && e.key === '.') onConfirm();
    else if (onSend && (e.metaKey || e.altKey) && !e.ctrlKey && e.key === 'Enter') onSend();
    else return;
    e.preventDefault();
    e.stopPropagation();
  }
  return (
    <div class="zl-dictation" inert={leaving} onKeyDown={onKeyDown}>
      <button type="button" aria-label="Cancel recording" title="Cancel recording" onClick={onCancel}>
        <X size={18} aria-hidden="true" />
      </button>
      <svg class="zl-voice-ink" ref={ink} aria-hidden="true">
        <path d="M1 17h8l3 -4 3 8 3 -14 4 20 4 -14 3 8 3 -4h10" />
        <line x1="47" x2="47" y1="8" y2="26" />
      </svg>
      <span class="zl-record-time" role="timer" ref={clock}>0:00</span>
      <button type="button" class="zl-dictation-confirm" aria-label="Stop and edit the text" title="Stop and edit the text" onClick={onConfirm}>
        <Check size={20} strokeWidth={2.3} aria-hidden="true" />
      </button>
      {onSend && (
        <button type="button" class="zl-dictation-send" aria-label="Send now" title="Send now" onClick={onSend}>
          <ArrowUp size={20} strokeWidth={2.4} aria-hidden="true" />
        </button>
      )}
    </div>
  );
}
