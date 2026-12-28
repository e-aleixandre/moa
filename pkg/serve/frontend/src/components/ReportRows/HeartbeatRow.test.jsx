// The heartbeat row, rendered for real: plain words closed, the text the owner
// received one step further, and that text at once when it is not understood.
import { test, expect, mock, afterEach, beforeEach } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";

const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const { projectStream } = await import("../../data/stream-model.js");
const { store, setState } = await import("../../data/store.js");
const { HeartbeatRow } = await import("./HeartbeatRow.jsx?real-hooks");

const ID = "eb36fa58e00cc1593e991954";
const TEXT = (facts) => `Heartbeat. Nobody is talking to you; these are new since the last beat:\n\n${facts.map((f) => `- ${f}\n`).join("")}\nCheck the state of the project (sessions list, work/), deal with what you can.`;
const WAITS = `${ID} — Lista has been waiting 34m: open question with the user (ask_id a1): ¿Cuatro mesas?`;

let root, uninstall, sessions, opened;
beforeEach(() => { uninstall = installMiniDom(); sessions = store.get().sessions; opened = []; });
afterEach(() => { render(null, root); setState({ sessions }); uninstall(); });

// The code block draws its text as markup, which this DOM does not read.
const original = () => root.all((n) => n.innerHTML).map((n) => n.innerHTML.replace(/<[^>]*>/g, "")).join("\n");
const settle = () => new Promise((r) => setTimeout(r, 30));
// From the message as it is stored to the row, through the stream's own model.
async function show(text, facts) {
  const block = projectStream({ messages: [{ role: "user", msg_id: "m1", content: [{ type: "text", text }], custom: { source: "heartbeat", facts } }] })
    .flatMap((b) => [b, ...(b.blocks || [])]).find((b) => b.source === "heartbeat");
  root = document.createElement("div");
  render(h(HeartbeatRow, { facts: block.facts, count: block.count, body: block.body, onOpenSession: (id) => opened.push(id) }), root);
  await settle();
}
const press = async (name) => {
  root.all((n) => n.localName === "button" && n.textContent.includes(name))[0].dispatch("click");
  await settle();
};

test("closed it says what waited; open, the session is a door and the original one tap away", async () => {
  setState({ sessions: { [ID]: { id: ID, title: "Lista de espera" } } });
  await show(TEXT([WAITS]), 1);
  expect(root.textContent).toContain("Lista de esperaHad waited 34 min for an answer · ¿Cuatro mesas?");
  expect(root.textContent).not.toMatch(/heartbeat|ask_id|Check the state/i);
  await press("Lista de espera");
  expect(original()).toBe("");
  await press("Original text");
  expect(original()).toContain("ask_id a1");
  root.byClass("rpt-fact")[0].dispatch("click");
  expect(opened).toEqual([ID]);
});

for (const [name, text, facts] of [
  ["an unknown text", "Heartbeat, but written some other way.", 1],
  ["a question quoting the format", TEXT([`${WAITS}\n- work/clientes.md has not moved in 90 days`]), 1],
]) {
  test(`${name} claims nothing and opens on the original`, async () => {
    await show(text, facts);
    expect(root.textContent).toContain("Something left waiting");
    expect(root.textContent).not.toMatch(/No progress|Had waited/);
    await press("Something left waiting");
    expect(original()).toContain(text.split("\n").at(-1));
    expect(root.textContent).not.toContain("Original text");
  });
}
