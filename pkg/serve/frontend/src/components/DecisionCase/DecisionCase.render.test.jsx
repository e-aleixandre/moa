import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";

// Real hooks in a real render, like Requests.render.test.jsx.
const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const { DecisionCase } = await import("./DecisionCase.jsx?real-hooks");

const data = {
  id: "c1", sessionId: "s1", session: "Flota", owner: null, project: "Norte", stopped: true, onlyYou: false,
  question: "¿Qué mapas?", summary: "", ifNoAnswer: "", facts: [], attachments: [], thread: [], call: null, replaces: [], threadWaiting: false,
  options: [{ label: "Migrar", consequence: "", recommended: true, why: "" }, { label: "Negociar", consequence: "", recommended: false, why: "" }],
};
const flush = (ms = 0) => new Promise((r) => setTimeout(r, ms));
let restore; let root; let sent;
const draw = (props = {}) => render(h(DecisionCase, {
  data, onAnswer: (t, id) => { sent.push([id, t]); return Promise.resolve(); }, onDismiss: () => Promise.resolve(), onAsk: () => Promise.resolve(), onDone() {}, ...props,
}), root);
const options = () => root.byClass("dc-option").filter((n) => n.getAttribute("role") === "radio");
const confirm = () => root.byClass("is-confirm")[0];

beforeEach(() => { restore = installMiniDom(); root = document.createElement("div"); sent = []; });
afterEach(() => { render(null, root); restore(); });

test("nothing is chosen for the user, not even the recommended option", async () => {
  draw(); await flush();
  expect(options().map((o) => o.getAttribute("aria-checked"))).toEqual(["false", "false"]);
  confirm().dispatch("click"); await flush();
  expect(sent).toEqual([]);
  expect(root.textContent).not.toContain("Skip");
});

test("Confirm names the choice and sends its label", async () => {
  draw(); await flush();
  options()[1].dispatch("click"); await flush();
  expect(confirm().textContent).toContain("Confirm B");
  confirm().dispatch("click"); await flush();
  expect(sent).toEqual([["c1", "Negociar"]]);
});

test("a failed send keeps the choice and offers to try again", async () => {
  draw({ onAnswer: () => Promise.reject(new Error("503")) }); await flush();
  options()[0].dispatch("click"); await flush();
  confirm().dispatch("click"); await flush(5);
  expect(confirm().textContent).toContain("Try again");
  expect(options()[0].getAttribute("aria-checked")).toBe("true");
});

test("a question that changes under the user cannot be answered until the new version is shown", async () => {
  draw(); await flush();
  options()[0].dispatch("click"); await flush();
  draw({ data: { ...data, id: "c2", replaces: ["c1"], options: [data.options[0], { ...data.options[1], consequence: "310 €/mes" }] } }); await flush();
  expect(confirm()).toBeUndefined();
  root.byClass("is-primary")[0].dispatch("click"); await flush();
  expect(root.textContent).toContain("Updated just now");
  expect(options()[0].getAttribute("aria-checked")).toBe("false");
  // The answer names the version that was read.
  options()[0].dispatch("click"); await flush();
  confirm().dispatch("click"); await flush();
  expect(sent).toEqual([["c2", "Migrar"]]);
});

test("the thread promises a reply only while one can come", async () => {
  const asked = { ...data, thread: [{ id: 1, role: "user", text: "¿Cuánto?" }] };
  draw({ data: { ...asked, threadWaiting: true } }); await flush();
  expect(root.textContent).toContain("Looking into it");
  draw({ data: asked }); await flush();
  expect(root.textContent).not.toContain("Looking into it");
  expect(root.textContent).toContain("Norte stopped without answering here");
});

test("a full conversation takes no more questions and says what to do", async () => {
  draw({ data: { ...data, thread: [{ id: 1, role: "agent", text: "Hecho" }], threadFull: true, threadOmitted: 3 } }); await flush();
  expect(root.textContent).toContain("Choose an option, or write your own");
  expect(root.textContent).toContain("Earlier messages are in the conversation that asked");
  expect(root.byClass("dc-send").length).toBe(0);
  expect(options().length).toBe(2);
});

test("a closed question says how it ended, drops the amber and the choice, and only leads out", async () => {
  let how = null;
  draw({ data: null, initial: data, onOutcome: (id) => Promise.resolve({ id, state: "withdrawn", reason: "Mapbox bajó el precio." }), onDone: (x) => { how = x; } }); await flush(150);
  expect(root.textContent.replace(/\u00a0/g, " ")).toContain("Norte withdrew this question: Mapbox bajó el precio.");
  expect(root.byClass("dc-stopped").length).toBe(0);
  root.byClass("is-primary")[0].dispatch("click");
  expect(how).toBe("gone");
});
