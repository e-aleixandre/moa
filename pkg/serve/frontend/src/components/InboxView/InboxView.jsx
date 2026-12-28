// InboxView — the event inbox as its own surface.
//
// Markup and CSS are the catalogue's (catalog/zones-inbox.jsx, classes `zi-*`),
// MOVED here rather than imitated: the class names travelled with the rules, so
// the list IS the accepted design instead of a translation of it. The catalogue
// imports this component now, which is what makes one definition rather than two.
//
// What is NOT the catalogue's is everything the prototype never had, grafted
// on top: the real event store, routing/create/dismiss, the models /api actually
// offers, retrying a failed load, and opening the session a settled row went to.
//
// Two hosts, one body: Events is a PLACE. On the desktop it is the main area
// (variant="column") and a decision is a page of it; on the phone it is a full
// screen with ☰ (variant="sheet") and a decision rises as a sheet over the list.
import { PlaceMenu } from "../PlaceMenu/PlaceMenu.jsx";
import { useEffect, useRef, useState } from "preact/hooks";
import { ArrowRight, TriangleAlert, Webhook } from "lucide-preact";
import { registerOverlay } from "../../data/overlays.js";
import { useSheetDismiss } from "../../hooks/useSheetDismiss.js";
import { api } from "../../data/api.js";
import { deriveModelSpecs } from "../../data/selectors.js";
import { defaultModelSpec } from "../CommandPalette/command-palette-model.js";
import { eventCreateSpec, inboxGroups, loadEventDetail, pendingReasonLabel } from "../../data/events.js";
import { ensureSession } from "../../data/session-actions.js";
import { ownerState } from "../../data/owners-model.js";
import { OwnerAvatarFor } from "../Owners/OwnerAvatar.jsx";
import { brokenHooks, followOffer, problemText, waitingReason } from "../EventHooks/event-hooks-model.js";
import { modelCodename } from "../../data/util/format.js";
import "./InboxView.css";

const HUES = [210, 265, 170, 320, 40, 190];
const LEVELS = ["low", "medium", "high"];

function hueOf(name) {
  const s = String(name || "");
  let h = 0;
  for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) >>> 0;
  return HUES[h % HUES.length];
}

function relSince(at) {
  if (!at) return "";
  const min = Math.floor((Date.now() - at) / 60000);
  if (min < 1) return "just now";
  if (min < 60) return `${min}m ago`;
  const h = Math.floor(min / 60);
  if (h < 24) return `${h}h ago`;
  return `${Math.floor(h / 24)}d ago`;
}

export function modelNameOf(raw, models) {
  const spec = (models || []).find((item) => item.id === raw || item.catalogId === raw || item.alias === raw);
  return spec?.codename || modelCodename(raw) || raw || "";
}

export function useEventCreateModels() {
  const [models, setModels] = useState([]);
  const [defaultModel, setDefaultModel] = useState("");
  useEffect(() => {
    let live = true;
    Promise.all([
      api("GET", "/api/capabilities").catch(() => ({})),
      api("GET", "/api/models").catch(() => []),
    ]).then(([caps, list]) => {
      if (!live) return;
      const specs = deriveModelSpecs(list);
      setModels(specs);
      setDefaultModel(defaultModelSpec(caps, specs));
    });
    return () => { live = false; };
  }, []);
  return { models, defaultModel };
}

function BackIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M10 3.5L5.5 8l4.5 4.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

function PlusIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M8 3.5v9M3.5 8h9" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" />
    </svg>
  );
}

function CloseIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" />
    </svg>
  );
}

function SourceMark({ source }) {
  return (
    <span class="zi-mono" style={`--h:${hueOf(source)}`} aria-hidden="true">
      {source.slice(0, 2)}
    </span>
  );
}

function Pill({ n }) {
  if (!n) return null;
  return <span class="zi-pill zi-data">{n > 9 ? "9+" : n}</span>;
}

