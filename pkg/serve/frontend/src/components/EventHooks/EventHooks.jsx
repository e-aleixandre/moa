import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { Copy, Folder, Inbox, MessageSquare, Plus, TriangleAlert } from "lucide-preact";
import { useStore } from "../../hooks/useStore.js";
import { useEdgeSwipeBack } from "../../hooks/useEdgeSwipeBack.js";
import { hasBlockingOverlay } from "../../data/overlays.js";
import { setPlaceSub } from "../../data/places.js";
import { store } from "../../data/store.js";
import { useSavedSessions } from "../../hooks/useEnsureSession.js";
import { ownersSlice } from "../../data/owners.js";
import { ownerState } from "../../data/owners-model.js";
import { ordinarySessions } from "../../data/util/project-sessions.js";
import { copyToClipboard, projectLabel, sessionTitle, shortPath } from "../../data/util/format.js";
import { addToast } from "../../data/notifications.js";
import {
  closeEventHooks, copyHookUrl, createEventHook, deleteEventHook, hookAddress, hooksSlice,
  loadEventHooks, reasonOf, renewEventHookSecret, saveEventHook, savePublicUrl,
} from "../../data/event-hooks.js";
import { Field } from "../../primitives/Field/Field.jsx";
import { OwnerAvatarFor } from "../Owners/OwnerAvatar.jsx";
import { Row, Section, Switch } from "../GlobalSettings/GlobalSettings.jsx";
import { ModelStep, modelNameOf, useEventCreateModels } from "../InboxView/InboxView.jsx";
import {
  baseName, exception, lastEvent, nameProblem, problemEffect, problemText, projectChoices, sortHooks, targetLabel, targetLine,
} from "./event-hooks-model.js";
import "./EventHooks.css";

// EventHooks — the hooks events come in through: a page of the Events place.
// Settings has a row that lands here, so there is one screen to learn.
//
// Rows, cards and switches are Settings' own (`zl-set-*`), and so is the
// phone's stack: each page slides over the one that pushed it and goes back
// with ‹, Escape or from the left edge. A change is saved when it is made, as
// everywhere in Settings; only the form that adds a hook has a button.

const NEW_HOOK = {
  name: "", target: null, autorun: false, when_none: "inbox", when_many: "inbox", create: {}, rate: 10,
};

const TITLES = { list: "Hooks", new: "Add a hook", target: "Choose a destination", model: "New session uses", address: "Public address" };

function BackIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M10 3.5L5.5 8l4.5 4.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

function useOwners() {
  return useStore((s) => ownersSlice(s).list);
}

function TargetMark({ target, broken, owners, size = 32 }) {
  const owner = target?.kind === "owner" && owners.find((o) => o.id === target.id);
  if (owner && !broken) return <OwnerAvatarFor owner={owner} state={ownerState(owner)} size={size} />;
  const Icon = broken ? TriangleAlert : target?.kind === "project" ? Folder : target?.kind === "session" ? MessageSquare : Inbox;
  return (
    <span class={`eh-mark${broken ? " is-broken" : ""}`} style={`width:${size}px;height:${size}px`} aria-hidden="true">
      <Icon size={Math.round(size / 2)} strokeWidth={1.7} />
    </span>
  );
}

// ── The list ───────────────────────────────────────────────────────────────

function HookRow({ hook, owners, onOpen, onFix }) {
  const problem = problemText(hook);
  const age = lastEvent(hook.last_event_at);
  return (
    <div class={`eh-row${problem ? " is-broken" : ""}`}>
      <button type="button" class="eh-row-open" onClick={onOpen}>
        <TargetMark target={hook.target} broken={!!problem} owners={owners} />
        <span class="eh-row-txt">
          <span class="eh-row-n">{hook.name}</span>
          {problem
            ? <span class="eh-row-d is-bad">{problem}</span>
            : <span class="eh-row-d">{targetLine(hook.target)}{exception(hook) && ` · ${exception(hook)}`}</span>}
        </span>
        {!problem && age && <span class="eh-row-w" aria-label={`Last event ${age}`}>{age}</span>}
        {!problem && <span class="zl-set-caret" aria-hidden="true">›</span>}
      </button>
      {problem && <button type="button" class="eh-btn" aria-label={`Fix ${hook.name}`} onClick={onFix}>Fix</button>}
    </div>
  );
}

