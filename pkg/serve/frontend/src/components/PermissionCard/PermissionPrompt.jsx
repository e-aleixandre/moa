import { useState, useEffect, useRef } from "preact/hooks";
import { PermissionCard } from "./PermissionCard.jsx";
import { resolvePermission, addPermissionRule } from "../../data/session-actions.js";
import { formatArgs, shortPath } from "../../data/util/format.js";
import { permissionParts } from "./permissionText.js";
import { Field } from "../../primitives/index.js";

// The card prints the command alone in its own block, with where it will
// run above it. A bash permission carries `command` plus bookkeeping (cwd,
// timeout, async). Unwrap the command so the user reads the exact string
// that will run; timeout/async become scope chips so they stay visible.
// Any other shape still goes through formatArgs, unabridged.
// On a phone the file goes first: the rest may not fit.
export function permissionCommand(perm, phone = false) {
  let args = perm?.args;
  if (args && typeof args === "object" && !Array.isArray(args) && typeof args.command === "string") {
    return { command: args.command };
  }
  if (phone && typeof args?.path === "string") args = { path: args.path, ...args };
  return { command: formatArgs(args), commandIsJSON: typeof args === "object" };
}

// Where a bash command runs: the explicit `cwd` argument when the agent gave
// one, else the session's directory. The persistent shell can have `cd`-ed
// elsewhere since; the server does not report that, so the session's
// directory is the best the card can honestly say. Only bash has a working
// directory; for any other tool the line would be noise.
function permissionCwd(perm, session) {
  if (perm?.tool_name && perm.tool_name !== "bash") return "";
  const args = perm?.args;
  const explicit = args && typeof args === "object" && !Array.isArray(args) && typeof args.cwd === "string"
    ? args.cwd : "";
  const cwd = explicit || session?.cwd || "";
  // Never elide evidence in a home directory or the truncated path prefix.
  if (permissionParts(cwd).some((part) => part.code)) return cwd;
  return shortPath(cwd, 80);
}

function permissionScope(perm) {
  const args = perm?.args;
  if (!args || typeof args !== "object" || Array.isArray(args) || typeof args.command !== "string") return [];
  const chips = [];
  if (args.timeout) chips.push(`timeout ${args.timeout}`);
  if (args.async) chips.push("async");
  return chips;
}

const DOUBLE_TAP = 400;

// ruleCut — whether the Always button shows less than the rule it gives: cut,
// left out, or with line breaks and spaces that a single line folds.
function ruleCut(button, rule) {
  const shown = button.querySelector("b");
  return shown.scrollWidth > shown.clientWidth || /[^\S ]| {2}/.test(rule);
}

