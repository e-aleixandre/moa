// Run by Sheet.test.jsx in a clean process: real hooks, and a focus that moves.
import { expect } from "bun:test";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";

installMiniDom();
delete globalThis.document.body; // no portal: the sheets are drawn in place
const keys = new Set();
document.addEventListener = (type, fn) => { if (type === "keydown") keys.add(fn); };
document.removeEventListener = (type, fn) => keys.delete(fn);
const root = document.createElement("div");
const scrolled = [];
Object.getPrototypeOf(root).focus = function (options) {
  document.activeElement = this;
  if (!options?.preventScroll) scrolled.push(this.className);
};
const query = Object.getPrototypeOf(root).querySelectorAll;
Object.getPrototypeOf(root).querySelectorAll = function (selector) {
  return selector.includes("button:not") ? this.all((n) => n.localName === "button") : query.call(this, selector);
};
const { Sheet } = await import("./Sheet.jsx");

// As in the app: the question's sheet sits before the panel that opens it.
const draw = (open) => act(() => render(
  <>
    <Sheet open={open === "question"} class="question"><button class="q-first" /><button class="q-last" /></Sheet>
    <button class="trigger" />
    <Sheet open={open === "panel"} class="panel"><button class="row" /></Sheet>
  </>, root));
const one = (name) => root.byClass(name)[0];
const focused = () => document.activeElement.className;
const press = (init) => { const e = { preventDefault() {}, ...init }; for (const fn of [...keys]) fn(e); };

draw(null);
one("trigger").focus({ preventScroll: true });
draw("panel");
expect(focused()).toBe("row");

// One action closes the panel and opens the question: the focus ends in it.
draw("question");
expect(focused()).toBe("q-first");

// Tab stays in it, from its ends and from the panel, where a press on text
// leaves the focus.
press({ key: "Tab", shiftKey: true });
expect(focused()).toBe("q-last");
press({ key: "Tab" });
expect(focused()).toBe("q-first");
one("question").focus({ preventScroll: true });
press({ key: "Tab", shiftKey: true });
expect(focused()).toBe("q-last");

// Closed: back to what opened the panel, not to a row that is gone.
scrolled.length = 0;
draw(null);
expect(focused()).toBe("trigger");
expect(scrolled).toEqual([]);
process.exit(0);
