import { Check, ChevronRight, Pin } from "lucide-preact";
import { Print, ink } from "./FamilyIcon.jsx";
import { familyName, preferred, route, version } from "./families.js";

// Search and Edit target an exact catalog entry, never a whole family.
export function ModelRow({ model, editing, action }) {
  const props = action(model);
  const checked = props["aria-pressed"];
  return (
    <button {...props} class={`model ${editing ? "pinmode" : checked ? "selected" : ""}`}>
      <Print m={model} size={26} />
      <span class="meta">
        <span class="name">
          {familyName(model)} <span class="ver">{version(model)}</span>
        </span>
        <span class="via">
          {model.provider === "opencode" ? "OpenCode · " : ""}
          {route(model)}
        </span>
      </span>
      {editing ? (
        <Pin size={17} fill={checked ? "currentColor" : "none"} />
      ) : props.disabled ? (
        <small>No Daybreak</small>
      ) : (
        checked && <Check size={18} />
      )}
    </button>
  );
}

function Routes({ items, action }) {
  return (
    <div class="routes">
      {items.map((m) => {
        const props = action(m);
        return (
          <button {...props} key={m.id}>
            <span>
              {props["aria-pressed"] && <Check size={14} strokeWidth={2.8} />}
              {route(m)}
              {props.disabled && <small>No Daybreak</small>}
            </span>
          </button>
        );
      })}
    </div>
  );
}

export function FamilyRow({ family, catalog, provider, selected, blocked, action, open }) {
  const { name, releases } = family;
  const m = preferred(family, selected, blocked, catalog);
  const props = action(m);
  const current = props["aria-pressed"];
  const stack = releases.length > 1;
  const split = !stack && releases[0].length > 1;
  const v = version(m);
  const descriptor = /Gemini/i.test(m.name) ? `Gemini ${v}` : /Claude/i.test(m.name) ? `Claude ${v}` : v;
  const label = (
    <>
      <span class="engraving">
        <Print m={m} />
      </span>
      <span class="family-label">
        <b>
          {name}
          {stack && <em>{v}</em>}
        </b>
        <span>
          {split ? descriptor : route(m)}
          {stack && props.disabled && " · No Daybreak"}
        </span>
      </span>
    </>
  );
  if (stack)
    return (
      <div class={`family stack ${current ? "is-current" : ""}`}>
        <button class="quick" {...props} onClick={current ? open : props.onClick}>
          {label}
          {current && <Check size={16} />}
        </button>
        <button
          type="button"
          class="show-versions"
          data-pick="versions"
          data-family={name}
          data-provider={provider || ""}
          onClick={open}
          aria-label={`${name} · ${releases.length} versions`}
        >
          <span>
            {releases.length} versions <ChevronRight size={15} />
          </span>
        </button>
      </div>
    );
  if (split)
    return (
      <div class="family split">
        <button {...props} class="quick">
          {label}
        </button>
        <Routes items={releases[0]} action={action} />
      </div>
    );
  return (
    <button {...props} class="family single">
      {label}
      <span class="family-version">
        {current && <Check size={15} />}
        {name === "Grok" ? `v${v}` : name === "Fable" ? descriptor : v}
        {props.disabled && <small>No Daybreak</small>}
      </span>
    </button>
  );
}

export function Releases({ family, selected, action }) {
  return (
    <>
      <div class="release-caption">
        <span>{family.releases.length} versions</span>
        <span>Access</span>
      </div>
      <div class="release-list">
        {family.releases.map((items) => {
          const first = items[0];
          const current = items.some((m) => m.id === selected);
          const cls = `release ${current ? "is-current" : ""}`;
          const number = version(first) || family.name;
          if (items.length > 1)
            return (
              <div key={first.id} class={`${cls} multi`} style={{ "--ink": ink(first) }}>
                <span class="release-number">{number}</span>
                <Routes items={items} action={action} />
              </div>
            );
          const props = action(first);
          return (
            <button {...props} class={cls} key={first.id}>
              <span class="release-number">
                {number}
                {current && <Check size={17} />}
              </span>
              <span class="release-access">{props.disabled ? "No Daybreak" : route(first)}</span>
            </button>
          );
        })}
      </div>
    </>
  );
}