function Head({ title, onBack, backLabel, onClose, closeLabel = "Close", sheet = false, menu = false, onHooks }) {
  return (
    <div class={`zi-head${sheet ? " is-sheet" : ""}`}>
      {menu && !onBack && <PlaceMenu />}
      {onBack && (
        <button type="button" class="zi-back" onClick={onBack} aria-label={backLabel}>
          <BackIcon />
        </button>
      )}
      <span class="zi-title">{title}</span>
      {onHooks && (
        <button type="button" class="zi-hooks" onClick={onHooks}>
          <Webhook size={16} strokeWidth={1.8} aria-hidden="true" />Hooks
        </button>
      )}
      {onClose && (
        <button type="button" class="zi-x" onClick={onClose} aria-label={closeLabel}>
          <CloseIcon />
        </button>
      )}
    </div>
  );
}

function Group({ label, n, attn }) {
  return (
    <div class={`zi-group${attn ? " is-attn" : ""}`}>
      <span>{label}</span>
      {attn ? <Pill n={n} /> : n !== undefined && <span class="zi-group-n zi-data">{n}</span>}
    </div>
  );
}

function destinationReason(card, hooks, brief) {
  const now = waitingReason(card.event, hooks, brief);
  if (now) return now;
  if (card.owner && card.event.pending_reason === "no_session") return "Choose where to send it.";
  return pendingReasonLabel(card.event.pending_reason);
}

function InboxRow({ card, hooks, onOpen }) {
  const { event } = card;
  const pending = card.pending;
  const state = event.state || "new";
  const routed = state === "routed";
  const unavailable = routed && !card.routedToAvailable;
  const destTitle = card.routedToTitle || "Session";
  let sub = null;
  if (pending) sub = <span class="zi-row-sub">{destinationReason(card, hooks, true)}</span>;
  else if (state === "routing") sub = <span class="zi-row-sub is-live"><span class="zi-dot is-running" aria-hidden="true" />Delivering to {card.routedToTitle || "session"}…</span>;
  else if (unavailable) sub = <span class="zi-row-sub is-broken"><ArrowRight size={14} aria-hidden="true" /> Its destination no longer exists</span>;
  else if (routed) sub = <span class="zi-row-sub is-dest"><ArrowRight size={14} aria-hidden="true" /> {destTitle}</span>;
  else sub = <span class="zi-row-sub">Ignored</span>;
  const label = pending
    ? `${event.source}, ${card.age}, ${event.title} — choose where to send it`
    : routed && !unavailable
      ? `${event.source}, ${card.age}, ${event.title} — delivered to ${destTitle}, view details`
      : `${event.source}, ${card.age}, ${event.title} — view details`;
  return (
    <button type="button" class={`zi-row${pending ? "" : " is-settled"}`} aria-label={label} onClick={() => onOpen(card)}>
      <SourceMark source={event.source} />
      <span class="zi-row-main">
        <span class="zi-row-l1">
          <span class="zi-row-from">{event.source}{card.projectName && <span class="zi-row-proj"> · {card.projectName}</span>}</span>
          <span class="zi-row-meta">
            <span class="zi-row-when">{card.age}</span>
          </span>
        </span>
        <span class="zi-row-title">{event.title}</span>
        {sub}
      </span>
    </button>
  );
}

function InboxLoading() {
  return (
    <div class="zi-list" aria-busy="true">
      <span class="zi-sr-only">Loading events</span>
      {[0, 1, 2].map((i) => (
        <div class="zi-ghost" aria-hidden="true" key={i}>
          <span class="zi-ghost-mono" />
          <span class="zi-ghost-main">
            <span class="zi-ghost-bar" style="width:38%" />
            <span class="zi-ghost-bar is-t" style="width:82%" />
            <span class="zi-ghost-bar" style="width:56%" />
          </span>
        </div>
      ))}
    </div>
  );
}

function InboxError({ detail, retrying, onRetry }) {
  return (
    <div class="zi-state is-error" role="alert">
      <span class="zi-state-t"><span class="zi-dot is-error" aria-hidden="true" />Can't reach Events</span>
      {detail && <span class="zi-state-d zi-data">{detail}</span>}
      <span class="zi-state-p">Try again, or check that moa is running.</span>
      {onRetry && (
        <button type="button" class="zi-btn" onClick={onRetry} disabled={retrying}>
          {retrying ? "Retrying…" : "Retry"}
        </button>
      )}
    </div>
  );
}

