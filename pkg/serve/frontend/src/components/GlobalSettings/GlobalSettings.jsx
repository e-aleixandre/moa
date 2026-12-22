import { useEffect, useRef, useState } from "preact/hooks";
import {
  Copy, Cpu, Info, KeyRound, Laptop, MessagesSquare, MonitorSmartphone, Phone, Plus, QrCode, Send, Smartphone, Tablet,
} from "lucide-preact";
import { api } from "../../data/api.js";
import { copyToClipboard } from "../../data/util/format.js";
import { Field } from "../../primitives/Field/Field.jsx";
import {
  CONFIG_HINT, POLL_MS, activityLine, activitySummary, activityWhen, deleteWebhookPrompt, kindLabel,
  watchLine, watchTitle, webhookHeaders, webhookLine,
  lastUsedLine, normalize, sortClients, tokenName, withEnabled,
} from "./remote-mcp-model.js";
import { addToast } from "../../data/notifications.js";
import { toggleSound } from "../../data/tile-actions.js";
import { hasBlockingOverlay } from "../../data/overlays.js";
import { openPulsePairing } from "../../data/pulse-pairing-panel.js";
import { getPushState, subscribePushState, enablePush, disablePush } from "../../data/push-client.js";
import { loadModelCatalog } from "../../data/model-catalog.js";
import { groupByProvider, specMatches } from "../ModelSelector/model-selector-model.js";
import {
  TOKENS_PER_UNIT, clampToFloor, floorUnits, formatTokens, modeForCompactAt, parseUnits,
} from "./compact-at-model.js";
import {
  SESSION, isCustom, normalizeChoices,
} from "./compact-model-model.js";
import { ROLES, choicesFor, chosen, defaultHint, patchFor, rowValue, withRole } from "./dreaming-models-model.js";
import {
  allowedCount, createAllowedModelsWriter, nextAllowedModels, rememberRestricted,
  scopeForAllowed, selectedModels, selectedScopeList, subagentChoices,
} from "./subagent-models-model.js";
import {
  ACTIVE, REVOKED, deviceKind, deviceLine, deviceState, devicesValue, expiringSoon,
  loadFailure, markRevoked, sortDevices, untilLabel,
} from "./devices-model.js";
import {
  GROUP_OF, SETTINGS_GROUPS, SETTINGS_PAGES, STRATEGY_OPTIONS, isGroup, compactAtValue, providerHue, strategyValue, subagentValue,
} from "./settings-rows.js";
import { savedSecretsBridge, listSaved } from "../../data/saved-secrets.js";
import { savedLine, savedValue, sortSaved, withoutAlias } from "./saved-secrets-model.js";
import { brokenHooks, hooksValue } from "../EventHooks/event-hooks-model.js";
import { hooksSlice, loadEventHooks, openEventHooks } from "../../data/event-hooks.js";
import { useStore } from "../../hooks/useStore.js";
import { OwnerCallsSettings } from "./OwnerCallsSettings.jsx";
import { createCallsWriter } from "../../data/owner-calls.js";
import { openOwnerConversation } from "../../data/owners.js";
import { openSessionPanel } from "../../data/session-panel.js";
import { ProvidersPage, StateDot } from "./ProvidersPage.jsx";
import { voiceValue, planOptions, paidOptions, usageLine, backendModelChoices, backendModelName, chatGPTVoiceChoices } from "./voice-settings-model.js";
import { attentionNotice, providersGroupValue } from "./providers-model.js";
import { useProviderStatus } from "../../data/providers.js";
import { formatUsd, normalizeKeepAlive } from "./keepalive-model.js";
import { useEdgeSwipeBack } from "../../hooks/useEdgeSwipeBack.js";
import { setPlaceSub } from "../../data/places.js";
import { PlaceMenu } from "../PlaceMenu/PlaceMenu.jsx";
import "./GlobalSettings.css";

// GlobalSettings — the device-wide settings, a PLACE (data/settings-view.js):
// the desktop's main area, a full screen on the phone. Not a modal any more.
//
// This component is the catalogue's, MOVED (catalog/zones-lab.jsx:246-295, the
// `SettingsSheet` function), not translated. The markup is the prototype's
// with its own class names, and production's behaviour is attached to it: the
// rows read and write the real settings, the switches are operable, Escape and
// the back gesture step back one page, and a value that has not arrived yet says so.
//
// The shape is the catalogue's and it is the whole point of the piece: a
// narrow panel of ROWS. A setting is one row — its name, one line of what it
// does underneath, and its value on the right. A boolean is a switch. A choice
// between several is a value plus a caret, and the caret pushes a PAGE inside
// this same sheet, which is the idiom the session dossier already uses for
// Usage / MCP / Artifacts (SessionPanel.jsx). Nothing floats over the sheet,
// and there is one navigation for every second level in the product.
//
// What the prototype did not draw, because it did not know about them, are the
// four settings that are a CHOICE: the compaction threshold, the strategy, the
// summarizing model and the subagent allowlist. They are real functionality
// and they are not dropped — each became a row in this grammar, with its
// options on the page behind it. The allowlist is a whole page because
// fourteen models with a filter and provider folds is a screen on its own.
//
// Parents own the open state. Both densities render THIS component: `phone`
// only swaps the head's lead (☰ on the root, ‹ on a page) and adds the edge
// swipe back from a page.

function XIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
    </svg>
  );
}

function BackIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M10 3.5L5.5 8l4.5 4.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

