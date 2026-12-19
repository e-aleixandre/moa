import { Fragment } from "preact";
import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { tap } from "../../data/haptics.js";
import { api } from "../../data/api.js";
import { registerOverlay } from "../../data/overlays.js";
import { addToast } from "../../data/notifications.js";
import { thinkingOptionsFor, thinkingPositionFor } from "../../data/selectors.js";
import { groupByProvider, pinIndex } from "./model-selector-model.js";
import { useSheetDismiss } from "../../hooks/useSheetDismiss.js";
import {
  ArrowDown,
  ArrowLeft,
  ArrowRight,
  ArrowUp,
  ChevronLeft,
  ChevronRight,
  CornerDownLeft,
  Search,
  SearchX,
  Sunrise,
  X,
  Zap,
} from "lucide-preact";
import { Field } from "../../primitives/Field/Field.jsx";
import { daybreakBlocks, supportsDaybreak } from "../Daybreak/daybreak-model.js";
import { families, matchesSearch, providerName, remember, route } from "./families.js";
import { Print, ink } from "./FamilyIcon.jsx";
import { FamilyRow, ModelRow, Releases } from "./FamilyRows.jsx";
import { Thinking, useThinkingSelection } from "./Thinking.jsx";
import "./ModelSelector.css";
import "../Daybreak/Daybreak.css";

function Toggle({ name, note, on, change }) {
  return (
    <button
      type="button"
      role="switch"
      aria-label={name}
      aria-checked={on}
      class="toggle"
      onClick={() => change(!on)}
    >
      {name === "Fast" ? <Zap size={15} /> : <Sunrise size={16} />}
      <span>
        {name}
        <small>{note}</small>
      </span>
      <i />
    </button>
  );
}

const PICK_TITLES = { model: "Model", perm: "Permissions" };

export function thinkingButtonsFor(spec, sessionProvider) {
  return thinkingOptionsFor(spec, sessionProvider).map((option) => ({
    ...option,
    label: option.label === "xhigh" ? "Extra" : option.label.charAt(0).toUpperCase() + option.label.slice(1),
  }));
}

function modelIsSelected(model, selected) {
  return model.id === selected || model.name === selected;
}

// useOpening counts the openings of a host that stays mounted to leave. A
// reopen during the exit cancels it (usePresence), so without a fresh key the
// picker inside would come back still in whatever mode it was left in.
function useOpening(leaving) {
  const [opening, setOpening] = useState(0);
  const wasLeaving = useRef(leaving);
  useEffect(() => {
    if (wasLeaving.current && !leaving) setOpening((n) => n + 1);
    wasLeaving.current = leaving;
  }, [leaving]);
  return opening;
}

export function usePickView(kind) {
  const [view, setView] = useState("root");
  useEffect(() => {
    setView("root");
  }, [kind]);
  return { view, setView, head: <span class="zl-side-title is-eyebrow">{PICK_TITLES[kind] || kind}</span> };
}