function InboxStale({ checkedAt, retrying, onRetry }) {
  const since = relSince(checkedAt);
  return (
    <div class="zi-stale" role="status">
      <span class="zi-dot is-error" aria-hidden="true" />
      <span class="zi-stale-t">Not updating<span class="zi-stale-d zi-data">{since ? `last checked ${since}` : "the last check failed"}</span></span>
      {onRetry && (
        <button type="button" class="zi-btn is-quiet" onClick={onRetry} disabled={retrying}>
          {retrying ? "Retrying…" : "Retry"}
        </button>
      )}
    </div>
  );
}

// A hook that lost its destination, said where its events are piling up.
function BrokenHooks({ hooks, onHooks }) {
  if (!hooks.length || !onHooks) return null;
  const [first] = hooks;
  const one = hooks.length === 1;
  return (
    <div class="zi-stale zi-broken" role="status">
      <TriangleAlert size={18} strokeWidth={1.8} aria-hidden="true" />
      <span class="zi-stale-t">
        {one ? first.name : `${hooks.length} hooks need a destination`}
        <span class="zi-stale-d">{one ? problemText(first) : "Their events wait here until you choose one."}</span>
      </span>
      <button type="button" class="zi-btn" onClick={() => onHooks(one ? { page: first.problem === "invalid" ? "hook" : "target", name: first.name } : undefined)}>Fix</button>
    </div>
  );
}

function EventList({ items, source, onSource, onOpen, stale, health, onRetry, hooks, onHooks }) {
  const broken = brokenHooks(hooks?.hooks);
  const sources = [...new Set(items.map((c) => c.event.source).filter(Boolean))].sort();
  const active = sources.length > 1 && sources.includes(source) ? source : null;
  const groups = inboxGroups(active ? items.filter((c) => c.event.source === active) : items);
  const waiting = groups.find((g) => g.key === "waiting")?.cards || [];
  const settled = groups.find((g) => g.key === "settled")?.cards || [];
  if (items.length === 0 && !stale) {
    return (
      <div class={onHooks ? "zi-list" : undefined}>
        <BrokenHooks hooks={broken} onHooks={onHooks} />
        <div class="zi-state is-empty">
          <span class="zi-state-t">Nothing has arrived yet.</span>
          {onHooks && hooks?.loaded && hooks.hooks.length === 0 && (
            <button type="button" class="zi-btn" onClick={() => onHooks({ page: "new" })}>Add a hook</button>
          )}
        </div>
      </div>
    );
  }
  return (
    <div class="zi-list">
      {stale && <InboxStale checkedAt={health?.checkedAt} retrying={health?.retrying} onRetry={onRetry} />}
      <BrokenHooks hooks={broken} onHooks={onHooks} />
      {sources.length > 1 && (
        <div class="zi-sources" role="group" aria-label="Filter by source">
          {[null, ...sources].map((name) => (
            <button type="button" key={name} class="zi-source" aria-pressed={name === active}
              onClick={() => onSource(name === active ? null : name)}>{name ?? "All"}</button>
          ))}
        </div>
      )}
      <Group label="Waiting" n={waiting.length} attn />
      {waiting.length === 0 && <p class="zi-quiet">Nothing waiting.</p>}
      {waiting.map((c) => <InboxRow card={c} hooks={hooks} onOpen={onOpen} key={c.event.id} />)}
      {settled.length > 0 && (
        <>
          <Group label="Settled" n={settled.length} />
          {settled.map((c) => <InboxRow card={c} hooks={hooks} onOpen={onOpen} key={c.event.id} />)}
        </>
      )}
    </div>
  );
}

