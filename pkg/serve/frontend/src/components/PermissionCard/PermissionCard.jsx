import { ChevronRight, Terminal } from "lucide-preact";
import { permissionParts } from "./permissionText.js";
import "./PermissionCard.css";

// buildCommandFragments — locates every occurrence of dangerTokens in
// `command` and returns an array of fragments (plain string or
// { danger: token }) to render without recursion. Overlaps are
// resolved by preferring the longest match at the same start position;
// empty/non-string tokens are ignored.
function buildCommandFragments(command, dangerTokens = []) {
  const text = command == null ? "" : String(command);
  const tokens = (dangerTokens || []).filter(
    (t) => typeof t === "string" && t.length > 0
  );
  if (!tokens.length) return [text];

  const matches = [];
  for (const token of tokens) {
    let from = 0;
    while (from <= text.length) {
      const idx = text.indexOf(token, from);
      if (idx === -1) break;
      matches.push({ start: idx, end: idx + token.length, token });
      from = idx + 1;
    }
  }
  if (!matches.length) return [text];

  matches.sort((a, b) => a.start - b.start || b.end - a.end - (a.end - a.start));

  const selected = [];
  let cursor = 0;
  for (const m of matches) {
    if (m.start < cursor) continue;
    selected.push(m);
    cursor = m.end;
  }

  const fragments = [];
  let pos = 0;
  for (const m of selected) {
    if (m.start > pos) fragments.push(text.slice(pos, m.start));
    fragments.push({ danger: text.slice(m.start, m.end) });
    pos = m.end;
  }
  if (pos < text.length) fragments.push(text.slice(pos));
  return fragments;
}

export function permissionText(text, json = false) {
  if (typeof text !== "string") return text;
  return permissionParts(text, json).map((part) => typeof part === "string" ? part : (
    <span class="zl-ask-control" role="img" aria-label={`Unicode ${part.code}`} title={part.code}>
      {part.char === "\r" ? "CR" : part.code}
    </span>
  ));
}

function CommandLine({ command, dangerTokens, json }) {
  return buildCommandFragments(command, dangerTokens).map((frag, i) =>
    typeof frag === "string" ? permissionText(frag, json) : (
      <span key={i} class="danger">{permissionText(frag.danger, json)}</span>
    )
  );
}

function scopeLabel(chip) {
  return typeof chip === "object" ? chip.label : chip;
}

function scopeWarn(chip) {
  return typeof chip === "object" && chip.warn;
}

const isTextEntryTarget = (el) => {
  if (!el) return false;
  const tag = el.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || el.isContentEditable;
};

