import { expect, test } from 'bun:test';
import { coldOfferVisible } from './cold-offer.js';

// Model the scroll clip and hit testing separately from the quote. Even a
// positive quote is not permission to clear if the offer is out of sight.
function view() {
  const part = x => ({
    getBoundingClientRect: () => ({ left: x, top: 50, width: 20, height: 20 }),
    contains(hit) { return hit === this; },
  });
  const label = part(10), button = part(40);
  const line = {
    dataset: { coldOffer: 's1' },
    ownerDocument: { elementFromPoint: x => x === 20 ? label : button },
    querySelector: name => name === '.ud-label' ? label : button,
  };
  const input = { closest: () => ({ querySelector: () => line.dataset.coldOffer ? line : null }) };
  return { input, line, button };
}

test('at expiry, a line that has not painted cannot offer a cut', () => {
  const { input, line } = view();
  delete line.dataset.coldOffer;
  expect(coldOfferVisible(input, 's1')).toBe(false);
});

test('reading older messages scrolls the line out of the hit area', () => {
  const { input, line } = view();
  line.ownerDocument.elementFromPoint = () => null;
  expect(coldOfferVisible(input, 's1')).toBe(false);
});

test('only the sending pane with both the label and an active Keep it qualifies', () => {
  const { input, button } = view();
  expect(coldOfferVisible(input, 's1')).toBe(true);
  expect(coldOfferVisible(input, 's2')).toBe(false);
  button.disabled = true;
  expect(coldOfferVisible(input, 's1')).toBe(false);
});