function CheckIcon() {
  return (
    <svg class="zl-set-check" viewBox="0 0 12 12" aria-hidden="true">
      <path d="M2.5 6.5l2.5 2.5 4.5-5" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

// Switch — the prototype's `.zl-sw`, as a real control. It draws the same box;
// what is added is that it can be reached by a keyboard and fired by a click,
// which a <span role="switch"> cannot.
export function Switch({ on, onChange, label, disabled }) {
  return (
    <button
      type="button"
      class={`zl-sw${on ? " is-on" : ""}`}
      role="switch"
      aria-checked={on}
      aria-label={label}
      disabled={disabled}
      onClick={() => onChange && onChange(!on)}
    >
      <i aria-hidden="true" />
    </button>
  );
}

// Row — a setting. The <em> is the catalogue's: one line of what this does,
// under its name, in the quiet tone. `value` is the reading on the right;
// `onOpen` makes the row a door and gives it the caret.
export function Row({ label, hint, value, loading, onOpen, children, pageLabel, attention = 0 }) {
  const body = (
    <>
      <span class="zl-set-l">{label}{hint && <em>{hint}</em>}</span>
      {children || (
        <span class={`zl-set-v${loading ? " is-loading" : ""}`}>
          {/* A count of things that need the owner replaces the reading: the
              row's accessible name still says it in words. */}
          {loading ? "…" : attention > 0 ? <span class="zl-set-count zl-data" aria-hidden="true">{attention}</span> : value}
          {onOpen && <span class="zl-set-caret" aria-hidden="true">›</span>}
        </span>
      )}
    </>
  );
  if (onOpen) {
    return (
      <button
        type="button"
        class="zl-set-row"
        onClick={onOpen}
        disabled={loading}
        aria-label={`${label}: ${loading ? "loading" : value}. Open ${pageLabel || label}`}
      >
        {body}
      </button>
    );
  }
  return <div class="zl-set-row">{body}</div>;
}

// Option — one choice on a page. The current one is marked, and picking it
// returns to the root: a choice is settled the moment it is made, so a page
// that stayed open would be asking a question already answered.
export function Option({ label, desc, on, onPick, disabled }) {
  return (
    <button
      type="button"
      role="radio"
      aria-checked={on}
      class={`zl-set-opt${on ? " is-on" : ""}`}
      disabled={disabled}
      onClick={onPick}
    >
      <span class="zl-set-opt-txt">
        <span class="zl-set-opt-l">{label}</span>
        {desc && <span class="zl-set-opt-d">{desc}</span>}
      </span>
      {on && <CheckIcon />}
    </button>
  );
}

// ── The settings themselves ────────────────────────────────────────────────
// One hook per setting, each owning its own request. They are hooks rather
// than components because the ROW and the PAGE are in different places in the
// tree and both need the same value: the row states it, the page changes it.

function useCompactAt(open) {
  const [tokens, setTokens] = useState(0);
  const [min, setMin] = useState(0);
  const [loaded, setLoaded] = useState(false);
  const [raised, setRaised] = useState(false);
  const loadedRef = useRef(false);

  useEffect(() => {
    if (!open || loadedRef.current) return undefined;
    let live = true;
    api("GET", "/api/compact-at").catch(() => null).then((policy) => {
      if (!live) return;
      loadedRef.current = true;
      setTokens(policy?.compact_at || 0);
      setMin(policy?.compact_at_min || 0);
      setLoaded(true);
    });
    return () => { live = false; };
  }, [open]);

  const save = (next) => {
    const { tokens: applied, clamped } = clampToFloor(next, min);
    setRaised(clamped);
    const previous = tokens;
    setTokens(applied);
    return api("PATCH", "/api/compact-at", { compact_at: applied })
      // The server floors it too, so what lands here is the threshold that
      // will really be used; adopt that rather than what was requested.
      .then((policy) => setTokens(policy?.compact_at || 0))
      .catch((error) => {
        setTokens(previous);
        addToast({ title: "Could not set the compaction limit", detail: String(error.message || error), type: "error" });
      });
  };

  return { tokens, min, loaded, raised, save };
}

function useCompactStrategy(open) {
  const [strategy, setStrategy] = useState("notify");
  const [loaded, setLoaded] = useState(false);
  const loadedRef = useRef(false);

  useEffect(() => {
    if (!open || loadedRef.current) return undefined;
    let live = true;
    api("GET", "/api/compact-strategy").catch(() => null).then((policy) => {
      if (!live) return;
      loadedRef.current = true;
      setStrategy(policy?.compact_strategy || "notify");
      setLoaded(true);
    });
    return () => { live = false; };
  }, [open]);

  const save = (next) => {
    if (next === strategy) return;
    const previous = strategy;
    setStrategy(next);
    api("PATCH", "/api/compact-strategy", { compact_strategy: next })
      .then((policy) => setStrategy(policy?.compact_strategy || next))
      .catch((error) => {
        setStrategy(previous);
        addToast({ title: "Could not set the compaction strategy", detail: String(error.message || error), type: "error" });
      });
  };

  return { strategy, loaded, save };
}

function useCompactModel(open) {
  const [spec, setSpec] = useState(SESSION);
  const [choices, setChoices] = useState([]);
  const [loaded, setLoaded] = useState(false);
  const loadedRef = useRef(false);

  useEffect(() => {
    if (!open || loadedRef.current) return undefined;
    let live = true;
    api("GET", "/api/compact-model").catch(() => null).then((policy) => {
      if (!live) return;
      loadedRef.current = true;
      setSpec(policy?.compact_model || SESSION);
      setChoices(normalizeChoices(policy?.choices));
      setLoaded(true);
    });
    return () => { live = false; };
  }, [open]);

  const save = (next) => {
    if (!next || next === spec) return;
    const previous = spec;
    setSpec(next);
    api("PATCH", "/api/compact-model", { compact_model: next })
      .then((policy) => {
        setSpec(policy?.compact_model || next);
        if (policy?.choices) setChoices(normalizeChoices(policy.choices));
      })
      .catch((error) => {
        setSpec(previous);
        addToast({ title: "Could not set the compaction model", detail: String(error.message || error), type: "error" });
      });
  };

  return { spec, choices, loaded, save };
}

// The nightly dreaming's two models. An empty role is "the default for the
// providers connected that night"; the server says what that is right now.
function useDreamingModels(open) {
  const [policy, setPolicy] = useState(null);
  const loadedRef = useRef(false);

  useEffect(() => {
    if (!open || loadedRef.current) return undefined;
    let live = true;
    api("GET", "/api/dreaming-models").catch(() => null).then((next) => {
      if (!live) return;
      loadedRef.current = true;
      if (next) setPolicy(next);
    });
    return () => { live = false; };
  }, [open]);

  const save = (role, spec) => {
    if (!policy || chosen(policy, role) === spec) return;
    const previous = policy;
    setPolicy(withRole(policy, role, spec));
    api("PATCH", "/api/dreaming-models", patchFor(role, spec))
      .then((next) => setPolicy(next))
      .catch((error) => {
        setPolicy(previous);
        addToast({ title: "Could not set the dreaming model", detail: String(error.message || error), type: "error" });
      });
  };

  return { policy, loaded: policy !== null, save };
}

// Cache keep-alive: three switches, saved the moment they change like every
// other switch here. Re-read each time the sheet opens, so today's spend and
// saving are today's and not the values from the first open.
function useKeepAlive(open) {
  const [state, setState] = useState(() => normalizeKeepAlive(null));
  const [loaded, setLoaded] = useState(false);

  useEffect(() => {
    if (!open) return undefined;
    let live = true;
    api("GET", "/api/cache-keepalive").catch(() => null).then((payload) => {
      if (!live) return;
      setState(normalizeKeepAlive(payload));
      setLoaded(true);
    });
    return () => { live = false; };
  }, [open]);

  const patch = (change, wire, failure) => {
    const previous = state;
    setState((s) => ({ ...s, ...change }));
    return api("PATCH", "/api/cache-keepalive", wire)
      .then((payload) => setState(normalizeKeepAlive(payload)))
      .catch((error) => {
        setState(previous);
        addToast({ title: failure, detail: String(error.message || error), type: "error" });
      });
  };

  const setRole = (role, on) => patch({ [role]: on }, { [role]: on }, "Could not change cache keep-alive");

  return { ...state, loaded, setRole };
}

function useSubagentModels(open) {
  const [models, setModels] = useState([]);
  const [allowed, setAllowed] = useState([]);
  const [loaded, setLoaded] = useState(false);
  // One serialized writer: the policy is saved whole, so overlapping PATCHes
  // would let a stale payload win. See createAllowedModelsWriter.
  const writerRef = useRef(null);
  if (!writerRef.current) {
    writerRef.current = createAllowedModelsWriter({
      send: (ids) => api("PATCH", "/api/subagent-models", { allowed_models: ids }),
      apply: (ids) => setAllowed(ids),
      onError: (error) =>
        addToast({ title: "Could not update subagent models", detail: error.message, type: "error" }),
    });
  }
  const writer = writerRef.current;

  const loadedRef = useRef(false);

  useEffect(() => {
    if (!open || loadedRef.current) return undefined;
    let live = true;
    Promise.all([
      loadModelCatalog().catch(() => []),
      api("GET", "/api/subagent-models").catch(() => null),
    ]).then(([list, policy]) => {
      if (!live) return;
      loadedRef.current = true;
      setModels(subagentChoices(list || []));
      const ids = policy?.allowed_models || [];
      rememberRestricted(ids);
      writer.reset(ids);
      setAllowed(ids);
      setLoaded(true);
    });
    return () => { live = false; };
  }, [open]);

  // Every send starts from the writer's latest list rather than from `allowed`
  // captured in this render, so a burst of taps composes instead of each one
  // overwriting the previous with an older snapshot.
  const toggle = (id, checked) => {
    writer.update((currentAllowed) => {
      const base = currentAllowed.length ? currentAllowed : models.map((model) => model.policyId);
      const ids = nextAllowedModels(models, base, id, checked);
      rememberRestricted(ids);
      return ids.length ? ids : null; // never persist "empty" — that means unrestricted
    });
  };

  const setScope = (scope) => {
    writer.update((currentAllowed) => {
      if (scope === "all") {
        rememberRestricted(currentAllowed);
        return [];
      }
      return selectedScopeList(models);
    });
  };

  return { models, allowed: selectedModels(models, allowed), loaded, toggle, setScope, scope: scopeForAllowed(allowed) };
}

// The paired devices. Unlike every other setting here this one is a LIST the
// server owns, so the hook holds three things instead of a value: the records,
// whether they have been read, and why they could not be if they were not.
//
// The read is deliberately allowed to fail without a toast. GET
// /api/pulse/devices is owner-only (route_auth.go, routeOwnerAdmin), so a
// paired phone opening this page is refused BY DESIGN — a 403 here is not an
// incident and must not be announced as one. The page says what it means and
// stays quiet; see loadFailure.
function useDevices(active) {
  const [devices, setDevices] = useState([]);
  const [loaded, setLoaded] = useState(false);
  const [failure, setFailure] = useState(null);
  // In flight, by id: the row it belongs to is already drawn revoked, so this
  // only guards against a second press on the same device.
  const [revoking, setRevoking] = useState([]);

  // Read on the first open of the sheet and not before: the list is only ever
  // looked at on this page, and a request per sheet-open is a request the
  // other four settings do not make either until they are needed.
  useEffect(() => {
    if (!active) return undefined;
    let live = true;
    api("GET", "/api/pulse/devices")
      .then((payload) => {
        if (!live) return;
        setDevices(payload?.devices || []);
        setFailure(null);
        setLoaded(true);
      })
      .catch((error) => {
        if (!live) return;
        setFailure(loadFailure(error));
        setLoaded(true);
      });
    return () => { live = false; };
  }, [active]);

  // Optimistic, because the record the server produces is fully known here: it
  // stamps revoked_at and changes nothing else. On failure the previous list
  // is restored and the toast says so — the row silently staying active would
  // leave the owner believing he had closed a door that is still open.
  const revoke = (device) => {
    const previous = devices;
    setDevices((list) => markRevoked(list, device.id));
    setRevoking((ids) => [...ids, device.id]);
    return api("POST", `/api/pulse/devices/${encodeURIComponent(device.id)}/revoke`, {})
      .catch((error) => {
        setDevices(previous);
        addToast({
          title: `Could not revoke ${device.label}`,
          detail: String(error.message || error),
          type: "error",
        });
      })
      .finally(() => setRevoking((ids) => ids.filter((id) => id !== device.id)));
  };

  return { devices, loaded, failure, revoking, revoke };
}

// ── The pages ──────────────────────────────────────────────────────────────

// The threshold is a choice AND a number, so both live on its page: the number
// field only means anything once "Custom" is the answer, and a field on the
// root row would be asking for a number nobody had agreed to give.
function CompactAtPage({ state }) {
  const { tokens, min, loaded, raised, save } = state;
  const mode = modeForCompactAt(tokens);
  const floor = floorUnits(min);
  const [draft, setDraft] = useState(tokens ? String(Math.round(tokens / TOKENS_PER_UNIT)) : "");
  useEffect(() => { setDraft(tokens ? String(Math.round(tokens / TOKENS_PER_UNIT)) : ""); }, [tokens]);

  // Committed on blur/Enter, not on every keystroke: each save is a config
  // write, and a half-typed "1" would briefly mean 1k tokens.
  const commit = () => {
    const units = parseUnits(draft);
    if (units === null) {
      setDraft(tokens ? String(Math.round(tokens / TOKENS_PER_UNIT)) : "");
      return;
    }
    const next = units * TOKENS_PER_UNIT;
    if (next !== tokens) save(next);
  };

  return (
    <>
      <p class="zl-set-sum">
        When to summarize and keep going, for sessions with no limit of their own.
        Subagents inherit their parent's.
      </p>
      <div role="radiogroup" aria-label="Auto-compaction">
        <Option
          label="Automatic"
          desc="Wait for the model's own context window."
          on={mode === "auto"}
          disabled={!loaded}
          onPick={() => save(0)}
        />
        <Option
          label="Custom"
          desc="Summarize once a session passes a limit you set."
          on={mode === "custom"}
          disabled={!loaded}
          onPick={() => save(Math.max(floor, 350) * TOKENS_PER_UNIT)}
        />
      </div>
      {mode === "custom" && (
        <div class="zl-set-field">
          <label class="zl-set-input">
            <input
              type="number"
              inputmode="numeric"
              min={floor}
              step={10}
              value={draft}
              placeholder={String(floor)}
              aria-label="Compact at, in thousands of tokens"
              onInput={(event) => setDraft(event.currentTarget.value)}
              onBlur={commit}
              onKeyDown={(event) => event.key === "Enter" && event.currentTarget.blur()}
            />
            <span class="zl-set-unit">k tokens</span>
          </label>
          <p class={`zl-set-note${raised ? " is-warn" : ""}`}>
            {raised
              ? `Minimum is ${floor}k — anything lower would compact every turn, so it was raised to ${formatTokens(tokens)}.`
              : `At least ${floor}k. Lower thresholds would compact every turn.`}
          </p>
        </div>
      )}
    </>
  );
}

function CompactStrategyPage({ state, onDone }) {
  const { strategy, loaded, save } = state;
  return (
    <>
      <p class="zl-set-sum">
        What the agent gets before an automatic compaction. It arrives mid-task,
        and whatever it had worked out but never wrote down is replaced by a
        summary. Subagents are never warned: they have nowhere to write.
      </p>
      <div role="radiogroup" aria-label="Before compacting">
        {STRATEGY_OPTIONS.map((option) => (
          <Option
            key={option.value}
            label={option.label}
            desc={option.desc}
            on={strategy === option.value}
            disabled={!loaded}
            onPick={() => { save(option.value); onDone(); }}
          />
        ))}
      </div>
    </>
  );
}

function CompactModelPage({ state, onDone }) {
  const { spec, choices, loaded, save } = state;
  const custom = isCustom(spec);
  return (
    <>
      <p class="zl-set-sum">
        Summarizing is extraction over a flattened transcript under its own
        prompt: it shares no cached prefix with the conversation, so the
        session's model is rarely the right tool for it. Only models whose
        provider has a credential right now are offered.
      </p>
      <div role="radiogroup" aria-label="Compaction model">
        <Option
          label="Session model"
          desc="Whatever model the session is using."
          on={!custom}
          disabled={!loaded}
          onPick={() => { save(SESSION); onDone(); }}
        />
        {choices.map((choice) => (
          <Option
            key={choice.spec}
            label={choice.name}
            desc={choice.provider}
            on={spec === choice.spec}
            disabled={!loaded}
            onPick={() => { save(choice.spec); onDone(); }}
          />
        ))}
      </div>
      {loaded && choices.length === 0 && (
        <p class="zl-set-empty">No other model is connected yet.</p>
      )}
    </>
  );
}

function DreamingModelPage({ state, role, onDone }) {
  const { policy, loaded, save } = state;
  const current = chosen(policy, role);
  const choices = choicesFor(policy, role);
  return (
    <>
      <p class="zl-set-sum">
        {role === "reader"
          ? "Pick the model that reads what changed. A cheap one is enough."
          : "Pick the model that writes the consolidated sheets."}
      </p>
      <div role="radiogroup" aria-label={role === "reader" ? "Dreaming reader model" : "Dreaming organizer model"}>
        <Option
          label="Default"
          desc={defaultHint(policy, role) || "Chosen from your connected providers."}
          on={current === ""}
          disabled={!loaded}
          onPick={() => { save(role, ""); onDone(); }}
        />
        {choices.map((choice) => (
          <Option
            key={choice.spec}
            label={choice.name}
            desc={choice.provider}
            on={current === choice.spec}
            disabled={!loaded}
            onPick={() => { save(role, choice.spec); onDone(); }}
          />
        ))}
      </div>
    </>
  );
}

// The model behind a call's tools. Saved now, used by the NEXT call: one that
// is running keeps the model it started with.
export function VoiceModelPage({ state, onDone }) {
  const { status, loaded, save, models = [] } = state;
  const choices = backendModelChoices(models);
  const current = status?.backend_model || "";
  return (
    <>
      <p class="zl-set-sum">
        The model that works for you during a call. It runs on your ChatGPT
        plan, so only OpenAI models are offered. The next call uses it; a call
        in progress keeps its own.
      </p>
      <div role="radiogroup" aria-label="Requests run on">
        {choices.map((m) => (
          <Option
            key={m.catalogId}
            label={m.name}
            desc={m.catalogId}
            on={current === m.catalogId}
            disabled={!loaded}
            onPick={() => { save({ backend_model: m.catalogId }); onDone?.(); }}
          />
        ))}
      </div>
      {loaded && choices.length === 0 && <p class="zl-set-empty">No OpenAI model is available.</p>}
    </>
  );
}

function useVoiceSettings(active) {
  const [status, setStatus] = useState(null);
  const [loaded, setLoaded] = useState(false);
  const [models, setModels] = useState([]);
  useEffect(() => {
    if (!active) return undefined;
    let live = true;
    Promise.all([
      api("GET", "/api/voice/status").catch(() => null),
      loadModelCatalog().catch(() => []),
    ]).then(([next, list]) => {
      if (!live) return;
      setStatus(next);
      setModels(list || []);
      setLoaded(true);
    });
    return () => { live = false; };
  }, [active]);
  const save = (patch) => api("PATCH", "/api/voice/settings", patch)
    .then((next) => setStatus(next))
    .catch(() => addToast({ title: "Could not save the voice setting", detail: "Try again.", type: "error" }));
  // The calls block is written one change at a time from the confirmed block.
  const latest = useRef(null);
  latest.current = status;
  const writer = useRef(null);
  if (!writer.current) {
    writer.current = createCallsWriter({
      getCalls: () => latest.current?.calls,
      send: (patch) => api("PATCH", "/api/voice/settings", patch),
      onStatus: (next) => { latest.current = next; setStatus(next); },
      onError: () => addToast({ title: "Could not save the voice setting", detail: "Try again.", type: "error" }),
    });
  }
  const saveCalls = (change) => writer.current.write(change);
  return { status, loaded, save, saveCalls, models };
}

// Calls: which plan a call uses, which paid provider is offered when
// the plan fails (only ever on a tap), and what recent calls measured.
export function VoicePage({ state, onProviders, onEditOwner }) {
  const { status, loaded, save } = state;
  if (loaded && !status) return <p class="zl-set-empty">Voice settings are unavailable on this server.</p>;
  const plans = planOptions(status);
  const paid = paidOptions(status);
  const recent = status?.recent || [];
  return (
    <>
      <p class="zl-set-sum">
        Calls use your plan. A paid provider is only offered when the plan
        fails, and only starts when you tap it.
      </p>
      <span class="zl-set-k is-page">Call with</span>
      <div role="radiogroup" aria-label="Call with">
        <Option
          label="Automatic"
          desc="ChatGPT plan, then Grok plan."
          on={!status?.provider}
          disabled={!loaded}
          onPick={() => save({ provider: "" })}
        />
        {plans.map((o) => (
          <div key={o.id} class="zl-set-opt-wrap">
            <Option label={o.label} desc={o.desc} on={o.on} disabled={!loaded || !o.ready} onPick={() => save({ provider: o.id })} />
            {loaded && o.action && onProviders && (
              <button type="button" class="zl-set-link zl-set-inline" onClick={onProviders}>{o.action}</button>
            )}
          </div>
        ))}
      </div>
      <span class="zl-set-k is-page">If the plan fails, offer</span>
      <div role="radiogroup" aria-label="If the plan fails, offer">
        <Option
          label="The plan's own API"
          desc="Grok API after Grok, OpenAI API after ChatGPT."
          on={!status?.paid_provider}
          disabled={!loaded}
          onPick={() => save({ paid_provider: "" })}
        />
        {paid.map((o) => (
          <Option key={o.id} label={o.label} desc={o.desc} on={o.on} disabled={!loaded} onPick={() => save({ paid_provider: o.id })} />
        ))}
      </div>
      {paid.some((o) => !o.ready) && onProviders && (
        <button type="button" class="zl-set-link zl-set-inline" onClick={onProviders}>Open Providers</button>
      )}
      {chatGPTVoiceChoices(status).length > 0 && (
        <>
          <span class="zl-set-k is-page">ChatGPT voice</span>
          <div role="radiogroup" aria-label="ChatGPT voice">
            {chatGPTVoiceChoices(status).map((o) => (
              <Option key={o.id} label={o.label} on={o.on} disabled={!loaded} onPick={() => save({ voice: o.id })} />
            ))}
          </div>
        </>
      )}
      <OwnerCallsSettings state={state} onEditOwner={onEditOwner} />
      <span class="zl-set-k is-page">Recent calls</span>
      {recent.length === 0 ? (
        <p class="zl-set-empty">No calls since this server started.</p>
      ) : (
        <ul class="zl-set-voice-recent">
          {recent.map((u) => {
            const line = usageLine(u);
            return (
              <li key={u.call_id}>
                <span class="zl-set-l">{line.facts}<em>{line.delta}</em></span>
              </li>
            );
          })}
        </ul>
      )}
    </>
  );
}

// The allowlist. A page rather than a row's value because fourteen models with
// a filter and provider folds is a screen's worth on its own — and folding by
// provider is what keeps it one screen when there are fifty.
function SubagentModelsPage({ state }) {
  const { models, allowed, loaded, toggle, setScope, scope } = state;
  const [query, setQuery] = useState("");
  const [open, setOpen] = useState(null);
  const q = query.trim().toLowerCase();
  const groups = groupByProvider(models);
  const filtered = q ? models.filter((model) => specMatches(model, q)) : [];
  const limited = scope === "selected";
  // The last allowed model cannot be revoked: an empty list means "no
  // restriction", which is the opposite of what the UI would be showing.
  const locked = limited && allowed.length === 1;

  return (
    <>
      <p class="zl-set-sum">
        Models the agent may delegate to. Anything else is refused.
      </p>
      <div role="radiogroup" aria-label="Subagent models">
        <Option
          label="All models"
          desc="No restriction."
          on={!limited}
          disabled={!loaded}
          onPick={() => setScope("all")}
        />
        <Option
          label="Selected only"
          desc="Choose which ones below."
          on={limited}
          disabled={!loaded}
          onPick={() => setScope("selected")}
        />
      </div>
      {limited && (
        <>
          <label class="zl-set-filter">
            <svg viewBox="0 0 16 16" aria-hidden="true">
              <circle cx="7" cy="7" r="4.5" fill="none" stroke="currentColor" stroke-width="1.6" />
              <path d="M10.5 10.5L14 14" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" />
            </svg>
            <input
              type="search"
              value={query}
              onInput={(event) => setQuery(event.currentTarget.value)}
              placeholder="Filter models…"
              aria-label="Filter subagent models"
              autocomplete="off"
              autocorrect="off"
              autocapitalize="off"
              spellcheck={false}
            />
            {query && (
              <button type="button" class="zl-set-filter-x" aria-label="Clear filter" onClick={() => setQuery("")}>
                <XIcon />
              </button>
            )}
          </label>
          <div class="zl-set-tally">
            <span>{allowed.length} of {models.length} allowed</span>
            {locked && <span class="is-lock">last one — keep at least one</span>}
          </div>
          {q ? (
            filtered.length ? (
              <div role="group" aria-label="Allowed subagent models">
                {filtered.map((model) => (
                  <ModelToggle
                    key={model.id}
                    model={model}
                    allowed={allowed.includes(model.policyId)}
                    locked={locked}
                    onToggle={toggle}
                    showProvider
                  />
                ))}
              </div>
            ) : (
              <p class="zl-set-empty">No models match “{query.trim()}”</p>
            )
          ) : (
            <div role="group" aria-label="Allowed subagent models">
              {groups.map((group) => {
                const expanded = open === group.provider;
                const on = allowedCount(group.items, allowed);
                return (
                  <div class={`zl-set-prov${expanded ? " is-open" : ""}`} key={group.provider}>
                    <button
                      type="button"
                      class="zl-set-prov-row"
                      aria-expanded={expanded}
                      onClick={() => setOpen(expanded ? null : group.provider)}
                    >
                      <span class="zl-set-prov-mark" style={`--h:${providerHue(group.provider)}`} aria-hidden="true">
                        {(group.provider || "?").slice(0, 1)}
                      </span>
                      <span class="zl-set-prov-txt">
                        <span class="zl-set-prov-n">{group.provider}</span>
                        <span class="zl-set-prov-sub">
                          {group.items.map((model) => model.codename).slice(0, 3).join(", ")}
                        </span>
                      </span>
                      <span class={`zl-set-prov-n-on${on ? " is-on" : ""}`}>{on}/{group.items.length}</span>
                      <svg class="zl-set-prov-go" viewBox="0 0 12 12" aria-hidden="true">
                        <path d="M4 2.5L7.5 6 4 9.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
                      </svg>
                    </button>
                    {expanded && (
                      <div class="zl-set-prov-body">
                        {group.items.map((model) => (
                          <ModelToggle
                            key={model.id}
                            model={model}
                            allowed={allowed.includes(model.policyId)}
                            locked={locked}
                            onToggle={toggle}
                          />
                        ))}
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </>
      )}
    </>
  );
}

// A model and whether the agent may delegate to it. The switch is the one this
// sheet already uses: a permission you granted is a setting you chose, which
// is exactly what .zl-sw means on every other row here. The old
// implementation used a check in a box for this and a star for "pinned"; one
// shape for "a setting you chose" is fewer shapes to learn.
function ModelToggle({ model, allowed, locked, onToggle, showProvider }) {
  const label = `${model.codename}${model.sub ? ` ${model.sub}` : ""}`;
  return (
    <div class="zl-set-model">
      <span class="zl-set-model-dot" style={{ background: `var(--${model.accent})` }} aria-hidden="true" />
      <span class="zl-set-model-txt">
        <span class="zl-set-model-n" style={{ color: `var(--${model.accent})` }}>{model.codename}</span>
        {model.sub && <span class="zl-set-model-sub">{model.sub}</span>}
      </span>
      {showProvider && <span class="zl-set-model-prov">{model.provider}</span>}
      <Switch
        on={allowed}
        disabled={locked && allowed}
        label={`${allowed ? "Disallow" : "Allow"} ${label} for subagents`}
        onChange={(next) => onToggle(model.policyId, next)}
      />
    </div>
  );
}

// ── The devices page ───────────────────────────────────────────────────────
// Direction A, "Roster" (catalog/devices-lab.jsx, the round the owner chose).
// A device is a ROW in this sheet's own grammar — mark, name, one line of what
// it is, its action on the right — so the section costs the sheet no new
// vocabulary. Revoking arms in place: the row's right side becomes Cancel /
// Revoke, the two-press idiom the dossier's Delete already uses. Nothing
// floats over the sheet.
//
// Every reading comes from a field /api/pulse/devices really returns. There is
// no "this is the device in your hand" flag on the wire, so no row claims one.

const DEVICE_GLYPH = {
  phone: Smartphone,
  tablet: Tablet,
  computer: Laptop,
  unknown: MonitorSmartphone,
};

function DeviceGlyph({ label, size = 15 }) {
  const Icon = DEVICE_GLYPH[deviceKind(label)];
  return <Icon size={size} strokeWidth={1.7} aria-hidden="true" />;
}

function DeviceRow({ device, armed, busy, onArm, onDisarm, onRevoke }) {
  const state = deviceState(device);
  const gone = state !== ACTIVE;
  const soon = expiringSoon(device);
  return (
    <div class={`zl-set-dev${gone ? " is-gone" : ""}${armed ? " is-armed" : ""}`}>
      <span class="zl-set-dev-mark" aria-hidden="true">
        <DeviceGlyph label={device.label} />
      </span>
      <span class="zl-set-dev-txt">
        <span class="zl-set-dev-n">{device.label}</span>
        <span class="zl-set-dev-d">
          {deviceLine(device)}
          {!gone && (
            <span class={`zl-set-dev-left${soon ? " is-soon" : ""}`}>
              {" · "}{untilLabel(device.expires_at)} left
            </span>
          )}
        </span>
      </span>
      {gone ? (
        <span class="zl-set-dev-past">{state === REVOKED ? "Revoked" : "Expired"}</span>
      ) : armed ? (
        // The two answers, named. An armed row is a question, so both ways out
        // of it are on screen and the destructive one is the only red thing.
        <span class="zl-set-dev-ask" role="group" aria-label={`Revoke ${device.label}?`}>
          <button type="button" class="zl-set-dev-cancel" onClick={onDisarm}>Cancel</button>
          <button type="button" class="zl-set-dev-go" disabled={busy} onClick={onRevoke}>Revoke</button>
        </span>
      ) : (
        <button
          type="button"
          class="zl-set-dev-act"
          onClick={onArm}
          aria-label={`Revoke ${device.label}`}
        >
          Revoke
        </button>
      )}
    </div>
  );
}

function DevicesPage({ state, onClose }) {
  const { devices, loaded, failure, revoking, revoke } = state;
  const [armed, setArmed] = useState(null);
  const list = sortDevices(devices);

  if (loaded && failure) {
    // Honest and quiet. A refusal the policy INTENDS is not an error, so it
    // wears no red and no alarm: it says where the question is answered.
    return (
      <div class="zl-set-dev-note" role="status">
        <span class="zl-set-dev-note-mark" aria-hidden="true">
          <MonitorSmartphone size={20} strokeWidth={1.6} />
        </span>
        <p class="zl-set-dev-note-t">{failure.title}</p>
        <p class="zl-set-dev-note-d">{failure.detail}</p>
      </div>
    );
  }

  if (loaded && list.length === 0) {
    return (
      <div class="zl-set-dev-note">
        <span class="zl-set-dev-note-mark is-accent" aria-hidden="true">
          <Smartphone size={20} strokeWidth={1.6} />
        </span>
        <p class="zl-set-dev-note-t">No device is paired</p>
        <p class="zl-set-dev-note-d">Pair the moa app to reach this server without the token.</p>
        <button
          type="button"
          class="zl-set-dev-pair is-primary"
          onClick={() => { onClose?.(); openPulsePairing(); }}
        >
          <QrCode size={14} strokeWidth={1.8} aria-hidden="true" /> Pair a device…
        </button>
      </div>
    );
  }

  return (
    <>
      <p class="zl-set-sum">Apps that can open this moa without the server's token.</p>
      <div role="group" aria-label="Paired devices" aria-busy={!loaded} class="zl-set-card is-list">
        {list.map((device) => (
          <DeviceRow
            key={device.id}
            device={device}
            armed={armed === device.id}
            busy={revoking.includes(device.id)}
            onArm={() => setArmed(device.id)}
            onDisarm={() => setArmed(null)}
            onRevoke={() => { setArmed(null); revoke(device); }}
          />
        ))}
      </div>
      {loaded && (
        <button
          type="button"
          class="zl-set-dev-pair"
          onClick={() => { onClose?.(); openPulsePairing(); }}
        >
          <QrCode size={14} strokeWidth={1.8} aria-hidden="true" /> Pair a device…
        </button>
      )}
    </>
  );
}

// ── Remote MCP ─────────────────────────────────────────────────────────────
// Self-contained: it mounts only when its group is on screen, reads on mount
// and then every POLL_MS while mounted, so an approval request from a remote
// agent shows up without the owner reloading anything.

function CopyButton({ text, label }) {
  const [done, setDone] = useState(false);
  useEffect(() => {
    if (!done) return undefined;
    const timer = setTimeout(() => setDone(false), 1500);
    return () => clearTimeout(timer);
  }, [done]);
  return (
    <button
      type="button"
      class="zl-set-dev-act"
      aria-label={label}
      onClick={() => copyToClipboard(text).then((ok) => {
        if (ok) setDone(true);
        else addToast({ title: "Could not copy", type: "error" });
      })}
    >
      <Copy size={14} strokeWidth={1.8} aria-hidden="true" />
      {done ? "Copied" : "Copy"}
    </button>
  );
}

// The dot beside a watch's last delivery: sent is fine, a failure is red, a
// pause waits on the owner; anything else (waiting, expired) is quiet.
function watchTone(watch, line) {
  if (line.failed) return "bad";
  if (watch?.state === "paused") return "warn";
  if (watch?.last_status === "delivered" || watch?.state === "fired") return "ok";
  return "muted";
}

function RemoteMcpSection({ active }) {
  const [state, setState] = useState(null);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState([]);
  const [naming, setNaming] = useState(false);
  const [name, setName] = useState("");
  const [creating, setCreating] = useState(false);
  const [issued, setIssued] = useState(null);
  const [code, setCode] = useState("");
  const [approving, setApproving] = useState(false);
  // The request the typed code names, shown for confirmation before it is
  // approved: who asks and where it returns.
  const [found, setFound] = useState(null);
  const [hookForm, setHookForm] = useState(null);
  const [savingHook, setSavingHook] = useState(false);
  const [deletingHook, setDeletingHook] = useState(null);

  const refetch = () => api("GET", "/api/remote-mcp", undefined, { cache: "no-store" })
    .then((payload) => { setState(normalize(payload)); setFailed(false); })
    .catch(() => setFailed(true));

  useEffect(() => {
    if (!active) return undefined;
    let live = true;
    const read = () => {
      if (typeof document !== "undefined" && document.hidden) return;
      api("GET", "/api/remote-mcp", undefined, { cache: "no-store" })
        .then((payload) => { if (live) { setState(normalize(payload)); setFailed(false); } })
        .catch(() => { if (live) setFailed(true); });
    };
    read();
    const timer = setInterval(read, POLL_MS);
    return () => { live = false; clearInterval(timer); };
  }, [active]);

  const report = (title) => (error) => {
    addToast({ title, detail: String(error?.message || error), type: "error" });
  };
  const guard = (id, run) => {
    setBusy((ids) => [...ids, id]);
    return run().finally(() => setBusy((ids) => ids.filter((x) => x !== id)));
  };

  // A cut whose save failed still took effect: the server answers with what
  // holds and a warning, shown as is.
  const warn = (title, payload) => {
    if (payload?.warning) addToast({ title, detail: payload.warning, type: "error", sticky: true });
  };
  const setEnabled = (enabled) => {
    setState((s) => withEnabled(s, enabled));
    return api("PATCH", "/api/remote-mcp", { enabled })
      .then((payload) => {
        setState(normalize(payload));
        warn("Remote control is off, but not saved as asked", payload);
      })
      .catch((error) => {
        // Show what the server holds, never the state from before the tap.
        report("Could not change Remote control")(error);
        return refetch();
      });
  };
  const act = (id, path, title, warning) => guard(id, () => api("POST", path, {})
    .then((payload) => { warn(warning, payload); return refetch(); })
    .catch((error) => { report(title)(error); return refetch(); }));
  const revoke = (client) => act(client.id, `/api/remote-mcp/clients/${encodeURIComponent(client.id)}/revoke`, `Could not revoke ${client.name}`, `${client.name} is revoked, but not saved as asked`);
  const lookupCode = (event) => {
    event?.preventDefault?.();
    if (approving || !code.trim()) return;
    setApproving(true);
    api("POST", "/api/remote-mcp/authorizations/approve", { code: code.trim() })
      .then((payload) => setFound(payload))
      .catch(report("Could not find that code"))
      .finally(() => setApproving(false));
  };
  const cancelFound = () => { setFound(null); setCode(""); };
  const confirmFound = () => {
    if (approving) return;
    setApproving(true);
    api("POST", "/api/remote-mcp/authorizations/approve", { code: code.trim(), confirm: true })
      .then((payload) => {
        setFound(null);
        setCode("");
        addToast({ title: `${payload?.client_name || "The app"} can connect now`, detail: "Finish in the app's window." });
        return refetch();
      })
      .catch(report("Could not approve"))
      .finally(() => setApproving(false));
  };

  const setHookField = (key) => (event) => {
    const value = event.currentTarget.value;
    setHookForm((form) => ({ ...form, [key]: value }));
  };
  const addWebhook = (event) => {
    event?.preventDefault?.();
    if (savingHook || !hookForm) return;
    setSavingHook(true);
    const body = {
      name: hookForm.name.trim(),
      url: hookForm.url.trim(),
      secret: hookForm.secret,
      headers: webhookHeaders(hookForm.headerName, hookForm.headerValue) || {},
      default: false,
    };
    api("POST", "/api/remote-mcp/webhooks", body)
      .then(() => { setHookForm(null); return refetch(); })
      .catch(report("Could not add the webhook"))
      .finally(() => setSavingHook(false));
  };
  const testWebhook = (hook) => guard(hook.id, () => api("POST", `/api/remote-mcp/webhooks/${encodeURIComponent(hook.id)}/test`, {})
    .then((result) => {
      if (result?.ok) addToast({ title: `Test sent${result.status ? ` · ${result.status}` : ""}` });
      else addToast({ title: `Test to ${hook.name} failed`, detail: result?.error || "No answer", type: "error" });
      return refetch();
    })
    .catch((error) => { report(`Could not test ${hook.name}`)(error); return refetch(); }));
  const remove = (id, path, title) => guard(id, () => api("DELETE", path)
    .then(() => refetch())
    .catch((error) => { report(title)(error); return refetch(); }));
  const deleteWebhook = (hook) => {
    setDeletingHook(null);
    return remove(hook.id, `/api/remote-mcp/webhooks/${encodeURIComponent(hook.id)}`, `Could not delete ${hook.name}`);
  };
  const deleteWatch = (watch) => remove(watch.id, `/api/remote-mcp/watches/${encodeURIComponent(watch.id)}`, "Could not delete the watch");

  const createToken = (event) => {
    event?.preventDefault?.();
    if (creating) return;
    setCreating(true);
    api("POST", "/api/remote-mcp/tokens", { name: tokenName(name) })
      .then((payload) => {
        setIssued({ name: payload?.client?.name || tokenName(name), token: payload?.token || "" });
        setNaming(false);
        setName("");
        return refetch();
      })
      .catch(report("Could not create the token"))
      .finally(() => setCreating(false));
  };

  if (!state) {
    return failed
      ? <p class="zl-set-sum">Could not read Remote MCP. Check the connection and try again.</p>
      : <p class="zl-set-sum" aria-busy="true">…</p>;
  }
  if (!state.configured) return <p class="zl-set-sum">{CONFIG_HINT}</p>;

  const clients = sortClients(state.clients);
  return (
    <>
      {found ? (
        <div class="zl-set-rm-ask" role="group" aria-label="Confirm the connection">
          <p class="zl-set-rm-ask-t">Connect {found.client_name}?</p>
          <p class="zl-set-rm-ask-d">It will act as you. It returns to <strong>{found.redirect_host || "an unknown site"}</strong>: continue only if you started this there.</p>
          <span class="zl-set-dev-ask is-block">
            <button type="button" class="zl-set-dev-cancel" onClick={cancelFound}>Cancel</button>
            <button type="button" class="zl-set-rm-approve is-primary" disabled={approving} onClick={confirmFound}>Connect</button>
          </span>
        </div>
      ) : (
      <form class="zl-set-rm-ask" onSubmit={lookupCode} aria-label="Approve a connection">
        <p class="zl-set-rm-ask-t">Connect an app</p>
        <p class="zl-set-rm-ask-d">Enter the code its sign-in page shows.</p>
        <span class="zl-set-rm-new">
          <Field
            class="zl-set-rm-name zl-set-rm-codein"
            value={code}
            placeholder="ABCD-1234"
            aria-label="Connection code"
            maxLength={20}
            autoComplete="off"
            autoCapitalize="characters"
            spellcheck={false}
            onInput={(event) => setCode(event.currentTarget.value)}
          />
          <button type="submit" class="zl-set-rm-approve is-primary" disabled={approving || !code.trim()}>Continue</button>
        </span>
      </form>
      )}

      <div class="zl-set-card">
        <Row label="Remote control" hint="Off cuts every client at once">
          <Switch on={state.enabled} onChange={setEnabled} label="Remote control" />
        </Row>
        {state.url && (
          <Row label="MCP URL" hint={<span class="zl-set-rm-url zl-data">{state.url}</span>}>
            <CopyButton text={state.url} label="Copy MCP URL" />
          </Row>
        )}
      </div>

      <div class="zl-set-rm-head">
        <span class="zl-set-k">Clients</span>
        {!naming && !issued && (
          <button type="button" class="zl-set-rm-add" onClick={() => setNaming(true)}>
            <Plus size={14} strokeWidth={1.9} aria-hidden="true" />New token
          </button>
        )}
      </div>

      {naming && (
        <form class="zl-set-rm-new" onSubmit={createToken}>
          <Field
            class="zl-set-rm-name"
            value={name}
            placeholder="Script"
            aria-label="Token name"
            maxLength={60}
            autoFocus
            onInput={(event) => setName(event.currentTarget.value)}
          />
          <span class="zl-set-dev-ask is-block">
            <button type="button" class="zl-set-dev-cancel" onClick={() => { setNaming(false); setName(""); }}>Cancel</button>
            <button type="submit" class="zl-set-rm-approve" disabled={creating}>Create</button>
          </span>
        </form>
      )}

      {issued && (
        <div class="zl-set-rm-issued" role="status">
          <p class="zl-set-rm-ask-t">Token for {issued.name}</p>
          <p class="zl-set-rm-token zl-data">{issued.token}</p>
          <p class="zl-set-rm-ask-d">Copy it now: you won't see it again.</p>
          <span class="zl-set-dev-ask is-block">
            <CopyButton text={issued.token} label="Copy token" />
            <button type="button" class="zl-set-dev-cancel" onClick={() => setIssued(null)}>Done</button>
          </span>
        </div>
      )}

      {clients.length === 0 ? (
        <p class="zl-set-sum">No remote client is connected.</p>
      ) : (
        <div role="group" aria-label="Remote clients" class="zl-set-card is-list">
          {clients.map((client) => (
            <div class="zl-set-dev" key={client.id}>
              <span class="zl-set-dev-txt">
                <span class="zl-set-dev-n">
                  {client.name} <span class="zl-set-rm-kind">{kindLabel(client.kind)}</span>
                </span>
                <span class="zl-set-dev-d">
                  {lastUsedLine(client)}{client.last_action ? ` · ${client.last_action}` : ""}
                </span>
              </span>
              <button
                type="button"
                class="zl-set-dev-act is-danger"
                disabled={busy.includes(client.id)}
                aria-label={`Revoke ${client.name}`}
                onClick={() => revoke(client)}
              >
                Revoke
              </button>
            </div>
          ))}
        </div>
      )}

      <div class="zl-set-rm-head">
        <span class="zl-set-k">Webhooks</span>
        {!hookForm && (
          <button type="button" class="zl-set-rm-add" onClick={() => setHookForm({ name: "", url: "", secret: "", headerName: "", headerValue: "" })}>
            <Plus size={14} strokeWidth={1.9} aria-hidden="true" />Add webhook
          </button>
        )}
      </div>

      {hookForm && (
        <form class="zl-set-rm-new zl-set-rm-form" onSubmit={addWebhook} aria-label="Add a webhook">
          <Field class="zl-set-rm-name" value={hookForm.name} placeholder="Grok routine" aria-label="Webhook name" maxLength={60} autoFocus onInput={setHookField("name")} />
          <Field class="zl-set-rm-name" value={hookForm.url} placeholder="https://…" aria-label="Webhook URL" inputMode="url" autoComplete="off" autoCapitalize="none" spellcheck={false} onInput={setHookField("url")} />
          <Field class="zl-set-rm-name" type="password" value={hookForm.secret} placeholder="Secret (optional)" aria-label="Signing secret" autoComplete="off" onInput={setHookField("secret")} />
          <p class="zl-set-rm-ask-d">The secret signs each alert.</p>
          <Field class="zl-set-rm-name" value={hookForm.headerName} placeholder="Authorization" aria-label="Header name" autoComplete="off" autoCapitalize="none" spellcheck={false} onInput={setHookField("headerName")} />
          <Field class="zl-set-rm-name" type="password" value={hookForm.headerValue} placeholder="Bearer …" aria-label="Header value" autoComplete="off" onInput={setHookField("headerValue")} />
          <span class="zl-set-dev-ask is-block">
            <button type="button" class="zl-set-dev-cancel" onClick={() => setHookForm(null)}>Cancel</button>
            <button type="submit" class="zl-set-rm-approve" disabled={savingHook || !hookForm.name.trim() || !hookForm.url.trim()}>Add</button>
          </span>
        </form>
      )}

      {state.webhooks.length === 0 ? (
        <p class="zl-set-sum">No webhooks yet. Add one so connected apps can alert you.</p>
      ) : (
        <div role="group" aria-label="Webhooks" class="zl-set-card is-list">
          {state.webhooks.map((hook) => {
            const line = webhookLine(hook);
            return (
              <div class="zl-set-dev is-stacked" key={hook.id}>
                <span class="zl-set-dev-txt">
                  <span class="zl-set-dev-n">
                    {hook.name}{hook.default && <span class="zl-set-rm-kind">Default</span>}
                  </span>
                  {line.meta && <span class="zl-set-dev-d zl-set-rm-wrap">{line.meta}</span>}
                  {line.status && (
                    <span class="zl-set-dev-d zl-set-rm-wrap">
                      <StateDot tone={line.failed ? "bad" : hook.last_at ? "ok" : "muted"}>{line.status}</StateDot>
                    </span>
                  )}
                  {deletingHook === hook.id && (
                    <span class="zl-set-rm-ask-d">{deleteWebhookPrompt(hook)}</span>
                  )}
                </span>
                {deletingHook === hook.id ? (
                  <span class="zl-set-dev-ask">
                    <button type="button" class="zl-set-dev-cancel" onClick={() => setDeletingHook(null)}>Cancel</button>
                    <button type="button" class="zl-set-dev-go" disabled={busy.includes(hook.id)} onClick={() => deleteWebhook(hook)}>Delete</button>
                  </span>
                ) : (
                  <span class="zl-set-dev-acts">
                    <button type="button" class="zl-set-dev-act" disabled={busy.includes(hook.id)} aria-label={`Test ${hook.name}`} onClick={() => testWebhook(hook)}>
                      <Send size={13} strokeWidth={1.8} aria-hidden="true" />Test
                    </button>
                    <button
                      type="button"
                      class="zl-set-dev-act is-danger"
                      disabled={busy.includes(hook.id)}
                      aria-label={`Delete ${hook.name}`}
                      onClick={() => (hook.watches > 0 ? setDeletingHook(hook.id) : deleteWebhook(hook))}
                    >
                      Delete
                    </button>
                  </span>
                )}
              </div>
            );
          })}
        </div>
      )}

      <div class="zl-set-rm-head">
        <span class="zl-set-k">Watches</span>
      </div>
      {state.watches.length === 0 ? (
        <p class="zl-set-sum">No watches. A connected app creates them when you ask it to tell you about something.</p>
      ) : (
        <div role="group" aria-label="Watches" class="zl-set-card is-list">
          {state.watches.map((watch) => {
            const line = watchLine(watch);
            return (
              <div class="zl-set-dev" key={watch.id}>
                <span class="zl-set-dev-txt">
                  <span class="zl-set-dev-n">{watchTitle(watch)}</span>
                  {line.meta && <span class="zl-set-dev-d zl-set-rm-wrap">{line.meta}</span>}
                  {line.status && (
                    <span class="zl-set-dev-d zl-set-rm-wrap">
                      <StateDot tone={watchTone(watch, line)}>{line.status}</StateDot>
                    </span>
                  )}
                </span>
                <button type="button" class="zl-set-dev-act is-danger" disabled={busy.includes(watch.id)} aria-label={`Delete watch ${watchTitle(watch)}`} onClick={() => deleteWatch(watch)}>Delete</button>
              </div>
            );
          })}
        </div>
      )}

      {state.activity.length > 0 && (
        <details class="zl-set-rm-log zl-set-card">
          <summary>{activitySummary(state.activity)}</summary>
          <ul>
            {state.activity.map((entry, index) => (
              <li key={`${entry.at}-${index}`} class={entry.ok ? "" : "is-failed"}>
                <span class="zl-set-rm-when">{activityWhen(entry)}</span>
                <span class="zl-set-rm-what">{activityLine(entry)}{entry.ok ? "" : " · failed"}</span>
              </li>
            ))}
          </ul>
        </details>
      )}
    </>
  );
}

// ── Passwords saved on this iPhone ─────────────────────────────────────────
// Native app only: the list lives in the iPhone's Keychain and is read through
// window.moaSavedSecrets. On the web the bridge does not exist, so there is no
// row and no page. Nothing here ever holds a value — the bridge's list carries
// none.

function useSavedSecrets(active) {
  const bridge = savedSecretsBridge();
  const [items, setItems] = useState([]);
  const [loaded, setLoaded] = useState(false);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    if (!active || !bridge) return undefined;
    let live = true;
    listSaved(bridge)
      .then((list) => { if (live) { setItems(list); setFailed(false); setLoaded(true); } })
      .catch(() => { if (live) { setFailed(true); setLoaded(true); } });
    return () => { live = false; };
  }, [active]);

  const report = (title) => (error) => {
    addToast({ title, detail: String(error?.message || error), type: "error" });
  };
  const forget = (alias) => bridge.forget({ alias })
    .then(() => setItems((list) => withoutAlias(list, alias)))
    .catch(report("Could not forget this password"));
  const forgetAll = () => bridge.forgetAll()
    .then(() => setItems([]))
    .catch(report("Could not forget the saved passwords"));

  return { available: !!bridge, items, loaded, failed, forget, forgetAll };
}

function SavedSecretsPage({ state }) {
  const { items, loaded, failed, forget, forgetAll } = state;
  const [armed, setArmed] = useState(false);
  const list = sortSaved(items);

  if (loaded && failed) {
    return (
      <div class="zl-set-dev-note" role="status">
        <span class="zl-set-dev-note-mark" aria-hidden="true"><KeyRound size={20} strokeWidth={1.6} /></span>
        <p class="zl-set-dev-note-t">Could not read the saved passwords</p>
        <p class="zl-set-dev-note-d">Close Settings and open it again.</p>
      </div>
    );
  }
  if (loaded && list.length === 0) {
    return (
      <div class="zl-set-dev-note">
        <span class="zl-set-dev-note-mark is-accent" aria-hidden="true"><KeyRound size={20} strokeWidth={1.6} /></span>
        <p class="zl-set-dev-note-t">No saved passwords</p>
        <p class="zl-set-dev-note-d">Turn on Save on this iPhone when a password card asks for one.</p>
      </div>
    );
  }
  return (
    <>
      <span class="zl-set-k is-page">Passwords saved on this iPhone</span>
      <div role="group" aria-label="Passwords saved on this iPhone" aria-busy={!loaded}>
        {list.map((item) => (
          <div class="zl-set-dev" key={item.alias}>
            <span class="zl-set-dev-txt">
              <span class="zl-set-dev-n">{item.alias}</span>
              <span class="zl-set-dev-d" title={savedLine(item)}>{savedLine(item)}</span>
            </span>
            <button
              type="button"
              class="zl-set-dev-act is-forget"
              onClick={() => forget(item.alias)}
              aria-label={`Forget ${item.alias}`}
            >
              Forget
            </button>
          </div>
        ))}
      </div>
      <p class="zl-set-sum">Each use needs Face ID and your Allow on a card. Other devices don't see these.</p>
      {loaded && (armed ? (
        <div class="zl-set-dev-ask is-block" role="group" aria-label="Forget all saved passwords?">
          <button type="button" class="zl-set-dev-cancel" onClick={() => setArmed(false)}>Cancel</button>
          <button type="button" class="zl-set-dev-go" onClick={() => { setArmed(false); forgetAll(); }}>Forget all</button>
        </div>
      ) : (
        <button type="button" class="zl-set-dev-pair is-forget-all" onClick={() => setArmed(true)}>Forget all</button>
      ))}
    </>
  );
}

// ── The place ──────────────────────────────────────────────────────────────

// One row of the root (phone) or of the column (desktop): a group, with its
// icon and, on the phone, a one-line reading of what is inside. The reading is
// amber only when something in the group waits for the owner.
const GROUP_ICON = {
  "providers-models": Cpu,
  conversations: MessagesSquare,
  "voice-devices": Phone,
  about: Info,
};

// The notice that leads the root and the pane when a provider needs the owner.
// One compact row, one action: Fix lands on that provider.
function AttentionNotice({ notice, onFix }) {
  return (
    <div class="zl-set-notice" role="status">
      <span class="zl-set-notice-dot" aria-hidden="true" />
      <span class="zl-set-notice-txt">
        <strong>{notice.title}</strong>
        {notice.detail && <> {notice.detail}</>}
      </span>
      <button type="button" class="zl-set-notice-go" onClick={onFix}>Fix</button>
    </div>
  );
}

// A titled list of rows: the label above, the rows in one card with hairlines
// between them, an optional note under it.
export function Section({ label, note, children }) {
  return (
    <section class="zl-set-sec">
      {label && <span class="zl-set-k">{label}</span>}
      {children}
      {note && <p class="zl-set-note-under">{note}</p>}
    </section>
  );
}

// The pages under the one Settings opens on. The phone's stack always has the
// index at its bottom, so the first page it opens on still slides back to it.
function initialTrail(initialPage, phone) {
  const parent = GROUP_OF[initialPage];
  if (phone) return initialPage === "root" ? [] : parent ? ["root", parent] : ["root"];
  return parent ? [parent] : [];
}

export function GlobalSettings({
  soundEnabled, version = null, phone = false, open = true, onClose, initialPage = "root",
  // A request to open on Providers with one provider in focus (see
  // data/providers.js openProviderSettings): { seq, provider, returnSessionId }.
  providerFocus = null, onReturnToSession,
}) {
  const [page, setPage] = useState(initialPage);
  // Pages already walked through, so ‹ and Esc return to the page that opened
  // this one (Voice → Providers goes back to Voice) rather than to the root.
  const trail = useRef(null);
  if (trail.current === null) trail.current = initialTrail(initialPage, phone);
  const goTo = (next) => {
    if (next === "root" || (!phone && isGroup(next))) trail.current = [];
    else trail.current.push(page);
    setPage(next);
  };
  const goBack = () => {
    const prev = trail.current.pop();
    setPage(prev || "root");
  };
  const titleRef = useRef(null);
  const subTitleRef = useRef(null);
  // The desktop has no root: the column is always there, and "root" reads as
  // its first group. The phone's root is the list of groups.
  const shown = !phone && page === "root" ? SETTINGS_GROUPS[0] : page;
  const group = [...trail.current, shown].reverse().find(isGroup) || (shown === "root" ? null : GROUP_OF[shown]) || SETTINGS_GROUPS[0];
  // On the phone a group is a page (‹, Esc and the edge go back to the list);
  // on the desktop a group is a column entry and only its own pages are deeper.
  const deep = phone ? shown !== "root" : !isGroup(shown);
  // A page goes back from the left edge on the phone; the root has ☰ and no
  // edge gesture.
  // On the phone Settings is a navigation stack: the page on top slides back to
  // reveal the page that pushed it (the index, or a group under one of its own
  // pages), which stays mounted behind it, shifted and dimmed.
  const parentRef = useRef(null);
  const entered = useRef({ top: null, push: false, stack: [] });
  const edge = useEdgeSwipeBack({ onBack: goBack, parentRef });
  useEffect(() => { if (phone) setPlaceSub(deep); }, [phone, deep]);
  useEffect(() => () => { if (phone) setPlaceSub(false); }, [phone]);
  // `providerFocus.seq` re-pushes the page even when Settings was left on it.
  // Reopening Settings starts from where it was asked to, not from a stale subpage.
  useEffect(() => {
    trail.current = initialTrail(initialPage, phone);
    setPage(initialPage);
  }, [initialPage, providerFocus?.seq, open]);
  const providerStatus = useProviderStatus();
  const notice = attentionNotice(providerStatus);
  // The provider Fix lands on (or the one a session's error asked for).
  const [fixFocus, setFixFocus] = useState("");
  const fix = () => {
    setFixFocus(notice?.focus || "");
    goTo("providers-models");
  };

  const compactAt = useCompactAt(open);
  const strategy = useCompactStrategy(open);
  const compactModel = useCompactModel(open);
  const subagents = useSubagentModels(open);
  const dreaming = useDreamingModels(open);
  const keepAlive = useKeepAlive(open);
  const devices = useDevices(open);
  const saved = useSavedSecrets(open);
  const voiceSettings = useVoiceSettings(open);
  const eventHooks = useStore(hooksSlice);
  useEffect(() => { if (open) loadEventHooks(); }, [open]);

  // A row of Calls from owners opens that owner's own page, where its level lives.
  const editOwner = (owner) => {
    if (!openOwnerConversation(owner)) return;
    openSessionPanel(owner.session_id, "ownerEdit");
    onClose?.();
  };

  const [push, setPush] = useState(getPushState());
  useEffect(() => subscribePushState(setPush), []);
  const pushOn = push === "subscribed";
  const pushBusy = push === "unsupported" || push === "denied" || push === "busy";
  const PUSH_HINT = {
    unsupported: "Not available in this browser.",
    default: "Push, even when moa is closed.",
    denied: "Blocked — enable it in the browser's settings.",
    subscribed: "Push, even when moa is closed.",
    busy: "Applying…",
  };

  // The listener below is bound per [open, deep, phone]; the way back it
  // calls must be this render's, not the one it was bound in.
  const backRef = useRef(goBack);
  backRef.current = phone ? edge.back : goBack;

  // Escape steps back one page and, on the root, leaves the place. Anything
  // layered over Settings (a sheet, the palette) answers its own Escape first.
  useEffect(() => {
    if (!open) return undefined;
    const onKey = (event) => {
      if (event.key !== "Escape" || event.defaultPrevented || hasBlockingOverlay()) return;
      if (deep) {
        event.preventDefault();
        event.stopPropagation();
        backRef.current();
      } else if (!phone) {
        event.preventDefault();
        onClose?.();
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open, deep, phone]);

  // Focus follows a page change, so a
  // keyboard is never left behind on the row that pushed the page. The head's
  // TITLE takes it, not the sheet and not the first control: focusing a button
  // programmatically makes Chromium paint its :focus-visible ring, and a close
  // button wearing a ring the moment the panel opens reads as "you are about
  // to close this". The title is not interactive, so it announces where you
  // are and rings nothing.
  useEffect(() => {
    if (!open) return;
    // preventScroll: on the phone the new page is still sliding in from the
    // right when this runs, and a scrolling focus would yank the whole stack
    // sideways to bring the title into view.
    (!phone && deep ? subTitleRef : titleRef).current?.focus?.({ preventScroll: true });
  }, [open, shown, group]);

  if (!open) return null;

  const focusedProvider = fixFocus || providerFocus?.provider || "";
  const rootNotice = notice && (
    <AttentionNotice notice={notice} onFix={fix} />
  );

  const groupValue = {
    "providers-models": providersGroupValue(providerStatus),
    conversations: compactAt.loaded ? (compactAt.tokens > 0 ? `Compact at ${compactAtValue(compactAt.tokens, true)}` : "Automatic compaction") : "…",
    "voice-devices": [
      voiceSettings.loaded ? voiceValue(voiceSettings.status, true) : null,
      devices.loaded && !devices.failure ? devicesValue(devices.devices, true, false) : null,
    ].filter(Boolean).join(" · ") || "…",
    about: version?.current || "—",
  };

  const groupRow = (id) => (
    <GroupRow
      key={id}
      id={id}
      value={groupValue[id]}
      attention={id === "providers-models" && providerStatus.attentionCount > 0}
      active={!phone && group === id}
      onOpen={() => goTo(id)}
    />
  );

  const calls = voiceSettings.status?.backend_model
    ? backendModelName(voiceSettings.models, voiceSettings.status.backend_model)
    : null;

  const groups = {
    "providers-models": (
      <>
        <Section label="Sign-ins">
          <ProvidersPage
            focusProvider={focusedProvider}
            returnSessionId={providerFocus?.returnSessionId || ""}
            onReturn={onReturnToSession ? (id) => { onClose?.(); onReturnToSession(id); } : undefined}
          />
        </Section>
        <Section label="Models by role">
          <div class="zl-set-card">
            <Row
              label="Summaries"
              hint="The model that writes the summary when a chat compacts."
              value={compactModel.loaded ? summaryValue(compactModel) : null}
              loading={!compactModel.loaded}
              onOpen={() => goTo("compact-model")}
              pageLabel={SETTINGS_PAGES["compact-model"]}
            />
            <Row
              label="Dreaming · read"
              hint="The model that reads what changed."
              value={rowValue(dreaming.policy, "reader")}
              loading={!dreaming.loaded}
              onOpen={() => goTo("dreaming-reader")}
              pageLabel={SETTINGS_PAGES["dreaming-reader"]}
            />
            <Row
              label="Dreaming · organize"
              hint="The model that writes the sheets."
              value={rowValue(dreaming.policy, "organizer")}
              loading={!dreaming.loaded}
              onOpen={() => goTo("dreaming-organizer")}
              pageLabel={SETTINGS_PAGES["dreaming-organizer"]}
            />
            {calls && (
              <Row
                label="Calls"
                hint="The model that works for you during a call."
                value={calls}
                onOpen={() => goTo("voice-model")}
                pageLabel={SETTINGS_PAGES["voice-model"]}
              />
            )}
            <Row
              label="Subagents may use"
              hint="Anything else is refused."
              value={subagentValue(subagents)}
              loading={!subagents.loaded}
              onOpen={() => goTo("subagent-models")}
              pageLabel={SETTINGS_PAGES["subagent-models"]}
            />
          </div>
        </Section>
      </>
    ),
    conversations: (
      <>
        <Section label="Compaction">
          <div class="zl-set-card">
            <Row
              label="Before compacting"
              hint="How full the window gets before moa summarizes."
              value={compactAtValue(compactAt.tokens, compactAt.loaded)}
              loading={!compactAt.loaded}
              onOpen={() => goTo("compact-at")}
              pageLabel={SETTINGS_PAGES["compact-at"]}
            />
            <Row
              label="Before the limit"
              hint="What the agent is told before it happens."
              value={strategyValue(strategy.strategy, strategy.loaded)}
              loading={!strategy.loaded}
              onOpen={() => goTo("compact-strategy")}
              pageLabel={SETTINGS_PAGES["compact-strategy"]}
            />
          </div>
        </Section>
        <Section label="Cache keep-alive" note="Keeps idle conversations ready so the next message is cheaper.">
          <div class="zl-set-card">
            <Row label="Owners" hint="Your owner conversations.">
              <Switch on={keepAlive.owner} disabled={!keepAlive.loaded} onChange={(on) => keepAlive.setRole("owner", on)} label="Keep owners ready" />
            </Row>
            <Row label="Sessions" hint="Your other conversations.">
              <Switch on={keepAlive.session} disabled={!keepAlive.loaded} onChange={(on) => keepAlive.setRole("session", on)} label="Keep sessions ready" />
            </Row>
            <Row label="Subagents" hint="While they wait on a tool.">
              <Switch on={keepAlive.subagent} disabled={!keepAlive.loaded} onChange={(on) => keepAlive.setRole("subagent", on)} label="Keep subagents waiting on a tool ready" />
            </Row>
            <Row label="Spent today" value={keepAlive.loaded ? formatUsd(keepAlive.spent) : null} loading={!keepAlive.loaded} />
            <Row label="Saved today" hint="Estimated, on messages that found it ready." value={keepAlive.loaded ? formatUsd(keepAlive.saved) : null} loading={!keepAlive.loaded} />
          </div>
        </Section>
        <Section label="Events">
          <div class="zl-set-card">
            <Row
              label="Hooks"
              hint="Let other services send events to moa."
              value={hooksValue(eventHooks)}
              attention={brokenHooks(eventHooks.hooks).length}
              onOpen={() => openEventHooks()}
              pageLabel="Hooks in Events"
            />
          </div>
        </Section>
      </>
    ),
    "voice-devices": (
      <>
        <Section label="Calls">
          <VoicePage state={voiceSettings} onProviders={() => goTo("providers-models")} onEditOwner={editOwner} />
        </Section>
        <Section label="This device">
          <div class="zl-set-card">
            <Row label="Sound" hint="A chime when a session needs you.">
              <Switch on={!!soundEnabled} onChange={toggleSound} label="Notification sound" />
            </Row>
            <Row label="Notifications" hint={PUSH_HINT[push]}>
              <Switch
                on={pushOn}
                disabled={pushBusy}
                onChange={(next) => (next ? enablePush() : disablePush())}
                label="Push notifications on this device"
              />
            </Row>
            {saved.available && (
              <Row
                label="Saved passwords"
                hint="Kept on this iPhone, behind Face ID."
                value={savedValue(saved.items.length, saved.loaded)}
                loading={!saved.loaded}
                onOpen={() => goTo("saved-secrets")}
                pageLabel={SETTINGS_PAGES["saved-secrets"]}
              />
            )}
          </div>
        </Section>
        <Section label="Paired devices">
          <DevicesPage state={devices} onClose={onClose} />
        </Section>
        <Section label="Remote MCP">
          <RemoteMcpSection active={open} />
        </Section>
      </>
    ),
    about: <AboutVersion version={version} label="Version" />,
  };

  // A choice made on a page returns to the page that pushed it: on the phone
  // with the same slide as ‹, so a pick never makes the stack jump.
  const done = () => (phone ? edge.back() : goBack());
  const subPage = (id) => (
    <>
      {id === "compact-at" && <CompactAtPage state={compactAt} />}
      {id === "compact-strategy" && <CompactStrategyPage state={strategy} onDone={done} />}
      {id === "compact-model" && <CompactModelPage state={compactModel} onDone={done} />}
      {id === "subagent-models" && <SubagentModelsPage state={subagents} />}
      {ROLES.map((role) => id === `dreaming-${role}` && (
        <DreamingModelPage key={role} state={dreaming} role={role} onDone={done} />
      ))}
      {id === "saved-secrets" && <SavedSecretsPage state={saved} />}
      {id === "voice-model" && <VoiceModelPage state={voiceSettings} onDone={done} />}
    </>
  );

  // The page's title and its way back, for the phone head and the desktop pane.
  const backButton = (
    <button type="button" class="zl-set-back" onClick={phone ? edge.back : goBack} aria-label="Back to settings">
      <BackIcon />
    </button>
  );

  if (phone) {
    // The stack's two visible levels: the page on top and the one under it.
    // Keyed by page, so the page that pushed another is the SAME element
    // moved under it, never remounted, and comes back exactly as it was left.
    const stack = [...trail.current, shown];
    const top = stack[stack.length - 1];
    const under = stack.length > 1 ? stack[stack.length - 2] : null;
    // A page slides in when it is pushed; a page uncovered by going back is
    // already where it belongs and must not.
    if (entered.current.top !== top) {
      entered.current = { top, push: entered.current.top !== null && !entered.current.stack.includes(top), stack };
    } else {
      entered.current.stack = stack;
    }
    const layer = (id, isTop) => (
      <div
        key={id}
        class={`zl-set-layer${isTop ? " is-top" : " is-under"}${isTop && entered.current.push ? " is-entering" : ""}${isTop && edge.dragging ? " is-swiping" : ""}`}
        data-page={id}
        ref={isTop ? edge.screenRef : parentRef}
        aria-hidden={isTop ? undefined : "true"}
        inert={isTop ? undefined : true}
        {...(isTop && under ? edge.swipeBind : {})}
      >
        <div class={`zl-set-head${id !== "root" ? " is-sub" : ""}`}>
          {id !== "root" ? (
            <>
              {isTop ? backButton : <span class="zl-set-back" aria-hidden="true"><BackIcon /></span>}
              <span class="zl-set-title" ref={isTop ? titleRef : undefined} tabIndex={isTop ? -1 : undefined}>{SETTINGS_PAGES[id]}</span>
            </>
          ) : (
            <>
              <PlaceMenu />
              <span class="zl-set-title is-root" ref={isTop ? titleRef : undefined} tabIndex={isTop ? -1 : undefined}>Settings</span>
            </>
          )}
        </div>
        {id === "root" ? (
          <div class="zl-set-body">
            {rootNotice}
            <div class="zl-set-card is-groups">{SETTINGS_GROUPS.map(groupRow)}</div>
          </div>
        ) : isGroup(id) ? (
          <div class="zl-set-body">{groups[id]}</div>
        ) : (
          <div class="zl-set-body is-sub">{subPage(id)}</div>
        )}
      </div>
    );
    return (
      <section class="zl-set zl-set-place is-phone" aria-label="Settings">
        {under && layer(under, false)}
        {layer(top, true)}
      </section>
    );
  }

  const content = deep ? (
    <div class="zl-set-body is-sub" key={shown}>{subPage(shown)}</div>
  ) : (
    <div class="zl-set-body" key={shown}>
      {shown === "providers-models" && rootNotice}
      {groups[shown]}
    </div>
  );

  return (
    <section class="zl-set zl-set-place is-desk" aria-label="Settings">
      <div class="zl-set-head">
        <span class="zl-set-title is-root" ref={titleRef} tabIndex={-1}>Settings</span>
      </div>
      <div class="zl-set-split">
        <nav class="zl-set-nav" aria-label="Settings groups">
          {SETTINGS_GROUPS.map(groupRow)}
        </nav>
        <div class="zl-set-pane">
          {deep && (
            <div class="zl-set-subhead">
              {backButton}
              <span class="zl-set-title" key={shown} ref={subTitleRef} tabIndex={-1}>{SETTINGS_PAGES[shown]}</span>
            </div>
          )}
          {content}
        </div>
      </div>
    </section>
  );
}

function GroupRow({ id, value, attention, active, onOpen }) {
  const Icon = GROUP_ICON[id];
  return (
    <button
      type="button"
      class={`zl-set-group${active ? " is-active" : ""}`}
      aria-current={active ? "page" : undefined}
      onClick={onOpen}
    >
      <Icon size={18} strokeWidth={1.6} aria-hidden="true" />
      <span class="zl-set-group-l">{SETTINGS_PAGES[id]}</span>
      {value && <span class={`zl-set-group-v${attention ? " is-attn" : ""}`}>{value}</span>}
      {attention && <span class="zl-set-group-dot" aria-hidden="true" />}
      <span class="zl-set-caret" aria-hidden="true">›</span>
    </button>
  );
}

export const RELEASES_URL = "https://github.com/e-aleixandre/moa/releases/latest";

// AboutVersion — the build this server runs, in full, and the newer release
// when there is one. It lived in the sidebar foot until the chip outgrew it;
// the foot keeps only a dot on the gear that opens this.
export function AboutVersion({ version, label = "About" }) {
  const current = version?.current || null;
  const latest = version?.latest || null;
  const update = !!(version?.update_available && latest);
  return (
    <div class="zl-set-sec">
      <span class="zl-set-k">{label === "Version" ? "This server" : label}</span>
      <div class="zl-set-card">
        <div class="zl-set-row is-static">
          <span class="zl-set-l">Version</span>
          <span class="zl-set-v zl-data">{current || "—"}</span>
        </div>
        {update && (
          <div class="zl-set-row is-static">
            <span class="zl-set-l">
              Update available
              <em>{latest} is out.</em>
            </span>
            <a class="zl-set-v zl-set-link" href={RELEASES_URL} target="_blank" rel="noreferrer">
              See {latest}
            </a>
          </div>
        )}
        <div class="zl-set-row is-static">
          <span class="zl-set-l">Release notes</span>
          <a class="zl-set-v zl-set-link is-quiet" href={RELEASES_URL} target="_blank" rel="noreferrer">
            Open on GitHub
          </a>
        </div>
      </div>
    </div>
  );
}

// The row's reading for the summarizing model: the model's NAME when one was
// chosen, and the word otherwise. summaryLabel writes the full sentence for
// the page; the row has one slot and needs the answer, not the sentence.
function summaryValue({ spec, choices }) {
  if (!isCustom(spec)) return "Session model";
  const match = choices.find((choice) => choice.spec === spec);
  return match?.name || spec;
}