function ListPage({ slice, owners, push }) {
  if (!slice.loaded) {
    return slice.error
      ? (
        <div class="eh-empty" role="alert">
          <p class="eh-empty-t">Can't read the hooks</p>
          <p class="eh-empty-d">{slice.error}</p>
          <button type="button" class="eh-btn" onClick={loadEventHooks}>Try again</button>
        </div>
      )
      : <p class="zl-set-sum" aria-busy="true">Loading hooks…</p>;
  }
  if (!slice.hooks.length) {
    return (
      <div class="eh-empty">
        <p class="eh-empty-t">Let other services send events to moa</p>
        <p class="eh-empty-d">Add a hook, choose which owner gets its events, and paste its URL in your mail, Sentry, CI or any other service.</p>
        <button type="button" class="eh-btn is-primary" onClick={() => push({ page: "new" })}>Add a hook</button>
      </div>
    );
  }
  return (
    <>
      <div class="zl-set-card eh-list" role="group" aria-label="Hooks">
        {sortHooks(slice.hooks).map((hook) => (
          <HookRow
            key={hook.name}
            hook={hook}
            owners={owners}
            onOpen={() => push({ page: "hook", name: hook.name })}
            onFix={() => push({ page: hook.problem === "invalid" ? "hook" : "target", name: hook.name })}
          />
        ))}
      </div>
      <AddressSection push={push} />
    </>
  );
}

