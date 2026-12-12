import { afterEach, expect, test } from "bun:test";
import { dockPill, excerpt, inWords, scrollToClearPill } from "./Quote.jsx";

// A stand-in for a DOM node: `closest` answers true for the selectors given.
const node = (...matching) => ({
  nodeType: 1,
  closest: (sel) => (matching.some((m) => sel.includes(m)) ? {} : null),
});

test("only prose that carries a message id, or your own message body, can be quoted", () => {
  expect(inWords(node(".zl-prose[data-q-id]"))).toBe(true);
  expect(inWords(node(".zl-user-body"))).toBe(true);
  // A tool row's or a session message's prose is .zl-prose too, with no id.
  expect(inWords(node())).toBe(false);
  // A quote already shown inside your message is not new words.
  expect(inWords({ nodeType: 1, closest: (sel) => (sel.includes("zl-user-body") || sel === ".qt-msg" ? {} : null) })).toBe(false);
  // Text nodes are judged by their parent.
  expect(inWords({ nodeType: 3, parentElement: node(".zl-user-body") })).toBe(true);
});

test("a selection under the docked pill asks for exactly the scroll that clears it", () => {
  // Frame 600 high: the pill takes 12 + 44 + 8 from the bottom.
  expect(scrollToClearPill(500, 600)).toBe(0);
  expect(scrollToClearPill(536, 600)).toBe(0);
  expect(scrollToClearPill(590, 600)).toBe(54);
  expect(scrollToClearPill(100, 600)).toBe(0);
});

const realMatchMedia = globalThis.matchMedia;
afterEach(() => { globalThis.matchMedia = realMatchMedia; });

test("the pill is docked by the pointer, not by the layout", () => {
  globalThis.matchMedia = (q) => ({ matches: q === "(pointer: coarse)" });
  expect(dockPill()).toBe(true);
  globalThis.matchMedia = () => ({ matches: false });
  expect(dockPill()).toBe(false);
  globalThis.matchMedia = undefined;
  expect(dockPill()).toBe(false);
});

test("an excerpt flattens line breaks so a 3-line clamp shows words, not blank lines", () => {
  expect(excerpt("a\n\n\n  b\tc", 100)).toBe("a b c");
  expect(excerpt("x".repeat(700), 600)).toHaveLength(600);
});

test("Select text on a long answer leaves upward scrolling to the reader", () => {
  // The selection extends below the frame, initially and as the reader moves up.
  expect(scrollToClearPill(1400, 600, 1800, "selectionchange")).toBe(0);
  expect(scrollToClearPill(1600, 600, 1800, "scroll")).toBe(0);
  // Even a short selection must not snap back under a manual scroll.
  expect(scrollToClearPill(590, 600, 20, "scroll")).toBe(0);
});