export function ModelSelector({
  models: catalog = [],
  selected,
  thinking = "off",
  fast = false,
  fastSupported = false,
  fastNote = "",
  daybreak = false,
  onDaybreakChange,
  onClose,
  onSelect,
  onThinkingChange,
  onFastChange,
  embedded = false,
  modelOnly = false,
  sessionModel,
  sessionProvider,
  view: viewProp,
  setView: setViewProp,
  pinnedIDs: pinnedIDsProp,
  onPinnedChange,
  ...rest
}) {
  const hosted = typeof setViewProp === "function";
  const [innerView, setInnerView] = useState("root");
  const view = hosted ? viewProp : innerView;
  const setView = hosted ? setViewProp : setInnerView;
  // null until the preference arrives, so the empty-state line does not
  // flash on every opening before the pins land.
  const [fetchedPins, setFetchedPins] = useState(null);
  const fetchedPinsRef = useRef(null);
  const [labPins, setLabPins] = useState(null);
  const preferenceRevisionRef = useRef(0);
  const preferenceQueueRef = useRef(Promise.resolve());
  const [pinning, setPinning] = useState(false);
  // The Pinned grid while pinning: what was pinned on entry stays put, so an
  // unpinned chip does not vanish from under the finger and the next tap does
  // not land on its neighbour. Undoing a mis-tap is the same tap again.
  const [roster, setRoster] = useState(null);
  const controlledPins = pinnedIDsProp != null;
  // A caller can turn this reduced picker on while the full picker is still
  // mounted. Never leave an invisible pinning mode behind: model-only chips
  // must retain their one meaning, choosing a model, in that render too.
  const pinningActive = pinning && !modelOnly;
  const pinnedIDs = controlledPins
    ? onPinnedChange
      ? pinnedIDsProp
      : (labPins ?? pinnedIDsProp)
    : fetchedPins || [];
  const pinsLoaded = controlledPins || fetchedPins !== null;

  const selectedSpec = useMemo(
    () =>
      catalog.find(
        (model) => (!sessionProvider || model.provider === sessionProvider) && modelIsSelected(model, selected),
      ),
    [catalog, selected, sessionProvider],
  );
  // Retired models still drive the session controls, never a pick or pin.
  const models = useMemo(() => catalog.filter((m) => !m.retired), [catalog]);
  const byPin = useMemo(() => pinIndex(models), [models]);
  const pinned = useMemo(
    () => pinnedIDs.map((id) => byPin.get(id) || (controlledPins && models.find((m) => m.name === id))).filter(Boolean),
    [models, byPin, pinnedIDs, controlledPins],
  );
  const pinnedGrid = useMemo(() => {
    if (!pinningActive || !roster) return pinned;
    const kept = roster.map((id) => models.find((model) => model.id === id)).filter(Boolean);
    return [...kept, ...pinned.filter((model) => !roster.includes(model.id))];
  }, [pinningActive, roster, pinned, models]);
  const thinkOpts = thinkingButtonsFor(selectedSpec, sessionProvider);
  const [thinkValue, selectThinking] = useThinkingSelection(
    selectedSpec?.id,
    thinkingPositionFor(thinking, selectedSpec, sessionProvider),
    onThinkingChange,
  );
  const applyPinnedIDs = (ids) => {
    fetchedPinsRef.current = ids;
    setFetchedPins(ids);
  };

  useEffect(() => {
    if (modelOnly || controlledPins) return undefined;
    let live = true;
    const revision = preferenceRevisionRef.current;
    api("GET", "/api/model-preferences")
      .then((preferences) => {
        if (live && revision === preferenceRevisionRef.current) {
          applyPinnedIDs(preferences?.pinned_models || []);
        }
      })
      .catch(() => {
        if (live && revision === preferenceRevisionRef.current) applyPinnedIDs([]);
      });
    return () => {
      live = false;
    };
  }, [modelOnly, controlledPins]);

  useEffect(() => {
    if (!modelOnly) return;
    setPinning(false);
    setRoster(null);
  }, [modelOnly]);

  const togglePinning = () => {
    setRoster(pinning ? null : pinned.map((model) => model.id));
    setPinning(!pinning);
  };

  // One tap, one PATCH, applied at once. Requests run in order so the last tap
  // is the one the server keeps, and only the latest answer is adopted.
  //
  // A failure does NOT put back a local snapshot: with two taps in flight, the
  // snapshot taken before the second one already contains the first one's
  // optimistic guess, so restoring it can leave a model drawn as pinned that
  // the server never stored. The server is the one that knows, so we ask it
  // instead of reconstructing it here.
  const togglePin = (model) => {
    // Read from the ref, not from the rendered `pinnedIDs`: two taps in the
    // same frame both see the same stale render, and the second one would
    // compute its list without the first one's model, dropping a pin the user
    // just made. The ref carries what the previous tap already applied.
    const current = controlledPins ? pinnedIDs : fetchedPinsRef.current || pinnedIDs;
    const existing = current.find((id) => byPin.get(id) === model || (controlledPins && id === model.name));
    const shouldPin = existing === undefined;
    const key = existing ?? (byPin.get(model.catalogId) === model && !model.providerName ? model.catalogId : model.id);
    const next = shouldPin ? [...current, key] : current.filter((id) => id !== key);
    if (controlledPins) {
      if (onPinnedChange) onPinnedChange(next);
      else setLabPins(next);
      return;
    }
    const before = fetchedPinsRef.current || [];
    const revision = ++preferenceRevisionRef.current;
    applyPinnedIDs(next);
    const request = preferenceQueueRef.current
      .catch(() => {})
      .then(() => api("PATCH", "/api/model-preferences", { model_id: key, pinned: shouldPin }));
    preferenceQueueRef.current = request;
    request
      .then((preferences) => {
        if (revision === preferenceRevisionRef.current) applyPinnedIDs(preferences?.pinned_models || next);
      })
      .catch((error) => {
        addToast({
          title: `Could not ${shouldPin ? "pin" : "unpin"} ${model.codename || model.name}`,
          detail: error?.message,
          type: "error",
        });
        if (revision !== preferenceRevisionRef.current) return undefined;
        // Re-read, and only adopt it while no newer tap has happened. If even
        // this fails there is nothing better than the last snapshot we hold.
        return api("GET", "/api/model-preferences")
          .then((preferences) => {
            if (revision === preferenceRevisionRef.current) applyPinnedIDs(preferences?.pinned_models || []);
          })
          .catch(() => {
            if (revision === preferenceRevisionRef.current) applyPinnedIDs(before);
          });
      });
  };

  const [query, setQuery] = useState("");
  const [searchOpen, setSearchOpen] = useState(false);
  const [detail, setDetail] = useState(null);
  const input = useRef(null);
  const root = useRef(null);
  const list = useRef(null);
  const scroll = useRef(0);
  const start = useRef(null);
  const searching = searchOpen || !!query.trim();
  const home = view === "root" && !modelOnly && !searching;
  const current = selectedSpec?.id;
  const extra = home && !pinningActive && selectedSpec && !selectedSpec.retired && !pinned.includes(selectedSpec);
  const entries = searching
    ? models.filter((m) => matchesSearch(m, query))
    : home
      ? extra
        ? [selectedSpec, ...pinnedGrid]
        : pinnedGrid
      : view === "providers" || view === "root"
        ? models
        : models.filter((m) => m.provider === view);
  const exact = pinningActive || searching;
  const sections = !home && !searching ? groupByProvider(entries) : [{ items: entries }];
  const rows = sections.map(({ provider, items }) => ({ provider, items, groups: exact ? [] : families(items) }));
  const family =
    detail && rows.find((row) => row.provider === detail.provider)?.groups.find((g) => g.name === detail.name);
  const first = family?.releases[0][0];
  const blocked = (m) => !pinningActive && daybreakBlocks(m, models, daybreak);
  const action = (m) => {
    const disabled = blocked(m);
    const label = `${m.name} · ${route(m)}`;
    return {
      type: "button",
      "data-pick": m.id,
      disabled,
      "aria-label": (pinningActive ? "Pin " : "") + label + (disabled ? ", No Daybreak" : ""),
      "aria-pressed": pinningActive ? pinned.includes(m) : m.id === current,
      title: label,
      style: { "--ink": ink(m) },
      onClick: () => {
        if (pinningActive) return togglePin(m);
        if (disabled) return;
        remember(m);
        onSelect?.(m.id);
      },
    };
  };
  const navigate = (next) => {
    input.current?.blur();
    setQuery("");
    setSearchOpen(false);
    setDetail(null);
    setView(next);
  };
  const edit = () => {
    togglePinning();
    if (pinningActive) navigate("root");
  };
  const back = () => {
    setDetail(null);
    requestAnimationFrame(() => {
      if (!list.current) return;
      list.current.scrollTop = scroll.current;
      const trigger = [...list.current.querySelectorAll(".show-versions")].find(
        (el) => el.dataset.family === detail.name && el.dataset.provider === (detail.provider || ""),
      );
      trigger?.focus({ preventScroll: true });
    });
  };
  const showThinking = !modelOnly && thinkOpts.length > 0;
  const showFast = !!selectedSpec && fastSupported && !!onFastChange;
  const showDaybreak = supportsDaybreak(selectedSpec) && !!onDaybreakChange;
  const prefs = !modelOnly && !pinningActive && (showThinking || showFast || showDaybreak);
  useEffect(() => {
    if (!root.current) return;
    if (root.current.closest(".zl-pop")) input.current?.focus({ preventScroll: true });
    else if (onClose) root.current.focus({ preventScroll: true });
  }, []);
  useEffect(() => {
    if (list.current) list.current.scrollTop = 0;
  }, [query, view, pinningActive, searchOpen]);
  useEffect(() => {
    if (family) root.current?.querySelector(".back")?.focus({ preventScroll: true });
  }, [detail]);

  function key(e) {
    if (e.isComposing || e.defaultPrevented) return;
    const typing = e.target === input.current;
    if (e.key === "Escape") {
      if (family) back();
      else if (searching || view !== "root") navigate("root");
      else if (pinningActive) edit();
      else return; // the host closes the dialog
    } else if (family && e.key === "ArrowLeft") back();
    else if ((!typing && e.key === "/") || ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k")) {
      if (family) setDetail(null);
      requestAnimationFrame(() => input.current?.focus());
    } else if (e.metaKey || e.ctrlKey || e.altKey || e.target.closest(".effort")) return;
    else if (["ArrowDown", "ArrowUp"].includes(e.key)) {
      const buttons = [...root.current.querySelectorAll("[data-pick]:not(:disabled)")];
      const i = buttons.indexOf(e.target);
      const down = e.key === "ArrowDown";
      const next =
        i < 0 ? (down ? 0 : buttons.length - 1) : (i + (down ? 1 : -1) + buttons.length) % buttons.length;
      buttons[next]?.focus();
    } else if (typing && e.key === "Enter") root.current.querySelector("[data-pick]:not(:disabled)")?.click();
    else if (
      !family &&
      !pinningActive &&
      showThinking &&
      !(typing && query) &&
      ["ArrowLeft", "ArrowRight"].includes(e.key)
    ) {
      const i = thinkOpts.findIndex((t) => t.value === thinkValue);
      const n = thinkOpts.length;
      const next = thinkOpts[(i + n + (e.key === "ArrowRight" ? 1 : -1)) % n].value;
      if (next !== thinkValue) {
        tap("select");
        selectThinking(next);
      }
    } else if (!family && !typing && e.key.length === 1 && e.key !== " ") {
      input.current?.focus();
      setQuery(query + e.key);
    } else return;
    e.preventDefault();
    e.stopPropagation();
  }
  const edgeSwipe = family
    ? {
        onTouchStart: (e) => {
          const t = e.touches[0];
          start.current = t.clientX - e.currentTarget.getBoundingClientRect().left < 30 ? t : null;
        },
        onTouchEnd: (e) => {
          const a = start.current,
            t = e.changedTouches[0];
          if (a && t.clientX - a.clientX > 55 && Math.abs(t.clientY - a.clientY) < 38) back();
          start.current = null;
        },
      }
    : {};
  const heading = pinningActive
    ? "Edit pins"
    : searching && query.trim()
      ? "Results"
      : !home
        ? "All models"
        : extra
          ? "Current & pinned"
          : "Pinned";
  const close = onClose && (
    <button type="button" class="x" aria-label="Close" onClick={onClose}>
      <X size={18} />
    </button>
  );
  return (
    <div
      class={`model-selector ${searching ? "filtering" : ""} ${home && !pinningActive ? "pinned" : ""}`}
      ref={root}
      tabIndex={-1}
      onKeyDown={key}
      style={{ "--tone": ink(selectedSpec || {}) }}
      {...rest}
    >
      {family ? (
        <div class="versions" {...edgeSwipe}>
          <div class="pick-head">
            <button type="button" class="back" aria-label="Back to models" onClick={back}>
              <ChevronLeft size={22} />
            </button>
            <Print m={first} />
            <h2>{family.name}</h2>
            <span>{providerName(first.provider, first.providerName)}</span>
            {close}
          </div>
          <Releases family={family} selected={current} action={action} />
        </div>
      ) : (
        <>
          <div class="pick-head">
            <h2>Model</h2>
            {!modelOnly && (
              <button type="button" class="see-all" onClick={() => navigate(home ? "providers" : "root")}>
                {home ? "All models" : "Pinned"}
                <ChevronRight size={14} />
              </button>
            )}
            {close}
          </div>
          <Field
            variant="inset"
            class="search"
            inputRef={input}
            type="search"
            value={query}
            aria-label="Search models"
            leading={<Search size={19} />}
            spellcheck={false}
            autocapitalize="off"
            autocomplete="off"
            enterKeyHint="search"
            placeholder={`Search ${models.length} models`}
            onFocus={() => {
              if (!root.current.closest(".zl-pop")) setSearchOpen(true);
            }}
            onClick={() => setSearchOpen(true)}
            onInput={(e) => setQuery(e.currentTarget.value)}
            trailing={
              searching ? (
                <button type="button" class="clear" aria-label="Clear search" onClick={() => navigate("root")}>
                  <X size={15} />
                </button>
              ) : (
                <kbd>⌘ K</kbd>
              )
            }
          />
          <div class="group-title">
            {heading}
            {(!home || pinningActive) && (
              <span class="count">{pinningActive ? pinned.length : entries.length}</span>
            )}
            {pinningActive && <span class="edit-hint">Tap to pin or unpin</span>}
            {!modelOnly && pinsLoaded && (
              <button
                type="button"
                class="link"
                aria-label={pinningActive ? "Done pinning models" : "Edit pinned models"}
                onClick={edit}
              >
                {pinningActive ? "Done" : "Edit"}
              </button>
            )}
          </div>
          <div class="list" ref={list}>
            {home && !selectedSpec && (sessionModel || selected) && (
              <div class="custom">
                {sessionModel || selected}
                <small>Not in catalog</small>
              </div>
            )}
            {rows.map(({ provider, items, groups }) => (
              <Fragment key={provider || "results"}>
                {provider && <div class="provider">{providerName(provider, items[0]?.providerName)}</div>}
                {exact
                  ? items.map((m) => <ModelRow key={m.id} model={m} editing={pinningActive} action={action} />)
                  : groups.map((group) => (
                      <FamilyRow
                        key={group.name}
                        family={group}
                        catalog={home ? models : undefined}
                        provider={provider}
                        action={action}
                        selected={current}
                        blocked={blocked}
                        open={() => {
                          scroll.current = list.current?.scrollTop || 0;
                          setDetail({ provider, name: group.name });
                        }}
                      />
                    ))}
              </Fragment>
            ))}
            {home && pinsLoaded && !pinnedGrid.length && (
              <p class="hint">
                {pinningActive
                  ? "Open All models and tap one to pin it."
                  : "Tap Edit to keep your go-to models here."}
              </p>
            )}
            {!home && !entries.length && (
              <div class="empty">
                <SearchX size={24} />
                No models found
                <button type="button" onClick={() => navigate("providers")}>
                  Browse all {models.length} models
                </button>
              </div>
            )}
          </div>
        </>
      )}
      {prefs && (
        <div class="prefs">
          {showThinking && (
            <>
              <div class="thinking">Thinking</div>
              <Thinking key={current} options={thinkOpts} value={thinkValue} onChange={selectThinking} />
            </>
          )}
          {(showFast || showDaybreak) && (
            <div class="toggles">
              {showFast && (
                <Toggle
                  name="Fast"
                  note={fastNote || "Billed at a premium rate"}
                  on={fast}
                  change={onFastChange}
                />
              )}
              {showDaybreak && (
                <Toggle
                  name="Daybreak"
                  note="Applies from the next request"
                  on={daybreak}
                  change={onDaybreakChange}
                />
              )}
            </div>
          )}
        </div>
      )}
      <div class="keyhelp">
        <span>
          <ArrowUp />
          <ArrowDown /> Move
        </span>
        <span>
          <CornerDownLeft /> {pinningActive ? "Pin" : "Select"}
        </span>
        {prefs && showThinking && !family && (
          <span>
            <ArrowLeft />
            <ArrowRight /> Thinking
          </span>
        )}
        <span>
          <kbd>esc</kbd> {family || !home || pinningActive ? "Back" : "Close"}
        </span>
      </div>
    </div>
  );
}