function EventContent({ event }) {
  const [detail, setDetail] = useState(null);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (!event.has_more) return;
    let live = true;
    loadEventDetail(event.id).then(
      (full) => { if (live) setDetail(full); },
      () => { if (live) setDetail(false); },
    );
    return () => { live = false; };
  }, [event.id, event.has_more, attempt]);

  // Only take immutable content from the detail request. A newer poll may
  // already have changed the state or destination while it was in flight.
  if (event.has_more && !detail) {
    if (detail === null) return <span role="status">Loading content…</span>;
    return (
      <div class="zi-stale" role="alert">
        <span class="zi-stale-t">Couldn't load the full event.</span>
        <button type="button" class="zi-btn" onClick={() => { setDetail(null); setAttempt(attempt + 1); }}>Retry</button>
      </div>
    );
  }
  const { body, payload } = detail || event;
  return (
    <>
      {body && <pre class="zi-payload" dir="auto">{body}</pre>}
      {payload !== undefined && (
        <>
          {body && <span class="zi-ev-label">Payload</span>}
          <pre class="zi-payload">{JSON.stringify(payload, null, 2)}</pre>
        </>
      )}
      {!body && payload === undefined && <span class="zi-ev-reason">No content</span>}
    </>
  );
}

const EVENT_STATUS = { new: "Waiting", routing: "Delivering", routed: "Delivered", dismissed: "Ignored", failed: "Failed" };

function EventHead({ card, hooks, onOpenSession }) {
  const { event } = card;
  const sessionId = event.session_id || event.routed_to;
  const delivered = event.state === "routed";
  const failed = card.pending && event.pending_reason === "delivery_failed";
  const date = new Date(event.created);
  return (
    <div class="zi-ev">
      <div class="zi-ev-from">
        <span>{event.source}</span>
        <span>{event.queued ? "Queued" : failed ? "Failed" : EVENT_STATUS[event.state || "new"]}</span>
      </div>
      <h2 class="zi-ev-title">{event.title}</h2>
      <div class="zi-ev-meta">
        {Number.isFinite(date.getTime())
          ? <time dateTime={date.toISOString()}>{date.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "medium" })}</time>
          : `Arrived ${card.age} ago`}
        {card.projectLabel && event.project && ` · ${card.projectLabel}`}
      </div>
      {card.pending && destinationReason(card, hooks) && <span class="zi-ev-reason">{destinationReason(card, hooks)}</span>}
      {event.state === "routing" && <span class="zi-ev-reason">Delivery is in progress.</span>}
      {event.state === "dismissed" && <span class="zi-ev-reason">This event was ignored. Nothing was sent.</span>}
      {delivered && (
        <div class="zi-delivery">
          <div>
            <div class="zi-ev-label">{card.routedToOwner ? "Owner" : "Session"}</div>
            {card.routedToAvailable ? (card.routedToTitle || "Session") : "It no longer exists"}
          </div>
          {sessionId && card.routedToAvailable && (
            <button type="button" class="zi-btn" disabled={event.queued} onClick={() => onOpenSession(sessionId, event.message_id)}>
              {event.message_id ? "Go to message" : "Open session"} <ArrowRight size={15} aria-hidden="true" />
            </button>
          )}
        </div>
      )}
      <EventContent event={event} />
    </div>
  );
}

