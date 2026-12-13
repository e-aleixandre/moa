export function groupByProvider(models) {
  const groups = [];
  const seen = new Map();
  for (const model of models || []) {
    const provider = model.provider || "";
    if (!seen.has(provider)) {
      const group = { provider, items: [] };
      seen.set(provider, group);
      groups.push(group);
    }
    seen.get(provider).items.push(model);
  }
  return groups;
}

export function specMatches(model, query) {
  return (
    (model.codename || "").toLowerCase().includes(query) ||
    (model.name || "").toLowerCase().includes(query) ||
    (model.alias || "").toLowerCase().includes(query) ||
    (model.provider || "").toLowerCase().includes(query)
  );
}

// Legacy pins are bare catalog IDs. Keep the first route, preferring a
// native model over a custom provider mirror regardless of display order.
export function pinIndex(models) {
  const byID = new Map();
  for (const model of models || []) {
    if (!model.catalogId) continue;
    const first = byID.get(model.catalogId);
    if (!first || (first.providerName && !model.providerName)) byID.set(model.catalogId, model);
  }
  // An explicit route wins even if another provider uses it as an upstream ID.
  for (const model of models || []) byID.set(model.id, model);
  return byID;
}

export function pinnedModelSpecs(models, pinnedIDs) {
  const byID = pinIndex(models);
  return (pinnedIDs || []).map((id) => byID.get(id)).filter(Boolean);
}

export function visiblePinnedSpecs(models, expanded, threshold = 4) {
  return expanded ? models : models.slice(0, threshold);
}
