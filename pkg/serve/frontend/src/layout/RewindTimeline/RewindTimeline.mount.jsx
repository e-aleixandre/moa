import { expect } from "bun:test";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";
import { normalizeBranchPoints } from "../../data/rewind-model.js";
import { Timeline } from "./RewindTimeline.jsx";

const history = [
  { entry_id: "a", label: "Café", branch_count: 1, is_current_path: true },
  {
    entry_id: "b",
    parent_id: "a",
    label: "Choose",
    role: "assistant",
    branch_count: 2,
    is_current_path: true,
  },
  { entry_id: "c", parent_id: "b", label: "Earlier idea" },
  { entry_id: "d", parent_id: "c", label: "Injected", source: "owner" },
  { entry_id: "e", parent_id: "d", label: "My old tip" },
  { entry_id: "f", parent_id: "b", label: "/review", source: "skill", is_current_path: true },
  { entry_id: "g", parent_id: "f", label: "Cafe results", role: "assistant", is_current_path: true },
].map((p, i) => ({ ...p, timestamp: 1700000000 + Math.floor(i / 2) }));

installMiniDom();
const root = document.createElement("div");
const calls = [];
const create = document.createElementNS;
document.createElementNS = (...args) => {
  const node = create(...args);
  node.focus = () => {
    document.activeElement = node;
  };
  return node;
};

function mount(raw = history, disabled = false) {
  act(() =>
    render(
      h(Timeline, {
        points: normalizeBranchPoints(raw),
        disabled,
        choose: (id, edit) => calls.push({ id, edit }),
      }),
      root,
    ),
  );
  root.byClass("rw-results")[0].querySelector = () => null;
}
const rows = () => root.byClass("rw-blurb").map((n) => n.textContent);
const click = (node) => act(() => node.dispatch("click"));
const filter = (i) => click(root.byClass("rw-tabs")[0].childNodes[i]);
function search(text) {
  const field = root.byClass("field-input")[0];
  field.value = text;
  act(() => field.dispatch("input"));
}

if (process.argv[2] === "order") {
  mount();
  expect(rows()).toEqual(history.map((p) => p.label).reverse());
  expect(root.byClass("rw-current")).toHaveLength(1);
  expect(root.byClass("rw-target")[0].getAttribute("disabled")).not.toBeNull();
  click(root.byClass("rw-order")[0]);
  expect(rows()).toEqual(history.map((p) => p.label));
  expect(root.byClass("rw-point").at(-1).textContent).toContain("Current");
}

if (process.argv[2] === "search") {
  mount();
  search(" CAFE ");
  expect(rows()).toEqual(["Cafe results", "Café"]);
  expect(root.all((n) => n.localName === "mark").map((n) => n.textContent)).toEqual(["Cafe", "Café"]);
  filter(1);
  expect(rows()).toEqual(["Café"]);
  expect(root.byClass("rw-current")).toHaveLength(0);
  search("");
  expect(rows()).toEqual(["/review", "My old tip", "Earlier idea", "Café"]);
  filter(0);
  expect(rows()).toHaveLength(history.length);
  search("no such message");
  expect(root.textContent).toContain("No matching messages");
}

if (process.argv[2] === "fork") {
  mount();
  expect(root.textContent).not.toContain("1 branch");
  expect(root.byClass("rw-branch")).toHaveLength(1);
  filter(2);
  expect(rows()).toEqual(["Choose"]);
  const selector = root.byClass("rw-branch")[0];
  expect(selector.textContent).toBe("2 branches");
  click(selector);
  const paths = root.byClass("rw-path");
  expect(paths).toHaveLength(2);
  expect(paths[0].textContent).toContain("/review");
  expect(paths[0].getAttribute("disabled")).not.toBeNull();
  expect(paths[1].textContent).toContain("Earlier idea");
  click(paths[1]);
  expect(calls).toEqual([{ id: "e", edit: false }]);
  click(selector);
  expect(root.byClass("rw-path")).toHaveLength(0);
}

if (process.argv[2] === "legacy") {
  mount(history.map(({ parent_id, ...point }) => point));
  expect(root.byClass("rw-branch")).toHaveLength(0);
  filter(2);
  expect(rows()).toHaveLength(0);
}

if (process.argv[2] === "jump") {
  mount();
  const targets = root.byClass("rw-target");
  for (const index of [6, 5, 3]) click(targets[index]);
  expect(calls).toEqual([
    { id: "a", edit: true },
    { id: "b", edit: false },
    { id: "d", edit: false },
  ]);
}

if (process.argv[2] === "steer") {
  mount([{ ...history[0], mid_turn: true }]);
  const target = root.byClass("rw-target")[0];
  expect(target.getAttribute("disabled")).toBeNull();
  click(target);
  expect(calls).toHaveLength(0);
  const warning = root.byClass("rw-warning")[0];
  expect(warning.textContent).toContain("Work in progress");
  click(warning.all((n) => n.localName === "button")[0]);
  expect(calls).toEqual([{ id: "a", edit: true }]);
}

if (process.argv[2] === "long") {
  mount(
    Array.from({ length: 6834 }, (_, i) => ({
      entry_id: `p${i}`,
      parent_id: `p${i - 1}`,
      label: `Point ${i}`,
    })),
  );
  expect(rows()).toHaveLength(60);

  click(root.byClass("rw-pages")[0].childNodes.at(-1));
  expect(rows()).toHaveLength(60);
  expect(rows()[0]).toBe("Point 6773");
  search("Point 0");
  expect(rows()).toEqual(["Point 0"]);
}

if (process.argv[2] === "roots") {
  mount([
    { entry_id: "old", label: "Original", mid_turn: false, branch_count: 0 },
    { entry_id: "new", label: "Revised", mid_turn: false, branch_count: 0, is_current_path: true },
  ]);
  expect(rows()).toEqual(["Revised", "Original"]);
  expect(root.byClass("rw-branch")).toHaveLength(1);
  expect(root.byClass("rw-tabs")[0].textContent).toContain("Forked1");
  click(root.byClass("rw-branch")[0]);
  click(root.byClass("rw-path")[1]);
  expect(calls).toEqual([{ id: "old", edit: false }]);
  filter(2);
  expect(root.textContent).not.toContain("No matching messages");
  click(root.byClass("rw-branch")[0]);
  const paths = root.byClass("rw-path");
  expect(paths).toHaveLength(2);
  expect(paths[0].textContent).toContain("Revised");
  expect(paths[0].getAttribute("disabled")).not.toBeNull();
  expect(paths[1].textContent).toContain("Original");
  click(paths[1]);
  expect(calls[1]).toEqual({ id: "old", edit: false });
  filter(1);
  expect(root.byClass("rw-branch")).toHaveLength(0);
  click(root.byClass("rw-target")[1]);
  expect(calls[2]).toEqual({ id: "old", edit: true });
}

if (process.argv[2] === "remote") {
  mount([{ entry_id: "r", role: "user", source: "remote_mcp", label: "Review" }]);
  expect(root.byClass("rw-point-info")[0].textContent).toContain("Remote MCP");
  expect(root.textContent).not.toContain("Owner");
  const target = root.byClass("rw-target")[0];
  expect(target.getAttribute("aria-label")).toContain("Remote MCP");
  click(target);
  expect(calls).toEqual([{ id: "r", edit: false }]);
  filter(1);
  expect(rows()).toHaveLength(0);
}