function Decide({ card, hooks, sameSource, models, defaultModel, override, onChange, onAct }) {
  const [busy, setBusy] = useState(false);
  const [retry, setRetry] = useState(null);
  // The owner tapped while its hook could also send it the next events: the
  // choice between this one and all of them opens under its row.
  const [picked, setPicked] = useState(null);
  const act = async (...args) => {
    setBusy(true);
    setRetry(null);
    try {
      await onAct(...args);
    } catch (e) {
      setRetry({ args, followed: !!e?.followed });
    } finally {
      setBusy(false);
    }
  };
  // Trying again takes the hook as it is now, not as it was when the attempt
  // failed, and leaves it alone if it already sends its events there.
  const again = () => {
    const [kind, arg, follow] = retry.args;
    const now = !retry.followed && follow && hooks?.hooks?.find((h) => h.name === follow.name);
    const pending = now && !(now.target.kind === "owner" && now.target.id === arg);
    return pending ? act(kind, arg, now) : act(kind, arg);
  };
  const { event } = card;
  const hasProject = Boolean(event.project);
  const createEvent = override
    ? { ...event, create_model: override.model, create_thinking: override.thinking }
    : event;
  const model = modelNameOf(createEvent.create_model || defaultModel, models);
  const thinking = createEvent.create_thinking || "low";
  // Any owner with a conversation can take the event; the project's own leads.
  const owners = card.owners || (card.owner ? [card.owner] : []);
  const retryText = !retry ? ""
    : retry.followed ? `Future events from ${event.source} already go to ${owners.find((o) => o.id === retry.args[1])?.name || "this owner"}. This one hasn't been sent.`
      : retry.args[0].startsWith("ignore") ? "Couldn't ignore event." : "Delivery failed.";
  const offer = owners.length > 0 ? followOffer(event, hooks?.hooks) : null;
  return (
    <fieldset class="zi-actions" disabled={busy}>
      {retry && (
        <div class="zi-stale" role="alert">
          <span class="zi-stale-t">{retryText}</span>
          <button type="button" class="zi-btn" onClick={again}>Retry</button>
        </div>
      )}
      {owners.length > 0 && (
      <>
      <Group label="Send it to an owner" />
      <div class="zi-dests">
        {owners.map((o) => {
          const open = !!offer && picked === o.id;
          return (
            <div class={`zi-dest-group${open ? " is-open" : ""}`} key={o.id}>
              <button type="button" class="zi-dest is-owner" aria-expanded={offer ? open : undefined}
                onClick={() => (offer ? setPicked(open ? null : o.id) : act("owner", o.id))}>
                <OwnerAvatarFor owner={o} state={ownerState(o)} size={28} />
                <span class="zi-dest-main">
                  <span class="zi-dest-t">{o.name}</span>
                  {o.id === card.owner?.id && <span class="zi-dest-b">Project owner</span>}
                </span>
              </button>
              {open && (
                <div class="zi-scope" role="group" aria-label={`Send to ${o.name}`}>
                  <span class="zi-scope-q">Send future events from {event.source} to {o.name} too?</span>
                  <span class="zi-scope-b">
                    <button type="button" class="zi-btn" onClick={() => act("owner", o.id)}>Only this one</button>
                    <button type="button" class="zi-btn is-main" onClick={() => act("owner", o.id, offer.hook)}>This and future ones</button>
                  </span>
                </div>
              )}
            </div>
          );
        })}
      </div>
      </>
      )}
      {(card.sessions.length > 0 || hasProject || owners.length === 0) && (
      <>
      <Group label={owners.length ? "Or to a session" : "Send it to a session"} />
      <div class="zi-dests">
        {card.sessions.map((s) => (
          <button type="button" class="zi-dest" key={s.id} onClick={() => act("send", s.id)}>
            <span class="zi-dest-slot" aria-hidden="true"><span class={`zi-dot is-${s.state}`} /></span>
            <span class="zi-dest-main">
              <span class="zi-dest-l1">
                <span class="zi-dest-t">{s.title}</span>
                <span class="zi-row-when">{s.when}</span>
              </span>
              {s.brief && <span class={`zi-dest-b is-${s.state}`}>{s.brief}</span>}
              {!hasProject && s.path && <span class="zi-dest-b zi-data">{s.path.split("/").filter(Boolean).slice(-2).join("/")}</span>}
            </span>
          </button>
        ))}
        {card.sessions.length === 0 && owners.length === 0 && (
          <p class="zi-quiet">{hasProject ? `Nothing open in ${card.projectLabel}` : "Nothing open."}</p>
        )}
        {hasProject && (
          <div class="zi-dest-pair">
            <button type="button" class="zi-dest is-new" onClick={() => act("new")}>
              <PlusIcon />
              <span class="zi-dest-main">
                <span class="zi-dest-t">New session</span>
                <span class="zi-dest-b zi-data">{model}{thinking ? ` · ${thinking}` : ""}</span>
              </span>
            </button>
            <button type="button" class="zi-dest is-change" onClick={onChange} aria-label="Change model and thinking">Change…</button>
          </div>
        )}
      </div>
      </>
      )}
      <div class="zi-foot">
        <button type="button" class="zi-btn is-quiet is-wide" onClick={() => act("ignore")}>Ignore</button>
        {sameSource > 1 && (
          <button type="button" class="zi-btn is-quiet is-wide" onClick={() => act("ignore-source")}>
            Ignore all from {event.source}<span class="zi-group-n zi-data"> {sameSource}</span>
          </button>
        )}
      </div>
    </fieldset>
  );
}