// PermissionPrompt — stateful container around the presentational PermissionCard
// mock. Ports the semantics of the old SPA's permission-prompt-bar
// (pkg/serve/frontend/src/components/InputBar.jsx: permissionActive /
// handlePermissionResolve / handlePermissionRule) 1:1:
//   - Allow once  → resolvePermission(true)
//   - Always allow (only in permissionMode 'ask') → resolvePermission(true, {allow: allow_pattern})
//   - Deny        → resolvePermission(false)
//   - Add rule    (only in permissionMode 'auto') → addPermissionRule
//   - "+ feedback" toggles an inline input; its text always rides along in
//     resolvePermission's `feedback` option (not sent with add-rule, matching
//     the old bar).
// permBusy disables every action while a request is in flight; permError
// shows inline on failure. State resets whenever the pending permission's id
// changes (new prompt) or it disappears (resolved elsewhere/reconnect).
//
// On a phone (`phone`), Always is given at once only when its button shows the
// whole rule. Otherwise the first tap shows it (`showingRule`, kept by the host
// because its layout depends on it) and the second one gives it.
export function PermissionPrompt({ session, phone = false, showingRule = false, onShowRule }) {
  const perm = session.pendingPerm;
  const permissionMode = session.permissionMode || "yolo";

  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [feedbackOpen, setFeedbackOpen] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [ruleOpen, setRuleOpen] = useState(false);
  const [rule, setRule] = useState("");
  // Synchronous in-flight guard: `busy` is reactive state, so two clicks before
  // the next render could both fire a resolve. This ref latches immediately and
  // is only released on error / new perm.id, guaranteeing a single resolution.
  const resolvingRef = useRef(false);
  const turnedRef = useRef(-Infinity);

  useEffect(() => {
    setBusy(false);
    setError("");
    setFeedbackOpen(false);
    setFeedback("");
    setRuleOpen(false);
    setRule("");
    resolvingRef.current = false;
  }, [perm?.id]);

  if (!perm) return null;

  const resolve = async (approved, alwaysAllow = false) => {
    if (resolvingRef.current) return;
    resolvingRef.current = true;
    setBusy(true);
    setError("");
    try {
      await resolvePermission(session.id, perm.id, approved, {
        feedback: feedback.trim(),
        allow: alwaysAllow ? (perm.allow_pattern || "") : "",
      });
      setFeedbackOpen(false);
      setFeedback("");
      setRuleOpen(false);
      setRule("");
    } catch (e) {
      console.error("Permission resolve failed:", e);
      setError(e.message || "Permission resolve failed");
      resolvingRef.current = false;
      setBusy(false);
    }
  };

  // The buttons change under the finger: the second tap of a double one is not
  // an answer to what has just come up.
  const turn = (shown) => {
    turnedRef.current = performance.now();
    onShowRule(shown);
  };
  const settled = () => performance.now() - turnedRef.current > DOUBLE_TAP;
  const always = (event) => {
    if (phone && !showingRule && ruleCut(event.currentTarget, perm.allow_pattern)) turn(true);
    else if (settled()) resolve(true, true);
  };

  const saveRule = async () => {
    const value = rule.trim();
    if (!value || resolvingRef.current) return;
    resolvingRef.current = true;
    setBusy(true);
    setError("");
    try {
      await addPermissionRule(session.id, perm.id, value);
      setRule("");
      setRuleOpen(false);
      resolvingRef.current = false;
      setBusy(false);
    } catch (e) {
      console.error("Add permission rule failed:", e);
      setError(e.message || "Could not add rule");
      resolvingRef.current = false;
      setBusy(false);
    }
  };

  const bash = !perm.tool_name || perm.tool_name === "bash";
  // An ACP agent asks about its own calls: name the agent and its action.
  const gemini = perm.tool_name === 'antigravity_approval';
  const agent = perm.tool_name === 'acp_approval';
  const action = perm.args?.title || perm.args?.kind || 'run a tool';
  const title = bash ? undefined
    : gemini ? `Gemini wants to: ${action}`
    : agent ? `${perm.args?.agent || 'The agent'} wants to: ${action}`
    : `moa wants to run ${perm.tool_name}`;

  return (
    <PermissionCard
      title={title}
      {...permissionCommand(perm, phone)}
      cwd={permissionCwd(perm, session)}
      scope={permissionScope(perm)}
      alwaysLabel={permissionMode === "ask" ? perm.allow_pattern || undefined : undefined}
      disabled={busy}
      error={error}
      onAllow={() => settled() && resolve(true)}
      onAlways={always}
      onDeny={() => settled() && resolve(false)}
      showingRule={showingRule}
      onRuleBack={() => settled() && turn(false)}
      onFeedbackToggle={() => setFeedbackOpen((v) => !v)}
      feedbackActive={feedbackOpen}
      onRuleToggle={permissionMode === "auto" ? () => setRuleOpen((v) => !v) : undefined}
      ruleActive={ruleOpen}
    >
      {ruleOpen && permissionMode === "auto" && (
        <div class="perm-inline-editor">
          <Field
            variant="box"
            size="md"
            class="perm-inline-field"
            type="text"
            value={rule}
            onInput={(e) => setRule(e.currentTarget.value)}
            placeholder="Type rule and press Save rule"
            disabled={busy}
          />
          <button
            type="button"
            class="btn-rule-save perm-inline-save"
            disabled={busy || !rule.trim()}
            onClick={saveRule}
          >
            Save rule
          </button>
        </div>
      )}
      {feedbackOpen && (
        <div class="perm-inline-editor">
          <Field
            variant="box"
            size="md"
            class="perm-inline-field"
            type="text"
            value={feedback}
            onInput={(e) => setFeedback(e.currentTarget.value)}
            placeholder="Optional feedback"
            disabled={busy}
          />
        </div>
      )}
    </PermissionCard>
  );
}
