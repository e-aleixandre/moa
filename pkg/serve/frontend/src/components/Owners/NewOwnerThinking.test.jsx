// NewOwner keeps the thinking choice as a selector POSITION (what
// POST /api/owners takes) but the ModelSelector wants the model's effective
// effort. Astra labels its five positions low..max, so mixing the two shifted
// the slider one step and could create the owner one level too high.
import { expect, mock, test } from "bun:test";

const cells = [];
let index = 0;
const effects = [];
function slot(initial) {
  const i = index++;
  if (!(i in cells)) cells[i] = initial();
  return i;
}
mock.module("preact/hooks", () => ({
  useState(initial) {
    const i = slot(() => (typeof initial === "function" ? initial() : initial));
    return [cells[i], (next) => { cells[i] = typeof next === "function" ? next(cells[i]) : next; }];
  },
  useRef(initial) { return cells[slot(() => ({ current: initial }))]; },
  useEffect() { slot(() => ({})); },
  useLayoutEffect() {}, useCallback(fn) { return fn; }, useMemo(fn) { return fn(); }, useDebugValue() {},
  useContext(c) { return c?._defaultValue; }, useReducer(r, initial) { return [initial, () => {}]; },
  useErrorBoundary() { return [undefined, () => {}]; }, useId() { return "id"; }, useImperativeHandle() {},
}));
mock.module("preact/compat", () => ({ createPortal: (child) => child }));

const { NewOwner } = await import("./Owners.jsx");
const { setState } = await import("../../data/store.js");
const { deriveModelSpecs } = await import("../../data/selectors.js");

const raw = (provider, id, name, extra = {}) => ({ provider, id, name, ...extra });
const entries = deriveModelSpecs([
  raw("anthropic", "claude-opus-5-5", "Claude Opus 5.5"),
  raw("openai", "gpt-6.3-astra", "GPT-6.3 Astra", { reasoning_efforts: ["low", "medium", "high", "xhigh", "max"] }),
  raw("anthropic", "claude-sonnet-5-5", "Claude Sonnet 5.5"),
]);
setState({ modelCatalog: { status: "ready", entries } });

function find(tree, pred, out = []) {
  if (Array.isArray(tree)) tree.forEach((n) => find(n, pred, out));
  else if (tree && typeof tree === "object") { if (pred(tree)) out.push(tree); find(tree.props?.children, pred, out); }
  return out;
}
const textOf = (n) => [n].flat(Infinity).map((c) => (typeof c === "string" ? c : c?.props ? textOf(c.props.children) : "")).join("");

function mount(created) {
  cells.length = 0;
  const props = { defaultDir: "/p", onCreate: (p) => created.push(p), phone: false };
  const draw = () => { index = 0; return NewOwner(props); };
  // The desktop popover is a render prop; open it by pressing the row.
  const selector = (tree) => {
    if (!find(tree, (n) => n.type?.name === "PickerPopover").length) {
      find(tree, (n) => n.props?.class === "ow-modelrow")[0].props.onClick();
      tree = draw();
    }
    const popover = find(tree, (n) => n.type?.name === "PickerPopover")[0];
    return popover.props.children({ view: null, setView() {}, onClose() {} });
  };
  const row = (tree) => textOf(find(tree, (n) => n.props?.class === "ow-modelrow-sub ow-data")[0]);
  return { draw, selector, row };
}

async function create(tree) {
  const cta = find(tree, (n) => n.props?.className === "ow-cta")[0];
  await cta.props.onClick();
}

const astra = entries[1].id;
const opus = entries[0].id;
const pick = (m, spec) => { m.selector(m.draw()).props.onSelect(spec); };
const choose = (m, position) => { m.selector(m.draw()).props.onThinkingChange(position); };

// Astra efforts by position: off→low, low→medium, medium→high, high→xhigh, xhigh→max
const cases = [["off", "low", "Low"], ["low", "medium", "Medium"], ["medium", "high", "High"], ["high", "xhigh", "Extra"], ["xhigh", "max", "Max"]];

for (const [position, effort, label] of cases) {
  test(`Astra ${label}: selector, row and payload agree on position ${position} (effort ${effort})`, async () => {
    const created = [];
    const m = mount(created);
    m.draw();
    pick(m, astra);
    choose(m, position);
    const tree = m.draw();
    expect(m.selector(tree).props.thinking).toBe(effort);
    expect(m.row(tree)).toContain(`thinking ${label}`);
    await create(tree);
    expect(created.at(-1).thinking).toBe(position);
  });
}

test("changing model keeps selector, row and payload in range", async () => {
  const created = [];
  const m = mount(created);
  m.draw();
  pick(m, opus);
  choose(m, "xhigh");
  expect(m.row(m.draw())).toContain("thinking Extra");
  pick(m, astra);
  let tree = m.draw();
  expect(m.selector(tree).props.thinking).toBe("max");
  expect(m.row(tree)).toContain("thinking Max");
  choose(m, "medium");
  pick(m, opus);
  tree = m.draw();
  expect(m.selector(tree).props.thinking).toBe("medium");
  expect(m.row(tree)).toContain("thinking Medium");
  await create(tree);
  expect(created.at(-1).thinking).toBe("medium");
});

test("a position the new model lacks is clamped everywhere, never sent out of range", async () => {
  const created = [];
  const m = mount(created);
  m.draw();
  pick(m, astra);
  choose(m, "off");
  pick(m, opus); // Opus 5.5 has no off
  const tree = m.draw();
  expect(m.selector(tree).props.thinking).toBe("high");
  expect(m.row(tree)).toContain("thinking High");
  await create(tree);
  expect(created.at(-1).thinking).toBe("high");
});