export function ModelStep({ card, models, defaultModel, override, onPick }) {
  const selected = override?.model || card.event.create_model || defaultModel;
  const thinking = override?.thinking || card.event.create_thinking || "low";
  const list = models.length ? models : (selected ? [{ id: selected, codename: modelNameOf(selected, models) }] : []);
  const nameOf = (m) => m.codename || m.name || modelNameOf(m.id, models);
  // The same model through two providers reads the same: say which is which.
  const repeated = (name) => list.filter((m) => nameOf(m) === name).length > 1;
  return (
    <div class="zi-decide">
      <Group label="Model" n={list.length} />
      <div class="zi-dests" role="radiogroup" aria-label="Model">
        {list.map((m) => {
          const name = nameOf(m);
          const on = m.id === selected || m.catalogId === selected || m.alias === selected;
          return (
            <button type="button" role="radio" aria-checked={on} class={`zi-dest is-pick${on ? " is-on" : ""}`} key={m.id} onClick={() => onPick({ model: m.id, thinking })}>
              <span class="zi-mono is-sm" style={`--h:${hueOf(name)}`} aria-hidden="true">{String(name).slice(0, 2)}</span>
              <span class="zi-dest-t">{name}</span>
              {repeated(name) && <span class="zi-dest-b">{[m.name !== name && m.name, m.providerName || m.provider].filter(Boolean).join(" · ")}</span>}
            </button>
          );
        })}
      </div>
      <Group label="Thinking" />
      <div class="zi-seg" role="radiogroup" aria-label="Thinking">
        {LEVELS.map((l) => (
          <button type="button" role="radio" aria-checked={l === thinking} class={`zi-seg-opt${l === thinking ? " is-on" : ""}`} key={l} onClick={() => onPick({ model: selected, thinking: l })}>{l}</button>
        ))}
      </div>
    </div>
  );
}

function decideTitle(card, step) {
  return card.pending && step === "model" ? "Model & thinking" : "Event details";
}

function DecideBody({ card, hooks, step, items, models, defaultModel, override, setOverride, setStep, onAct, onOpenSession }) {
  if (card.pending && step === "model") {
    return (
      <ModelStep
        card={card}
        models={models}
        defaultModel={defaultModel}
        override={override}
        onPick={(o) => { setOverride(o); setStep("route"); }}
      />
    );
  }
  const sameSource = items.filter((c) => c.pending && c.event.source === card.event.source).length;
  return (
    <div class="zi-decide">
      <EventHead card={card} hooks={hooks} onOpenSession={onOpenSession} />
      {card.pending && (
        <Decide
          card={card}
          hooks={hooks}
          sameSource={sameSource}
          models={models}
          defaultModel={defaultModel}
          override={override}
          onChange={() => setStep("model")}
          onAct={onAct}
        />
      )}
    </div>
  );
}

