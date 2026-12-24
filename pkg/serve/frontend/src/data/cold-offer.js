// Read the actual sending pane, before optimistic rendering or clearing the
// voice draft. A loaded quote alone says nothing about what the user saw.
export function coldOfferVisible(input, sessionId) {
  const pane = input?.closest?.('.zl-pane, .mconv, .conversation-main');
  const line = pane?.querySelector?.('[data-cold-offer]');
  if (!line || line.dataset.coldOffer !== sessionId || line.ownerDocument.hidden) return false;
  // Recheck synchronously: scroll, keyboard and overlays can change since
  // the last paint. Both the warning and Keep it must be in view.
  return ['.ud-label', '.ud-action'].every(selector => {
    const el = line.querySelector(selector);
    if (!el || el.disabled || el.checkVisibility?.({ opacityProperty: true, visibilityProperty: true }) === false) return false;
    const { left, top, width, height } = el.getBoundingClientRect();
    if (!width || !height) return false;
    const hit = line.ownerDocument.elementFromPoint(left + width / 2, top + height / 2);
    return !!hit && el.contains(hit);
  });
}
