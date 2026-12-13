// Pure list logic behind the subagent model allowlist, kept out of the
// component so the "empty means everything" rule can be tested directly —
// getting it backwards would silently forbid every delegation.

import { pinIndex } from "../ModelSelector/model-selector-model.js";

// Read legacy bare IDs on their canonical route only. Older catalogs lack
// the server's resolution hint; prefer native routes there, as for pins.
export function subagentChoices(models) {
  const legacy = pinIndex(models);
  const counts = new Map();
  for (const { catalogId } of models) {
    const key = catalogId.toLowerCase();
    counts.set(key, (counts.get(key) || 0) + 1);
  }
  return models.map((model) => {
    const { catalogId, providerName } = model;
    const nested = catalogId.includes("/");
    const bareIdMatches = model.bareIdMatches ?? (!nested && legacy.get(catalogId) === model);
    const qualify = providerName || nested || !bareIdMatches || counts.get(catalogId.toLowerCase()) > 1;
    return { ...model, bareIdMatches, policyId: qualify ? model.id : catalogId };
  });
}

// A bare ID and its qualified spelling count as one grant, never two.
export function selectedModels(models, allowed) {
  const ids = new Set(allowed);
  return models.filter((m) => ids.has(m.id) || (m.bareIdMatches && ids.has(m.catalogId)))
    .map((m) => m.policyId);
}

// scopeForAllowed maps a stored policy onto the segmented control: an empty
// (or missing) list is the unrestricted default, not an empty selection.
export function scopeForAllowed(allowed) {
  return allowed && allowed.length ? "selected" : "all";
}

// nextAllowedModels returns the list to persist after toggling one model,
// rebuilt in catalog order so the saved policy reads like the list on screen
// rather than in click order.
export function nextAllowedModels(models, allowed, id, checked) {
  const selected = new Set(selectedModels(models, allowed));
  return models.map((m) => m.policyId).filter((key) => key === id ? checked : selected.has(key));
}

// allowedCount reports how many of a provider's models are allowed, for the
// "3/5" badge on the collapsed provider row — the only feedback the user gets
// about a folded group.
export function allowedCount(models, allowed) {
  return selectedModels(models, allowed).length;
}

// createAllowedModelsWriter serializes the PATCHes behind the allowlist.
//
// The list is stored as one whole policy, so two writes racing means the
// loser's payload wins on the server. Rapid toggling used to send a snapshot
// taken when the click happened, which was already stale by the time the
// request left; here every send reads the CURRENT desired list, and changes
// that arrive while a request is in flight are coalesced into the next one.
// The server's answer is only adopted when nothing newer is pending, so a
// late reply can never resurrect a state the user has already moved past.
export function createAllowedModelsWriter({ send, apply, onError }) {
  let current = [];
  let confirmed = [];
  let sending = false;
  let dirty = false;

  const flush = () => {
    if (sending || !dirty) return;
    sending = true;
    dirty = false;
    send(current)
      .then((policy) => {
        sending = false;
        confirmed = policy?.allowed_models || [];
        if (!dirty) {
          current = confirmed;
          apply?.(confirmed);
        }
        flush();
      })
      .catch((error) => {
        sending = false;
        dirty = false;
        current = confirmed;
        apply?.(confirmed);
        onError?.(error);
      });
  };

  return {
    // reset seeds the writer with what the server already has (initial load).
    reset(ids) {
      current = ids || [];
      confirmed = current;
      dirty = false;
    },
    current: () => current,
    // update computes the next list from the latest one, not from a snapshot
    // captured in a render closure. Returning null means "nothing to do".
    update(compute) {
      const next = compute(current);
      if (!next) return;
      current = next;
      apply?.(next);
      dirty = true;
      flush();
    },
  };
}

const REMEMBERED_KEY = "moa.subagentModels.lastRestricted";
let rememberedInMemory = [];

function storage() {
  try { return globalThis.localStorage || null; } catch { return null; }
}

// rememberRestricted keeps the last non-empty list so that flipping to "All
// models" (which persists [] server-side) does not lose the user's selection.
// The server format is untouched; this is a client-side convenience.
export function rememberRestricted(ids) {
  if (!ids || !ids.length) return;
  rememberedInMemory = [...ids];
  try { storage()?.setItem(REMEMBERED_KEY, JSON.stringify(rememberedInMemory)); } catch { /* storage unavailable */ }
}

export function recalledRestricted() {
  if (rememberedInMemory.length) return rememberedInMemory;
  try {
    const parsed = JSON.parse(storage()?.getItem(REMEMBERED_KEY) || "[]");
    return Array.isArray(parsed) ? parsed.filter((id) => typeof id === "string") : [];
  } catch {
    return [];
  }
}

// selectedScopeList is the list to persist when switching to "Selected only":
// the remembered selection minus models gone from the catalog, else everything.
export function selectedScopeList(models) {
  const kept = selectedModels(models, recalledRestricted());
  return kept.length ? kept : models.map((model) => model.policyId);
}

export function resetRememberedRestricted() {
  rememberedInMemory = [];
  try { storage()?.removeItem(REMEMBERED_KEY); } catch { /* storage unavailable */ }
}