function AddressSection({ push }) {
  const address = useStore(hookAddress);
  return (
    <Section>
      <div class="zl-set-card">
        <Row
          label="Public address"
          hint="Where services reach your hooks."
          value={address.replace(/^https?:\/\//, "")}
          onOpen={() => push({ page: "address" })}
        />
      </div>
    </Section>
  );
}

// ── What a hook does ───────────────────────────────────────────────────────

function Choice({ label, hint, value, options, onChange }) {
  return (
    <div class="eh-choice">
      <span class="zl-set-l">{label}{hint && <em>{hint}</em>}</span>
      <div class="zi-seg" role="radiogroup" aria-label={label}>
        {options.map(([id, text]) => (
          <button type="button" role="radio" key={id} aria-checked={id === value} class={`zi-seg-opt${id === value ? " is-on" : ""}`}
            onClick={() => id !== value && onChange(id)}>{text}</button>
        ))}
      </div>
    </div>
  );
}

// TextRow keeps what is being typed and hands it over on Enter or on leaving
// the field. A value the server refuses goes back to the saved one.
function TextRow({ label, hint, value, narrow, onCommit, ...field }) {
  const [text, setText] = useState(null);
  const commit = async () => {
    if (text === null) return;
    try {
      if (text.trim() !== String(value)) await onCommit(text.trim());
    } catch { /* already said in a toast */ } finally {
      setText(null);
    }
  };
  return (
    <div class={`eh-text${narrow ? " is-narrow" : ""}`}>
      <span class="zl-set-l">{label}{hint && <em>{hint}</em>}</span>
      <Field
        {...field}
        aria-label={label}
        value={text ?? String(value)}
        onInput={(e) => setText(e.currentTarget.value)}
        onBlur={commit}
        onKeyDown={(e) => { if (e.key === "Enter") e.currentTarget.blur(); }}
      />
    </div>
  );
}

const AUTORUN_HINT = {
  owner: ["The owner starts working as soon as an event arrives.", "The owner won't start. It reads new events the next time you write; if it's busy, they wait in Events."],
  other: ["The session starts working as soon as an event arrives.", "The session won't start. It reads new events the next time you write; if it's busy, they wait in Events."],
};

// Behaviour shows only what the destination uses: an event kept in Events
// starts nothing, only a folder can have no session or several, and the
// hourly limit covers sessions and folders.
function Behaviour({ hook, onChange, onModel }) {
  const { models, defaultModel } = useEventCreateModels();
  const kind = hook.target?.kind;
  if (!kind || kind === "inbox") return null;
  const create = hook.create || {};
  const hint = AUTORUN_HINT[kind === "owner" ? "owner" : "other"][hook.autorun ? 0 : 1];
  const model = modelNameOf(create.model || defaultModel, models);
  return (
    <>
      <Section label="When an event arrives">
        <div class="zl-set-card">
          <Row label="Start on its own" hint={hint}>
            <Switch on={hook.autorun} label="Start on its own" onChange={(autorun) => onChange({ autorun })} />
          </Row>
        </div>
      </Section>
      {kind === "project" && (
        <Section label="Which session gets the event">
          <div class="zl-set-card">
            <Choice label="If no session is open" value={hook.when_none} options={[["inbox", "Keep in Events"], ["create", "Open a new one"]]} onChange={(v) => onChange({ when_none: v })} />
            <Choice label="If several are open" value={hook.when_many} options={[["inbox", "Keep in Events"], ["latest", "The most recent"]]} onChange={(v) => onChange({ when_many: v })} />
          </div>
        </Section>
      )}
      {kind === "project" && hook.when_none === "create" && (
        <Section label="New sessions">
          <div class="zl-set-card">
            <Row label="Model" value={[model, create.thinking].filter(Boolean).join(" · ") || "Default"} onOpen={onModel} />
            <Row label="Skip permissions" hint="New sessions run every tool without asking you.">
              <Switch on={!!create.yolo} label="Skip permissions" onChange={(yolo) => onChange({ create: { ...create, yolo } })} />
            </Row>
            <TextRow label="Name" hint="{title} is the event's title." value={create.title || ""} placeholder="{title}" onCommit={(title) => onChange({ create: { ...create, title } })} />
          </div>
        </Section>
      )}
      {kind !== "owner" && (
        <Section>
          <div class="zl-set-card">
            <TextRow
              narrow
              label="Limit per hour"
              hint="The rest wait in Events."
              value={hook.rate}
              inputMode="numeric"
              maxLength={4}
              onCommit={(text) => {
                const rate = Number(text);
                if (!Number.isInteger(rate) || rate < 1) {
                  addToast({ title: "Write a number, 1 or more", type: "error" });
                  return undefined;
                }
                return onChange({ rate });
              }}
            />
          </div>
        </Section>
      )}
    </>
  );
}

function TargetRow({ target, owners, onOpen }) {
  const kind = { owner: "Owner", project: target?.path && projectLabel(target.path), session: "Session", inbox: "You decide each one" }[target?.kind];
  return (
    <button type="button" class="eh-target" onClick={onOpen}>
      {target && <TargetMark target={target} owners={owners} />}
      <span class="eh-row-txt">
        <span class={`eh-row-n${target ? "" : " is-todo"}`}>{!target ? "Choose a destination" : targetLabel(target)}</span>
        {target && <span class="eh-row-d">{kind}</span>}
      </span>
      <span class="zl-set-caret" aria-hidden="true">›</span>
    </button>
  );
}

// ── The URL ────────────────────────────────────────────────────────────────

function UrlCard({ hook, fresh, onFresh, push }) {
  const address = useStore(hookAddress);
  const isPublic = useStore((s) => !!hooksSlice(s).publicUrl);
  const [copied, setCopied] = useState(false);
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  // Only when the browser refused the clipboard: the URL, to copy by hand.
  const [byHand, setByHand] = useState("");
  useEffect(() => {
    if (!copied) return undefined;
    const timer = setTimeout(() => setCopied(false), 2000);
    return () => clearTimeout(timer);
  }, [copied]);

  const copy = async () => {
    if (byHand) {
      if (await copyToClipboard(byHand)) { setByHand(""); setCopied(true); }
      return;
    }
    setBusy(true);
    try {
      const result = await copyHookUrl(hook.name);
      if (result.copied) setCopied(true);
      else setByHand(result.url);
    } catch (e) {
      addToast({ title: "Could not copy the URL", detail: reasonOf(e), type: "error" });
    } finally {
      setBusy(false);
    }
  };
  const renew = async () => {
    setBusy(true);
    try {
      await renewEventHookSecret(hook);
      setAsking(false);
      setByHand("");
      setCopied(false);
      onFresh("renewed");
    } catch { /* already said in a toast */ } finally {
      setBusy(false);
    }
  };

  return (
    <Section label="URL">
      <div class={`zl-set-card eh-url${fresh ? " is-fresh" : ""}`}>
        {fresh && (
          <p class="eh-url-t" role="status">
            {fresh === "renewed"
              ? "The old URL no longer works. Copy the new one and replace it in the service."
              : "Copy this URL and paste it in the service that sends the events."}
          </p>
        )}
        <p class={`eh-url-v zl-data${byHand ? " is-shown" : ""}`}>
          {byHand || <><span class="eh-url-host">{address.replace(/^https?:\/\//, "")}</span><span class="eh-url-path">/hooks/{hook.name}/</span><span aria-label="hidden secret">••••</span></>}
        </p>
        {byHand && <p class="eh-url-h">Select the URL and copy it.</p>}
        {asking ? (
          <div class="eh-ask" role="group" aria-label="Confirm the new URL">
            <p><strong>Replace this URL?</strong> The current one will stop working. Paste the new one in the service to keep getting events.</p>
            <span class="eh-ask-b">
              <button type="button" class="eh-btn" onClick={() => setAsking(false)}>Cancel</button>
              <button type="button" class="eh-btn is-danger" disabled={busy} onClick={renew}>Replace URL</button>
            </span>
          </div>
        ) : (
          <span class="eh-url-b">
            <button type="button" class={`eh-btn${fresh ? " is-primary" : ""}`} disabled={busy} onClick={copy}>
              <Copy size={15} strokeWidth={1.8} aria-hidden="true" />{copied ? "Copied" : "Copy URL"}
            </button>
            {!fresh && <button type="button" class="eh-btn is-quiet" onClick={() => setAsking(true)}>Replace URL…</button>}
          </span>
        )}
      </div>
      {!isPublic && (
        <p class="zl-set-note-under">
          This is the address you are using now. If the service can't reach it, <button type="button" class="eh-link" onClick={() => push({ page: "address" })}>set your public address</button>.
        </p>
      )}
    </Section>
  );
}

function DeleteHook({ hook, onGone }) {
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const remove = async () => {
    setBusy(true);
    try {
      await deleteEventHook(hook);
      onGone();
    } catch {
      setBusy(false);
    }
  };
  if (!asking) {
    return (
      <div class="zl-set-card eh-delete">
        <button type="button" onClick={() => setAsking(true)}>Delete hook</button>
      </div>
    );
  }
  const goes = hook.problem || hook.target.kind === "inbox" ? "Events" : targetLabel(hook.target);
  return (
    <div class="zl-set-card eh-ask is-card" role="group" aria-label={`Delete ${hook.name}`}>
      <p><strong>Delete {hook.name}?</strong> Its events stop reaching {goes}, and the service gets an error when it uses this URL. The events you already have are kept.</p>
      <span class="eh-ask-b">
        <button type="button" class="eh-btn" onClick={() => setAsking(false)}>Cancel</button>
        <button type="button" class="eh-btn is-danger" disabled={busy} onClick={remove}>Delete</button>
      </span>
    </div>
  );
}

function HookPage({ hook, owners, push, fresh, onFresh, onGone }) {
  const problem = problemText(hook);
  const lost = !!problem && hook.problem !== "invalid";
  // A closed session is still the destination; any other lost one is nothing
  // to show or to set up until another is chosen.
  const usable = !lost || hook.problem === "session_closed";
  const age = lastEvent(hook.last_event_at);
  const save = (patch) => saveEventHook(hook, patch);
  const quietly = (patch) => save(patch).catch(() => {});
  return (
    <>
      {fresh && <UrlCard hook={hook} fresh={fresh} onFresh={onFresh} push={push} />}
      {problem && (
        <div class="eh-problem" role="alert">
          <TriangleAlert size={18} strokeWidth={1.8} aria-hidden="true" />
          <div class="eh-problem-main">
            <span><strong>{problem}.</strong> {problemEffect(hook)}</span>
            {lost && <button type="button" class="eh-btn is-primary" onClick={() => push({ page: "target", name: hook.name })}>Choose a destination</button>}
          </div>
        </div>
      )}
      {usable && <Section label="Send events to">
        <div class="zl-set-card">
          <TargetRow target={hook.target} owners={owners} onOpen={() => push({ page: "target", name: hook.name })} />
          {!fresh && <Row label="Last event" value={age ? (age === "now" ? "Just now" : `${age} ago`) : "None recently"} />}
        </div>
      </Section>}
      {usable && <Behaviour hook={hook} onChange={(patch) => ("create" in patch || "rate" in patch ? save(patch) : quietly(patch))} onModel={() => push({ page: "model", name: hook.name })} />}
      {!fresh && <UrlCard hook={hook} onFresh={onFresh} push={push} />}
      <DeleteHook hook={hook} onGone={onGone} />
    </>
  );
}

function NewPage({ draft, setDraft, hooks, owners, push, onCreated }) {
  const [busy, setBusy] = useState(false);
  const problem = nameProblem(draft.name, hooks);
  const ready = draft.name.trim() && !problem && draft.target;
  const submit = async (event) => {
    event?.preventDefault?.();
    if (!ready || busy) return;
    setBusy(true);
    const name = draft.name.trim();
    try {
      await createEventHook({ ...draft, name });
      onCreated(name);
    } catch {
      setBusy(false);
    }
  };
  return (
    <form onSubmit={submit} aria-label="Add a hook">
      <Section label="Name" note={problem ? undefined : "Name it after what sends the events. It is part of the URL, so it can't change later."}>
        <Field
          class="eh-name"
          size="lg"
          value={draft.name}
          placeholder="sentry"
          aria-label="Name"
          aria-invalid={problem ? "true" : undefined}
          maxLength={64}
          autoComplete="off"
          autoCapitalize="none"
          autoCorrect="off"
          spellcheck={false}
          enterKeyHint="done"
          onInput={(e) => setDraft({ ...draft, name: e.currentTarget.value })}
          onKeyDown={(e) => { if (e.key === "Enter") { e.preventDefault(); e.currentTarget.blur(); } }}
        />
        {problem && <p class="eh-name-bad" role="alert">{problem}</p>}
      </Section>
      <Section label="Send events to">
        <div class="zl-set-card">
          <TargetRow target={draft.target} owners={owners} onOpen={() => push({ page: "target" })} />
        </div>
      </Section>
      <Behaviour hook={draft} onChange={(patch) => setDraft({ ...draft, ...patch })} onModel={() => push({ page: "model" })} />
      <button type="submit" class="eh-btn is-primary is-wide" disabled={!ready || busy}>{busy ? "Adding…" : "Add hook"}</button>
    </form>
  );
}

// ── Choosing a destination ─────────────────────────────────────────────────

const KINDS = [["owner", "Owner"], ["project", "Folder"], ["session", "Session"], ["inbox", "Events"]];

function Pick({ on, mark, label, desc, onPick, disabled }) {
  return (
    <button type="button" role="radio" aria-checked={on} class={`zl-set-opt eh-pick${on ? " is-on" : ""}`} disabled={disabled} onClick={onPick}>
      {mark}
      <span class="zl-set-opt-txt">
        <span class="zl-set-opt-l">{label}</span>
        {desc && <span class="zl-set-opt-d">{desc}</span>}
      </span>
      {on && (
        <svg class="zl-set-check" viewBox="0 0 12 12" aria-hidden="true">
          <path d="M2.5 6.5l2.5 2.5 4.5-5" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" />
        </svg>
      )}
    </button>
  );
}

function TargetPage({ target, broken, owners, onPick }) {
  const [kind, setKind] = useState(target?.kind && !broken ? target.kind : target?.kind === "project" ? "project" : "owner");
  const [path, setPath] = useState("");
  const [busy, setBusy] = useState(false);
  const savedLoaded = useStore((s) => !!s.savedSessionsLoaded);
  useSavedSessions();
  // Read once per archive readiness: a list that reorders under the finger picks the wrong row.
  const [sessions, setSessions] = useState(() => ordinarySessions(Object.values(store.get().sessions || {}))
    .sort((a, b) => (b.updated || 0) - (a.updated || 0)));
  useEffect(() => {
    if (savedLoaded) {
      setSessions(ordinarySessions(Object.values(store.get().sessions || {}))
        .sort((a, b) => (b.updated || 0) - (a.updated || 0)));
    }
  }, [savedLoaded]);
  const open = sessions.filter((s) => s.state !== "saved");
  const pick = async (next) => {
    setBusy(true);
    try { await onPick(next); } catch { setBusy(false); }
  };
  const is = (k, field, value) => !broken && target?.kind === k && target[field] === value;
  const mark = (t) => <TargetMark target={t} owners={owners} />;
  const reachable = owners.filter((o) => o.session_id);
  return (
    <>
      <div class="zi-seg eh-kinds" role="tablist" aria-label="Kind of destination">
        {KINDS.map(([id, label]) => (
          <button type="button" role="tab" key={id} aria-selected={id === kind} class={`zi-seg-opt${id === kind ? " is-on" : ""}`} onClick={() => setKind(id)}>{label}</button>
        ))}
      </div>
      {kind === "owner" && (
        reachable.length ? (
          <div role="radiogroup" aria-label="Owner">
            {reachable.map((o) => (
              <Pick key={o.id} on={is("owner", "id", o.id)} disabled={busy} mark={mark({ kind: "owner", id: o.id })} label={o.name} desc={baseName(o.root).toLowerCase() === o.name.toLowerCase() ? "" : baseName(o.root)}
                onPick={() => pick({ kind: "owner", id: o.id, name: o.name })} />
            ))}
          </div>
        ) : <p class="zl-set-sum">You have no owners yet. Send the events to a folder, or keep them in Events.</p>
      )}
      {kind === "project" && (
        <>
          <p class="zl-set-sum">Events go to the session open in this folder.</p>
          <form class="eh-path" onSubmit={(e) => { e.preventDefault(); if (path.trim()) pick({ kind: "project", path: path.trim() }); }}>
            <Field value={path} placeholder="/home/you/project" aria-label="Another folder" autoComplete="off" autoCapitalize="none" autoCorrect="off" spellcheck={false} onInput={(e) => setPath(e.currentTarget.value)} />
            <button type="submit" class="eh-btn" disabled={busy || !path.trim()}>Use</button>
          </form>
          <div role="radiogroup" aria-label="Folder">
            {projectChoices(owners, sessions).map((p) => (
              <Pick key={p} on={is("project", "path", p)} disabled={busy} mark={mark({ kind: "project" })} label={baseName(p)} desc={shortPath(p)}
                onPick={() => pick({ kind: "project", path: p })} />
            ))}
          </div>
        </>
      )}
      {kind === "session" && (
        open.length ? (
          <>
            <p class="zl-set-sum">If you close the session, its events wait in Events.</p>
            <div role="radiogroup" aria-label="Session">
              {open.map((s) => (
                <Pick key={s.id} on={is("session", "id", s.id)} disabled={busy} mark={mark({ kind: "session" })} label={sessionTitle(s)} desc={projectLabel(s.cwd)}
                  onPick={() => pick({ kind: "session", id: s.id, name: sessionTitle(s) })} />
              ))}
            </div>
          </>
        ) : <p class="zl-set-sum">No session is open. Open one first, or choose an owner.</p>
      )}
      {kind === "inbox" && (
        <div role="radiogroup" aria-label="Events">
          <Pick on={is("inbox", "kind", "inbox")} disabled={busy} mark={mark({ kind: "inbox" })} label="Keep them in Events" desc="You choose where each one goes."
            onPick={() => pick({ kind: "inbox" })} />
        </div>
      )}
    </>
  );
}

function AddressPage({ onDone }) {
  const saved = useStore((s) => hooksSlice(s).publicUrl);
  const [text, setText] = useState(saved);
  const [busy, setBusy] = useState(false);
  const submit = async (event) => {
    event.preventDefault();
    setBusy(true);
    try { await savePublicUrl(text.trim()); onDone(); } catch { setBusy(false); }
  };
  return (
    <form onSubmit={submit} aria-label="Public address">
      <Section label="Address" note="Write the address other services use to reach this server. Leave it empty to use the address you have open now. URLs you already pasted don't change.">
      <Field class="eh-name" size="lg" value={text} placeholder={location.origin} aria-label="Public address" inputMode="url" autoComplete="off" autoCapitalize="none" autoCorrect="off" spellcheck={false} onInput={(e) => setText(e.currentTarget.value)} />
      </Section>
      <button type="submit" class="eh-btn is-primary is-wide" disabled={busy || text.trim() === saved}>Save</button>
    </form>
  );
}

// ── The stack ──────────────────────────────────────────────────────────────

const keyOf = (entry) => `${entry.page}:${entry.name || ""}`;

function trailFor(at) {
  if (!at || at.page === "list") return [{ page: "list" }];
  if (at.page === "target" && at.name) return [{ page: "list" }, { page: "hook", name: at.name }, at];
  return [{ page: "list" }, at];
}

// `rootRef` is, on the phone, the Events list these pages slide over.
export function EventHooks({ phone = false, at, rootRef = null }) {
  const slice = useStore(hooksSlice);
  const owners = useOwners();
  const [stack, setStack] = useState(() => trailFor(at));
  const [draft, setDraft] = useState(NEW_HOOK);
  const [fresh, setFresh] = useState(null); // { name, why }
  const top = stack[stack.length - 1];
  const under = stack[stack.length - 2] || null;

  useEffect(() => {
    loadEventHooks();
    const timer = setInterval(() => { if (!document.hidden) loadEventHooks(); }, 15000);
    return () => clearInterval(timer);
  }, []);
  // A second request while the screen is open (a Fix on the list behind it).
  const opened = useRef(at);
  useEffect(() => {
    if (opened.current === at) return;
    opened.current = at;
    setStack(trailFor(at));
  }, [at]);

  const push = (entry) => {
    if (entry.page === "new") setDraft(NEW_HOOK);
    setStack((s) => [...s, entry]);
  };
  const pop = () => {
    if (stack.length === 1) { closeEventHooks(); return; }
    if (top.page === "hook") setFresh(null);
    setStack((s) => s.slice(0, -1));
  };

  const parentRef = useRef(null);
  const underRef = useRef(null);
  useLayoutEffect(() => { parentRef.current = under ? underRef.current : rootRef?.current || null; });
  const edge = useEdgeSwipeBack({ onBack: pop, parentRef });
  const back = phone ? edge.back : pop;
  const backRef = useRef(back);
  backRef.current = back;
  useEffect(() => {
    if (!phone) return undefined;
    setPlaceSub(true);
    return () => setPlaceSub(false);
  }, [phone]);
  useEffect(() => {
    const onKey = (event) => {
      if (event.key !== "Escape" || event.defaultPrevented || hasBlockingOverlay()) return;
      event.preventDefault();
      event.stopPropagation();
      backRef.current();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

  const titleRef = useRef(null);
  const topKey = keyOf(top);
  useEffect(() => { titleRef.current?.focus?.({ preventScroll: true }); }, [topKey]);

  // The hook a page is about can go away under it (deleted from another
  // device or with the CLI): then there is nothing left to edit.
  const hookOf = (entry) => entry.name && slice.hooks.find((h) => h.name === entry.name);
  const gone = slice.loaded && stack.some((e) => e.name && !hookOf(e));
  useEffect(() => { if (gone) setStack([{ page: "list" }]); }, [gone]);

  const render = (entry) => {
    const hook = hookOf(entry);
    if (entry.name && !hook) return slice.loaded ? null : <ListPage slice={slice} owners={owners} push={push} />;
    switch (entry.page) {
      case "hook":
        return <HookPage hook={hook} owners={owners} push={push} fresh={fresh?.name === hook.name ? fresh.why : null}
          onFresh={(why) => setFresh({ name: hook.name, why })} onGone={() => setStack([{ page: "list" }])} />;
      case "new":
        return <NewPage draft={draft} setDraft={setDraft} hooks={slice.hooks} owners={owners} push={push}
          onCreated={(name) => { setFresh({ name, why: "created" }); setStack([{ page: "list" }, { page: "hook", name }]); }} />;
      case "target": {
        const pick = hook
          ? async (target) => { await saveEventHook(hook, { target }); back(); }
          : async (target) => { setDraft((d) => ({ ...d, target })); back(); };
        return <TargetPage target={hook ? hook.target : draft.target} broken={!!hook?.problem && hook.problem !== "invalid"} owners={owners} onPick={pick} />;
      }
      case "model":
        return <ModelPage create={(hook || draft).create}
          onPick={async (create) => { if (hook) await saveEventHook(hook, { create }).catch(() => {}); else setDraft((d) => ({ ...d, create })); }} />;
      case "address": return <AddressPage onDone={back} />;
      default: return <ListPage slice={slice} owners={owners} push={push} />;
    }
  };

  const head = (entry, isTop) => (
    <div class="zl-set-head is-sub">
      <button type="button" class="zl-set-back" onClick={back} aria-label={entry.page === "list" ? "Back to Events" : "Back"}><BackIcon /></button>
      <span class="zl-set-title" ref={isTop ? titleRef : undefined} tabIndex={isTop ? -1 : undefined}>{entry.page === "hook" ? entry.name : TITLES[entry.page]}</span>
      {entry.page === "list" && slice.hooks.length > 0 && (
        <button type="button" class="eh-add" onClick={() => push({ page: "new" })}><Plus size={16} strokeWidth={1.9} aria-hidden="true" />Add</button>
      )}
    </div>
  );

  // A page slides in when it is pushed; one uncovered by going back does not.
  const seen = useRef([]);
  const keys = stack.map(keyOf);
  const entering = phone && !seen.current.includes(topKey);
  useLayoutEffect(() => { seen.current = keys; });

  if (!phone) {
    return (
      <section class="zl-set eh is-wide" aria-label="Hooks">
        {head(top, true)}
        <div class="zl-set-body is-sub" key={topKey}>{render(top)}</div>
      </section>
    );
  }
  const layer = (entry, isTop) => (
    <div
      key={keyOf(entry)}
      class={`zl-set-layer${isTop ? " is-top" : " is-under"}${isTop && entering ? " is-entering" : ""}${isTop && edge.dragging ? " is-swiping" : ""}`}
      ref={isTop ? edge.screenRef : underRef}
      aria-hidden={isTop ? undefined : "true"}
      inert={isTop ? undefined : true}
      {...(isTop ? edge.swipeBind : {})}
    >
      {head(entry, isTop)}
      <div class="zl-set-body is-sub">{render(entry)}</div>
    </div>
  );
  return (
    <section class="zl-set is-phone eh" aria-label="Hooks">
      {under && layer(under, false)}
      {layer(top, true)}
    </section>
  );
}

function ModelPage({ create = {}, onPick }) {
  const { models, defaultModel } = useEventCreateModels();
  return (
    <ModelStep
      card={{ event: { create_model: create.model, create_thinking: create.thinking } }}
      models={models}
      defaultModel={defaultModel}
      onPick={({ model, thinking }) => onPick({ ...create, model, thinking })}
    />
  );
}
