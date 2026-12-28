// Run by useKeyboardBox.test.js in its own process: other suites mock hooks.
import { h, render } from "preact";
import { useRef } from "preact/hooks";
import { installMiniDom } from "../testing/mini-dom.js";
import { useKeyboardBox } from "./useKeyboardBox.js";

installMiniDom();
const listeners = {};
let el;
const states = [];
// Reading the viewport lays the page out: what the box is then is what shows.
const seen = () => { if (el) states.push([el.hasAttribute("data-keyboard"), !!el.size]); };
let height = 844;
globalThis.window = { innerHeight: 844, addEventListener() {}, removeEventListener() {} };
globalThis.visualViewport = {
  scale: 1,
  get height() { seen(); return height; },
  get offsetTop() { seen(); return 0; },
  addEventListener(type, f) { listeners[type] = f; }, removeEventListener() {},
};
function Box() { const ref = useRef(null); useKeyboardBox(ref); return h("div", { ref, class: "box" }); }
const root = document.createElement("div");
render(h(Box), root);
await new Promise((r) => setTimeout(r, 200));
el = root.byClass("box")[0];
el.style.setProperty = (name) => { if (name === "--kb-height") el.size = true; };
height = 500;
listeners.resize();
seen();
if (!states.at(-1)[0]) throw new Error("the box was not marked");
if (states.some(([marked, sized]) => marked && !sized)) throw new Error("the box was marked before it had its size");
process.exit(0);