// PickerPopover — desktop host. Anchored to its button, opens upward. The
// catalogue renders it inside `.zl-st-anchor`; production portals it so a
// pane's overflow:hidden cannot clip it. Escape and a click on the veil
// (owned by the host) close it.
export function PickerPopover({
  kind,
  models,
  onClose,
  children,
  class: extraClass,
  style,
  popoverRef,
  leaving = false,
}) {
  const v = { ...usePickView(kind), onClose };
  const opening = useOpening(leaving);
  useEffect(() => {
    if (!onClose) return undefined;
    const k = (e) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", k);
    return () => window.removeEventListener("keydown", k);
  }, [onClose]);
  return (
    <div
      class={`zl-pop${kind === "model" ? " model-host" : ""}${extraClass ? ` ${extraClass}` : ""}${leaving ? " is-leaving" : ""}`}
      role="dialog"
      aria-label={PICK_TITLES[kind] || kind}
      style={style}
      ref={popoverRef}
    >
      {kind !== "model" && <div class="zl-side-head is-pop">{v.head}</div>}
      <Fragment key={opening}>{typeof children === "function" ? children(v) : children}</Fragment>
    </div>
  );
}

// PickerSheet — phone host. Same content, same head as the drawer (eyebrow
// and X), a grabber because it is the one surface you can also drag away.
// `includeScrim` is for production, which has no lab veil of its own;
// the catalogue Phone already paints `.zl-scrim.is-sheet` next to this.
// `dismissible` is the other production-only half: the swipe-down gesture and
// the Escape key. The catalogue's static mock wires neither, so it opts out.
export function PickerSheet({
  kind,
  models,
  onClose,
  includeScrim = false,
  dismissible = false,
  leaving = false,
  children,
}) {
  const v = { ...usePickView(kind), onClose };
  const opening = useOpening(leaving);
  const dismiss = useSheetDismiss({ onClose: dismissible ? onClose : undefined });
  useEffect(() => {
    if (!dismissible || !onClose) return undefined;
    const onKey = (e) => { if (e.key === "Escape") onClose(); };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [dismissible, onClose]);
  // A dismissible sheet is a real overlay: visible to the registry (so the
  // native Back button closes it through the Escape above) until it starts
  // leaving.
  useEffect(
    () => (dismissible && onClose && !leaving ? registerOverlay(`picker-sheet-${kind}`) : undefined),
    [dismissible, onClose, leaving, kind],
  );
  return (
    <>
      {includeScrim && (
        <div
          class={`zl-scrim is-sheet${leaving ? " is-leaving" : ""}`}
          ref={dismissible ? dismiss.veilRef : undefined}
          onClick={onClose}
        />
      )}
      <div
        class={`zl-sheet${kind === "model" ? " model-host" : ""}${leaving ? " is-leaving" : ""}`}
        role="dialog"
        aria-label={PICK_TITLES[kind] || kind}
        ref={dismissible ? dismiss.sheetRef : undefined}
        {...(dismissible ? dismiss.dragBind : {})}
      >
        <span class="zl-grab" aria-hidden="true" />
        {kind !== "model" && (
          <div class="zl-side-head is-sheet">
            {v.head}
            <button type="button" class="zl-x" onClick={onClose} aria-label="Close">
              <svg viewBox="0 0 16 16" aria-hidden="true">
                <path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" />
              </svg>
            </button>
          </div>
        )}
        <div class="zl-sheet-body">
          <Fragment key={opening}>{typeof children === "function" ? children(v) : children}</Fragment>
        </div>
      </div>
    </>
  );
}

export { PICK_TITLES };