// PermissionCard — the blocking "run this?" card, in the approval-card
// shape the owner picked: a glyph-and-title head, the command alone in its
// own sunken block with the working directory above it, and the decision
// at the bottom right as one solid and one ghost button. The command used
// to sit inline in a sentence ("Run `…`?") with the cwd lost among the
// scope chips; a command you are about to approve deserves its own line,
// and where it will run is the first thing to check.
//
// The ⏎ on the primary is a real key, not a painted one: with focus on the
// card (it is focusable, and a click inside gives it focus) Enter fires
// onAllow. Focus is never taken from the composer: an Enter meant to send a
// message must not approve a command.
//
// Production behaviour on top of the shape: Always, Add rule, + feedback,
// the error line, a destructive variant, danger tokens inside the command,
// onReview (the row a phone shows instead of the card when its command would
// not fit), fresh and guard (which presses count: hooks/useFreshPress.js),
// showingRule (the step where Always shows its whole rule before it is given),
// and the optional scope/timer.
export function PermissionCard({
  title,
  command,
  commandIsJSON = false,
  cwd,
  dangerTokens,
  scope = [],
  variant = "normal",
  alwaysLabel,
  timer,
  disabled = false,
  error,
  onAllow,
  onAlways,
  onDeny,
  showingRule = false,
  onRuleBack,
  onReview,
  fresh = () => true,
  guard,
  onFeedbackToggle,
  feedbackActive = false,
  onRuleToggle,
  ruleActive = false,
  children,
  ...rest
}) {
  const destructive = variant === "destructive";
  const allowLabel = destructive ? "Allow anyway" : alwaysLabel ? "Allow once" : "Allow";
  const heading = showingRule ? "Always allow this?" : title || (destructive ? "This command deletes things" : "Run this command?");

  const onKeyDown = (event) => {
    if (event.key !== "Enter" || disabled) return;
    const el = event.target;
    // A focused button already answers Enter natively; a text field owns it.
    if (isTextEntryTarget(el) || el?.tagName === "BUTTON") return;
    event.preventDefault();
    if (!showingRule && !event.repeat && fresh()) onAllow?.();
  };

  const aux = (head = false) => (
    (onRuleToggle || onFeedbackToggle) && (
          <div class={`zl-ask-aux${head ? " is-head" : ""}`}>
            {onRuleToggle && (
              <button
                type="button"
                class="zl-ask-btn is-quiet"
                disabled={disabled}
                aria-pressed={ruleActive}
                onClick={onRuleToggle}
              >
                Add rule
              </button>
            )}
            {onFeedbackToggle && (
              <button
                type="button"
                class="zl-ask-btn is-quiet"
                disabled={disabled}
                aria-pressed={feedbackActive}
                onClick={onFeedbackToggle}
              >
                + feedback
              </button>
            )}
          </div>
        )
  );

  const wholeRule = (
    <div class={`zl-ask-rule${showingRule ? " is-asked" : ""}`}>
      {!showingRule && <span class="zl-ask-rule-k">Always allows:</span>}
      <code class="zl-ask-rule-v zl-data">{permissionText(alwaysLabel)}</code>
    </div>
  );

  return (
    <div
      class={`zl-ask${destructive ? " is-danger" : ""}`}
      role="group"
      aria-label="Permission requested"
      tabIndex={-1}
      onKeyDown={onKeyDown}
      {...guard}
      {...rest}
    >
      {onReview && (
        <button type="button" class="zl-ask-review" onClick={onReview}>
          <span class="zl-ask-glyph" aria-hidden="true"><Terminal size={15} /></span>
          <span class="zl-ask-review-t">{permissionText(title || "Run this command?")}</span>
          <span class="zl-ask-review-go">Review<ChevronRight size={16} aria-hidden="true" /></span>
        </button>
      )}
      <div class="zl-ask-head">
        <span class="zl-ask-glyph" aria-hidden="true">
          <Terminal size={15} />
        </span>
        <span class="zl-ask-t">{permissionText(heading)}</span>
        {timer && <span class="zl-ask-timer zl-data">{timer}</span>}
        {aux(true)}
      </div>
      <div class="zl-ask-cmd">
        {showingRule && wholeRule}
        {cwd && <div class="zl-ask-cwd zl-data">{permissionText(cwd)}</div>}
        <code class="zl-ask-cmd-text zl-data"><CommandLine command={command} dangerTokens={dangerTokens} json={commandIsJSON} /></code>
        {!destructive && alwaysLabel && !showingRule && wholeRule}
      </div>
      {scope.length > 0 && (
        <div class="zl-ask-scope">
          {scope.map((chip, i) => (
            <span
              key={scopeLabel(chip) ?? i}
              class={`zl-ask-chip${scopeWarn(chip) ? " is-warn" : ""}`}
            >
              {permissionText(scopeLabel(chip))}
            </span>
          ))}
        </div>
      )}
      {error && <div class="zl-ask-error">{error}</div>}
      <div class="zl-ask-acts">
        {aux()}
        {/* Allow first, then Always, then Deny: the order the tests fix and
            the one a keyboard reaches first. The reference puts the solid
            button last; the product keeps its own order and only moves the
            group to the right. */}
        {!showingRule && (
          <button
            type="button"
            class={`zl-ask-btn is-primary${destructive ? " is-danger" : ""}`}
            disabled={disabled}
            onClick={onAllow}
          >
            {allowLabel}
            <kbd class="zl-ask-key" aria-hidden="true">⏎</kbd>
          </button>
        )}
        {!destructive && alwaysLabel && (
          <button
            type="button"
            class={`zl-ask-btn is-always${showingRule ? " is-primary is-asked" : ""}`}
            disabled={disabled}
            onClick={onAlways}
          >
            <span class="zl-ask-always-for">{showingRule ? "Always allow" : <>Always<span> for</span></>}</span> <b>{permissionText(alwaysLabel)}</b>
          </button>
        )}
        <button type="button" class="zl-ask-btn" disabled={disabled} onClick={showingRule ? onRuleBack : onDeny}>
          {showingRule ? "Back" : "Deny"}
        </button>
      </div>
      {children}
    </div>
  );
}