export function InboxView({
  cards = [],
  health,
  onRetry,
  onSend,
  onSendOwner,
  onNewSession,
  onIgnore,
  onIgnoreSource,
  onOpenSession,
  onBack,
  // The hooks events come in through ({ loaded, hooks }), and how to open them.
  hooks = null,
  onHooks,
  // The phone's Events place: ☰ at the root, in place of ‹.
  menu = false,
  variant = "column",
  defaultSelected = null,
  defaultStep = "route",
  className = "",
}) {
  const [selected, setSelected] = useState(defaultSelected);
  const [step, setStep] = useState(defaultStep);
  const [override, setOverride] = useState(null);
  const { models, defaultModel } = useEventCreateModels();
  const [source, setSource] = useState(null);
  const status = health?.status || "ready";
  const card = selected ? cards.find((c) => c.event.id === selected) : null;
  const phone = variant === "sheet";
  const stepRef = useRef(step);
  stepRef.current = step;
  useEffect(() => {
    for (const c of cards) {
      const id = c.event?.session_id || c.event?.routed_to;
      if (id && !c.routedToTitle && c.routedToAvailable) ensureSession(id);
    }
  }, [cards]);

  const close = () => {
    setSelected(null);
    setStep("route");
    setOverride(null);
  };
  // The decision sheet swipes down to dismiss from anywhere on it.
  const dismiss = useSheetDismiss({ onClose: close });

  const open = (c) => {
    setSelected(c.event.id);
    setStep("route");
    setOverride(null);
  };

  const act = (kind, arg, follow) => {
    const event = card?.event;
    if (!event) return;
    const run = kind === "send" ? onSend?.(event.id, arg)
      : kind === "owner" ? onSendOwner?.(event.id, arg || card.owner?.id, ...(follow ? [follow] : []))
        : kind === "new" ? onNewSession?.(event.id, eventCreateSpec(override
          ? { ...event, create_model: override.model, create_thinking: override.thinking }
          : event))
          : kind === "ignore" ? onIgnore?.(event.id)
            : onIgnoreSource?.(event.source);
    return Promise.resolve(run).then(close);
  };

  const headBack = card && variant === "column"
    ? () => (step === "model" ? setStep("route") : close())
    : onBack;
  const headBackLabel = card && variant === "column"
    ? (step === "model" ? "Back to destinations" : "Back to Events")
    : "Back to sessions";
  const headTitle = card && variant === "column" ? decideTitle(card, step) : "Events";

  // The decision sheet is an overlay: registered, and Escape (the native Back
  // button sends one) walks its model page back, then dismisses it.
  useEffect(() => {
    if (!(card && variant === "sheet")) return undefined;
    const unregister = registerOverlay("inbox-decide");
    const onKey = (e) => {
      if (e.key !== "Escape") return;
      if (step === "model") setStep("route");
      else close();
    };
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("keydown", onKey);
      unregister();
    };
  }, [card, variant, step]); // eslint-disable-line react-hooks/exhaustive-deps

  let body;
  if (status === "loading") body = <InboxLoading />;
  else if (status === "error") body = <InboxError detail={health?.error} retrying={health?.retrying} onRetry={onRetry} />;
  else if (card && variant === "column") {
    body = (
      <div class="zi-body is-sub" key={`${card.event.id}-${step}`}>
        <DecideBody
          card={card}
          hooks={hooks}
          step={step}
          items={cards}
          models={models}
          defaultModel={defaultModel}
          override={override}
          setOverride={setOverride}
          setStep={setStep}
          onAct={act}
          onOpenSession={onOpenSession}
        />
      </div>
    );
  } else {
    body = (
      <div class="zi-body">
        <EventList
          items={cards}
          source={source}
          onSource={setSource}
          onOpen={open}
          stale={status === "stale"}
          health={health}
          onRetry={onRetry}
          hooks={hooks}
          onHooks={onHooks}
        />
      </div>
    );
  }

  const sheetOpen = card && variant === "sheet";

  return (
    <div class={`zi-inbox${phone ? " is-phone" : ""}${className ? ` ${className}` : ""}`}>
      <Head title={headTitle} onBack={headBack} backLabel={headBackLabel} menu={menu}
        onHooks={onHooks && !(card && variant === "column") ? () => onHooks() : undefined} />
      {body}
      {sheetOpen && (
        <>
          <div class="zi-scrim" ref={dismiss.veilRef} onClick={close} />
          <div
            class={`zi-sheet${dismiss.dragging ? " is-drag" : ""}`}
            role="dialog"
            aria-label={decideTitle(card, step)}
            ref={dismiss.sheetRef}
            {...dismiss.dragBind}
          >
            <span class="zi-grab" aria-hidden="true" />
            <Head
              title={decideTitle(card, step)}
              onBack={step === "model" ? () => setStep("route") : undefined}
              backLabel="Back to destinations"
              onClose={close}
              sheet
            />
            <div class="zi-sheet-body" key={`${card.event.id}-${step}`}>
              <DecideBody
                card={card}
                hooks={hooks}
                step={step}
                items={cards}
                models={models}
                defaultModel={defaultModel}
                override={override}
                setOverride={setOverride}
                setStep={setStep}
                onAct={act}
                onOpenSession={onOpenSession}
              />
            </div>
          </div>
        </>
      )}
    </div>
  );
}
