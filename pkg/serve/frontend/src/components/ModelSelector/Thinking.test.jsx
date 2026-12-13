import { afterEach, beforeEach, expect, mock, spyOn, test } from "bun:test";

// Minimal hook runtime (no DOM), same approach as ModelSelector.pinning.test.jsx.
let cells = [];
let cursor = 0;
const realHooks = await import("preact/hooks");
mock.module("preact/hooks", () => ({
  ...realHooks,
  useState(initial) {
    const at = cursor++;
    cells[at] ||= { value: initial };
    return [
      cells[at].value,
      (v) => {
        cells[at].value = v;
      },
    ];
  },
  useRef(initial) {
    const at = cursor++;
    cells[at] ||= { value: { current: initial } };
    return cells[at].value;
  },
}));
const ticks = [];
const haptics = await import("../../data/haptics.js");
let tick;
beforeEach(() => {
  tick = spyOn(haptics, "tap").mockImplementation((k) => ticks.push(k));
});
afterEach(() => tick.mockRestore());

const { Thinking } = await import("./Thinking.jsx");

const OPTIONS = ["off", "low", "medium", "high"].map((v) => ({ label: v, value: v }));
const writes = [];
let value = "low";
const render = () => {
  cursor = 0;
  return Thinking({ options: OPTIONS, value, onChange: (v) => writes.push(v) });
};
const box = { x: 0, width: 400 };
const ev = (clientX, extra = {}) => ({
  button: 0,
  pointerId: 1,
  clientX,
  ...extra,
  currentTarget: { getBoundingClientRect: () => box, setPointerCapture() {} },
});
const find = (node, pred, out = []) => {
  if (!node || typeof node !== "object") return out;
  if (pred(node)) out.push(node);
  [node.props?.children ?? []].flat(Infinity).forEach((c) => find(c, pred, out));
  return out;
};
const radios = (tree) => find(tree, (n) => n.props?.role === "radio");

beforeEach(() => {
  cells = [];
  ticks.length = 0;
  writes.length = 0;
  value = "low";
});

test("a tap on another level ticks once and writes once, on release", () => {
  let p = render().props;
  p.onPointerDown(ev(350));
  expect(ticks).toEqual(["select"]);
  expect(writes).toEqual([]);
  p = render().props;
  expect(p.style["--step"]).toBe(3);
  p.onPointerUp(ev(350));
  expect(ticks).toEqual(["select"]);
  expect(writes).toEqual(["high"]);
});

test("dragging ticks once per level change, never while staying in a level", () => {
  let p = render().props;
  p.onPointerDown(ev(120)); // low: the current level, no tick
  expect(ticks).toEqual([]);
  for (const x of [130, 150, 190, 210, 260, 290, 310, 380, 390, 399]) p.onPointerMove(ev(x));
  // low -> medium (210) -> high (310): two changes.
  expect(ticks.length).toBe(2);
  p.onPointerMove(ev(210)); // back to medium
  expect(ticks.length).toBe(3);
  expect(writes).toEqual([]);
  p.onPointerUp(ev(210));
  expect(writes).toEqual(["medium"]);
});

test("releasing on the current level writes nothing", () => {
  const p = render().props;
  p.onPointerDown(ev(120));
  p.onPointerUp(ev(130));
  expect(writes).toEqual([]);
  expect(ticks).toEqual([]);
});

test("cancel discards the preview and writes nothing", () => {
  let p = render().props;
  p.onPointerDown(ev(350));
  p.onPointerMove(ev(10));
  p.onPointerCancel();
  p = render().props;
  expect(p.style["--step"]).toBe(1);
  p.onPointerUp(ev(10)); // stray release after cancel
  expect(writes).toEqual([]);
});

test("move without a press does nothing; non-primary button is ignored", () => {
  const p = render().props;
  p.onPointerMove(ev(350));
  p.onPointerDown(ev(350, { button: 2 }));
  expect(ticks).toEqual([]);
  expect(writes).toEqual([]);
});

test("a drag can be repeated: ticks do not leak between gestures", () => {
  let p = render().props;
  p.onPointerDown(ev(350));
  p.onPointerUp(ev(350));
  value = "high";
  p = render().props;
  p.onPointerDown(ev(350)); // already on high
  p.onPointerUp(ev(350));
  expect(ticks.length).toBe(1);
  expect(writes).toEqual(["high"]);
});

test("arrow keys move focus and commit, clamped at the ends", () => {
  const focused = [];
  const els = OPTIONS.map((_, i) => ({ focus: () => focused.push(i) }));
  const key = (k) => ({ key: k, preventDefault() {}, currentTarget: { querySelectorAll: () => els } });
  render().props.onKeyDown(key("ArrowRight"));
  expect(writes).toEqual(["medium"]);
  expect(focused).toEqual([2]);
  render().props.onKeyDown(key("Home"));
  render().props.onKeyDown(key("ArrowLeft")); // value still "low": prev is off
  expect(writes).toEqual(["medium", "off", "off"]);
  value = "high";
  render().props.onKeyDown(key("ArrowRight"));
  expect(writes.length).toBe(3);
  render().props.onKeyDown(key("a"));
  expect(writes.length).toBe(3);
  expect(ticks).toEqual(["select", "select", "select"]);
});

test("roving tabindex, aria and Enter/Space click on a radio", () => {
  const tree = render();
  const rs = radios(tree);
  expect(rs.map((r) => r.props.tabIndex)).toEqual([-1, 0, -1, -1]);
  expect(rs.map((r) => r.props["aria-checked"])).toEqual([false, true, false, false]);
  rs[3].props.onClick({ detail: 1 }); // pointer click: handled by pointer path
  expect(writes).toEqual([]);
  rs[3].props.onClick({ detail: 0 }); // keyboard activation
  expect(writes).toEqual(["high"]);
});

test("touches stop at the control so the sheet dismiss never starts", () => {
  const p = render().props;
  let stopped = 0;
  p.onTouchStart({ stopPropagation: () => stopped++ });
  p.onTouchMove({ stopPropagation: () => stopped++ });
  expect(stopped).toBe(2);
  expect(p.style.touchAction).toBe("none");
});
