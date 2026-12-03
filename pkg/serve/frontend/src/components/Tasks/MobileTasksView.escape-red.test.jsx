import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";

// RED (review of PR #184): with an overlay above the phone's Tasks view (the
// command palette, a sheet), Escape must reach that overlay — the top one —
// and leave Tasks where it is (decisions/hojas-en-movil: each key goes once,
// to the top). Tasks' root page now registers useEscape(true, back), whose
// document CAPTURE listener stops the key before any overlay hears it.
const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const { MobileTasksView } = await import("./MobileTasksView.jsx?real-hooks");

let restore; let root; let docListeners;
beforeEach(() => {
  restore = installMiniDom();
  docListeners = [];
  document.addEventListener = (type, fn, opts) => docListeners.push({ type, fn, capture: opts === true || !!opts?.capture });
  document.removeEventListener = (type, fn, opts) => {
    const capture = opts === true || !!opts?.capture;
    docListeners = docListeners.filter((l) => !(l.type === type && l.fn === fn && l.capture === capture));
  };
  globalThis.requestAnimationFrame ??= (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame ??= (id) => clearTimeout(id);
  root = document.createElement("div");
});
afterEach(() => { render(null, root); restore(); });

// A keydown that reaches document: capture listeners first, then bubble ones,
// honouring stopPropagation the way a browser does at the document node.
function pressEscape() {
  const ev = { key: "Escape", stopped: false, stopPropagation() { this.stopped = true; }, preventDefault() {} };
  for (const l of docListeners.filter((x) => x.type === "keydown" && x.capture)) { if (ev.stopped) break; l.fn(ev); }
  for (const l of docListeners.filter((x) => x.type === "keydown" && !x.capture)) { if (ev.stopped) break; l.fn(ev); }
}

test("Escape with an overlay over Tasks closes the overlay, not Tasks", async () => {
  let left = 0;
  render(h(MobileTasksView, { onBack: () => { left += 1; } }), root);
  await new Promise((r) => setTimeout(r, 150));
  // The overlay opened after Tasks, listening the way MobileSheet and the
  // palette do (document, bubble phase).
  let overlayClosed = 0;
  document.addEventListener("keydown", (e) => { if (e.key === "Escape") overlayClosed += 1; });
  pressEscape();
  expect(overlayClosed).toBe(1);
  expect(left).toBe(0);
});
