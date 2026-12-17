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
        cells[at].value = typeof v === "function" ? v(cells[at].value) : v;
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

const { Thinking, useThinkingSelection } = await import("./Thinking.jsx");

const OPTIONS = ["off", "low", "medium", "high"].map((v) => ({ label: v, value: v }));
const writes = [];
let value = "low";
const render = (save = (v) => writes.push(v)) => {
  cursor = 0;
  const [position, select] = useThinkingSelection("xai/grok-4.7", value, save);
  return Thinking({ options: OPTIONS, value: position, onChange: select });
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

test("arrow keys move focus and commit, clamped at the ends", async () => {
  const focused = [];
  const els = OPTIONS.map((_, i) => ({ focus: () => focused.push(i) }));
  const key = (k) => ({ key: k, preventDefault() {}, currentTarget: { querySelectorAll: () => els } });
  render().props.onKeyDown(key("ArrowRight"));
  expect(writes).toEqual(["medium"]);
  expect(focused).toEqual([2]);
  render().props.onKeyDown(key("Home"));
  render().props.onKeyDown(key("ArrowLeft")); // Home already selected off.
  expect(writes).toEqual(["medium", "off"]);
  await Promise.resolve();
  value = "high";
  render().props.onKeyDown(key("ArrowRight"));
  expect(writes.length).toBe(2);
  render().props.onKeyDown(key("a"));
  expect(writes.length).toBe(2);
  expect(ticks).toEqual(["select", "select"]);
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

function press(x, save) {
  const p = render(save).props;
  p.onPointerDown(ev(x));
  p.onPointerUp(ev(x));
}

test("a second High tap during a slow PATCH neither ticks nor writes again", async () => {
  value = "medium";
  const patch = Promise.withResolvers();
  const save = (next) => {
    writes.push(next);
    return patch.promise;
  };
  press(350, save);
  expect(render(save).props.style["--step"]).toBe(3);
  expect(radios(render(save))[3].props["aria-checked"]).toBe(true);
  press(350, save);
  expect(writes).toEqual(["high"]);
  expect(ticks).toEqual(["select"]);
  value = "high";
  patch.resolve();
  await patch.promise;
  expect(render().props.style["--step"]).toBe(3);
  value = "medium"; // A later external update wins after confirmation.
  expect(render().props.style["--step"]).toBe(2);
});

test("a rejected PATCH restores the confirmed position and permits retry", async () => {
  value = "medium";
  press(350, () => Promise.reject(new Error("offline")));
  await Promise.resolve();
  expect(render().props.style["--step"]).toBe(2);
  press(350);
  expect(writes).toEqual(["high"]);
  expect(ticks).toEqual(["select", "select"]);
});

test("finishing an earlier PATCH does not clear a newer selection", async () => {
  const first = Promise.withResolvers();
  const second = Promise.withResolvers();
  press(250, () => first.promise);
  press(350, () => second.promise);
  value = "medium";
  first.resolve();
  await first.promise;
  expect(render().props.style["--step"]).toBe(3);
  second.resolve();
  await second.promise;
});

const marks = (tree) => find(tree, (n) => n.type === "i");
const ruler = (at) => {
  value = OPTIONS[at].value;
  return marks(render());
};

test("ruler spans first to last level centre with lit marks up to the selection", () => {
  const STEP = 12;
  const count = OPTIONS.length;
  expect(ruler(count - 1)).toHaveLength((count - 1) * STEP + 1);
  const max = ruler(count - 1);
  expect(max.every((m) => m.props.class.includes("lit"))).toBe(true);
  const min = ruler(0);
  expect(min.map((m, i) => m.props.class.includes("lit") ? i : -1).filter((i) => i >= 0)).toEqual([0]);
  expect(min.filter((m) => m.props.class.includes("major"))).toHaveLength(count);
  expect(min.every((m, i) => m.props.class.includes("major") === (i % STEP === 0))).toBe(true);
});
