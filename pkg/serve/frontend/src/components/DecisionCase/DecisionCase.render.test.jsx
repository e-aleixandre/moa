import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";

// Real hooks in a real render, like Requests.render.test.jsx.
const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
const { DecisionCase } = await import("./DecisionCase.jsx?real-hooks");
const { setState } = await import("../../data/store.js");

const data = {
  id: "c1", askId: "c1", async: true, detailed: true, sessionId: "s1", session: "Flota", owner: null, project: "Norte", stopped: true, onlyYou: false,
  ifNoAnswer: "", facts: [], attachments: [], thread: [], call: null, replaces: [], threadWaiting: false,
  questions: [{ question: "¿Qué mapas?", summary: "", multiple: false, options: [{ label: "Migrar", consequence: "", recommended: true, why: "" }, { label: "Negociar", consequence: "", recommended: false, why: "" }] }],
};
const flush = (ms = 0) => new Promise((r) => setTimeout(r, ms));
// Effects run after paint, later the busier the machine.
const until = async (done) => { for (let i = 0; i < 300 && !done(); i++) await flush(10); };
let restore; let root; let sent;
const draw = (props = {}) => render(h(DecisionCase, {
  data, onAnswer: (t, id) => { sent.push([id, t]); return Promise.resolve(); }, onDismiss: () => Promise.resolve(), onAsk: () => Promise.resolve(), onDone() {}, ...props,
}), root);
const ask = (question, labels, extra = {}) => ({ question, summary: "", multiple: false, options: labels.map((label) => ({ label, consequence: "", recommended: false, why: "" })), ...extra });
const plain = (questions, extra = {}) => ({ ...data, id: "p1", askId: "p1", detailed: false, questions, ...extra });
const tick = () => root.byClass("dc-option").filter((n) => n.getAttribute("role") === "checkbox");
const press = async (node) => { node.dispatch("click"); await flush(); };
const options = () => root.byClass("dc-option").filter((n) => n.getAttribute("role") === "radio");
const confirm = () => root.byClass("is-confirm")[0];

beforeEach(() => { restore = installMiniDom(); root = document.createElement("div"); sent = []; setState({ askOutbox: [] }); });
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
  expect(sent).toEqual([["c1", ["Negociar"]]]);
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
  draw({ data: { ...data, id: "c2", askId: "c2", replaces: ["c1"], questions: [{ ...data.questions[0], options: [data.questions[0].options[0], { ...data.questions[0].options[1], consequence: "310 €/mes" }] }] } }); await flush();
  expect(confirm()).toBeUndefined();
  root.byClass("is-primary")[0].dispatch("click"); await flush();
  expect(root.textContent).toContain("Updated just now");
  expect(options()[0].getAttribute("aria-checked")).toBe("false");
  // The answer names the version that was read.
  options()[0].dispatch("click"); await flush();
  confirm().dispatch("click"); await flush();
  expect(sent).toEqual([["c2", ["Migrar"]]]);
});

test("the thread promises a reply only while one can come", async () => {
  const asked = { ...data, thread: [{ id: 1, role: "user", text: "¿Cuánto?" }] };
  draw({ data: { ...asked, threadWaiting: true } }); await flush();
  expect(root.textContent).toContain("Looking into it");
  draw({ data: asked }); await flush();
  expect(root.textContent).not.toContain("Looking into it");
  expect(root.textContent).toContain("Norte stopped without answering here");
});

const say = async (text) => {
  const field = root.byClass("dc-thread")[0].byClass("dc-field")[0];
  field.value = text; field.dispatch("input"); await flush();
  root.byClass("dc-send")[0].dispatch("click"); await flush(5);
};

const unsent = () => root.byClass("dc-unsent")[0].childNodes.filter((n) => n.nodeName === "BUTTON" || n.tagName === "BUTTON" || n.localName === "button");

test("a message is on screen from the tap to its reply, whenever the thread brings it", async () => {
  const posts = [];
  draw({ onAsk: (text, id, client) => { posts.push([text, client]); return Promise.resolve(); } }); await flush();
  await say("¿Cuánto?");
  const mine = root.byClass("is-you")[0];
  // Sent, but the thread has not brought it: the read that would was dropped.
  expect(mine.textContent).toBe("¿Cuánto?");
  expect(root.textContent).toContain("Looking into it");
  const line = root.byClass("is-waiting")[0];
  const [[, client_id]] = posts;
  const asked = { id: 7, role: "user", text: "¿Cuánto?", client_id };
  draw({ data: { ...data, thread: [asked], threadWaiting: true } }); await flush(5);
  expect(root.byClass("is-you").length).toBe(1);
  expect(root.byClass("is-you")[0] === mine).toBe(true);
  expect(root.byClass("is-waiting")[0] === line).toBe(true);
  // The reply takes the place of the line that waited for it.
  draw({ data: { ...data, thread: [asked, { id: 8, role: "agent", text: "Dos horas." }] } }); await flush(5);
  expect(root.byClass("is-agent").length).toBe(1);
  expect(root.byClass("is-agent")[0] === line).toBe(true);
  expect(line.textContent).toBe("Dos horas.");
});

test("a message survives closing the question before the server has it", async () => {
  draw({ onAsk: () => new Promise(() => {}) }); await flush();
  await say("¿Cuánto?");
  render(null, root);
  draw(); await flush();
  expect(root.byClass("is-you").map((n) => n.textContent)).toEqual(["¿Cuánto?"]);
});

test("a message that could not be sent stays, and is tried again as the same one or rewritten", async () => {
  const posts = [];
  let fail = true;
  draw({ onAsk: (text, id, client) => { posts.push(client); return fail ? Promise.reject(new Error("offline")) : Promise.resolve(); } }); await flush();
  await say("¿Cuánto?");
  expect(root.byClass("is-you")[0].textContent).toContain("Not sent.");
  expect(root.byClass("is-waiting").length).toBe(0);
  expect(root.textContent).not.toContain("stopped without answering");
  fail = false;
  await press(unsent()[0]); await flush(5);
  expect(posts[1]).toBe(posts[0]);
  expect(root.byClass("dc-unsent").length).toBe(0);
  fail = true;
  await say("¿Y si no?");
  await press(unsent()[1]);
  expect(root.byClass("is-you").length).toBe(1);
  expect(root.byClass("dc-thread")[0].byClass("dc-field")[0].value).toBe("¿Y si no?");
});

test("a question too long to send says so and keeps its text", async () => {
  const asked = [];
  draw({ onAsk: (t) => { asked.push(t); return Promise.resolve(); } }); await flush();
  const field = root.byClass("dc-thread")[0].byClass("dc-field")[0];
  const type = async (text) => { field.value = text; field.dispatch("input"); await flush(); root.byClass("dc-send")[0].dispatch("click"); await flush(5); };
  const long = "ñ".repeat(4097);
  await type(long);
  expect(asked).toEqual([]);
  expect(root.textContent).toContain("too long to send. Shorten it");
  expect(root.textContent).not.toContain("Try again");
  expect(field.value).toBe(long);
  await type("ñ".repeat(4096));
  expect(asked.length).toBe(1);
  expect(root.textContent).not.toContain("too long to send");
});

test("a full conversation takes no more questions and says what to do", async () => {
  draw({ data: { ...data, thread: [{ id: 1, role: "agent", text: "Hecho" }], threadFull: true, threadOmitted: 3 } }); await flush();
  expect(root.textContent).toContain("Choose an option, or write your own");
  expect(root.textContent).toContain("Earlier messages are in the conversation that asked");
  expect(root.byClass("dc-send").length).toBe(0);
  expect(options().length).toBe(2);
  // Ask still leads to the conversation: to the notice, with no field left.
  let shown = 0;
  root.byClass("dc-thread-full")[0].scrollIntoView = () => { shown++; };
  root.byClass("is-ask")[0].dispatch("click");
  expect(shown).toBe(1);
});

test("a closed question says how it ended, drops the amber and the choice, and only leads out", async () => {
  let how = null;
  draw({ data: null, initial: data, onOutcome: (id) => Promise.resolve({ id, state: "withdrawn", reason: "Mapbox bajó el precio." }), onDone: (x) => { how = x; } });
  await until(() => root.textContent.includes("withdrew"));
  expect(root.textContent.replace(/\u00a0/g, " ")).toContain("Norte withdrew this question: Mapbox bajó el precio.");
  expect(root.byClass("dc-stopped").length).toBe(0);
  root.byClass("is-primary")[0].dispatch("click");
  expect(how).toBe("gone");
});

test("a plain question is the question, its options and the foot: no empty section", async () => {
  draw({ data: plain([ask("¿Publico hoy?", ["Sí", "No"])]) }); await flush();
  for (const part of ["dc-summary", "dc-otherwise", "dc-evidence", "dc-ask-inline", "dc-hint", "dc-session"]) expect(root.byClass(part).length).toBe(0);
  await press(options()[0]);
  await press(confirm());
  expect(sent).toEqual([["p1", ["Sí"]]]);
});

test("asking about a plain question brings its thread in", async () => {
  draw({ data: plain([ask("¿Publico hoy?", ["Sí", "No"])]) }); await flush();
  await press(root.byClass("is-ask")[0]);
  expect(root.byClass("dc-thread").length).toBe(1);
});

test("without options there is only the field, and what is written is the answer", async () => {
  draw({ data: plain([ask("¿Qué teléfono?", [])], { id: "p2", askId: "p2" }) }); await flush();
  expect(root.byClass("dc-key").length).toBe(0);
  expect(confirm().textContent).toContain("Write your answer");
  const field = root.byClass("dc-field")[0];
  field.value = "612 000 000"; field.dispatch("input"); await flush();
  await press(confirm());
  expect(sent).toEqual([["p2", ["612 000 000"]]]);
});

test("the focus passing through the field keeps the choice; typing or a press on its row takes it", async () => {
  draw({ data: plain([ask("¿Publico hoy?", ["Sí", "No"])], { id: "p3", askId: "p3" }) }); await flush();
  const row = root.byClass("is-own")[0];
  const field = row.byClass("dc-field")[0];
  const on = () => [...options(), row].map((n) => n.className.includes("is-on"));
  await press(options()[0]);
  field.dispatch("focus"); await flush();
  expect(on()).toEqual([true, false, false]);
  expect(confirm().textContent).toContain("Confirm A");
  field.value = "Mañana"; field.dispatch("input"); await flush();
  expect(on()).toEqual([false, false, true]);
  // The words stay when an option takes their place, and a press brings them back.
  await press(options()[1]);
  field.dispatch("focus"); await flush();
  expect([on(), field.value]).toEqual([[false, true, false], "Mañana"]);
  await press(field);
  expect(on()).toEqual([false, false, true]);
  await press(confirm());
  expect(sent).toEqual([["p3", ["Mañana"]]]);
});

test("the field merely chosen asks for the words", async () => {
  draw({ data: plain([ask("¿Publico hoy?", ["Sí", "No"])], { id: "p4", askId: "p4" }) }); await flush();
  await press(options()[0]);
  await press(root.byClass("is-own")[0]);
  expect(options()[0].getAttribute("aria-checked")).toBe("false");
  expect(confirm().textContent).toContain("Write your answer");
});

test("where several options fit each tap ticks or unticks, and nothing is sent until confirmed", async () => {
  draw({ data: plain([ask("¿Qué días?", ["Jueves", "Viernes", "Sábado"], { multiple: true })]) }); await flush();
  expect(root.textContent).toContain("Choose one or more.");
  for (const i of [2, 0, 1, 1]) await press(tick()[i]);
  expect(tick().map((o) => o.getAttribute("aria-checked"))).toEqual(["true", "false", "true"]);
  expect(confirm().textContent).toContain("Confirm 2 choices");
  expect(sent).toEqual([]);
  await press(confirm());
  expect(sent).toEqual([["p1", ["Jueves; Sábado"]]]);
});

test("several questions are on one page and go in one send, only once each has its answer", async () => {
  draw({ data: plain([ask("¿Idioma?", ["ES", "EN"]), ask("¿Platos?", ["Arroz", "Tarta"], { multiple: true }), ask("¿Quién?", ["Marta"])]) }); await flush();
  expect(root.byClass("dc-part").length).toBe(3);
  expect(confirm().textContent).toContain("3 left");
  await press(options()[1]);
  await press(confirm());
  expect(sent).toEqual([]);
  await press(tick()[0]); await press(tick()[1]);
  expect(confirm().textContent).toContain("1 left");
  await press(options()[2]);
  expect(confirm().textContent).toContain("Send 3 answers");
  await press(confirm());
  expect(sent).toEqual([["p1", ["EN", "Arroz; Tarta", "Marta"]]]);
});

test("a question that blocks its session is skipped, not dismissed, and has no thread", async () => {
  let dismissed = 0;
  draw({ data: plain([ask("¿A?", ["x"]), ask("¿B?", ["y"])], { id: "s1/ask_1/", askId: "ask_1", async: false }), onDismiss: () => { dismissed++; return Promise.resolve(); } }); await flush();
  expect(root.byClass("is-ask").length).toBe(0);
  await press(options()[0]);
  const skip = root.byClass("is-quiet")[0];
  expect(skip.textContent).toBe("Skip");
  await press(skip);
  expect(dismissed).toBe(0);
  expect(sent).toEqual([["ask_1", ["x", "(skipped)"]]]);
});

test("a tap that began outside the foot presses nothing in it", async () => {
  draw({ data: plain([ask("¿Publico hoy?", ["Sí", "No"])]) }); await flush();
  const foot = root.byClass("dc-foot")[0];
  let stopped = 0;
  const tapOn = () => foot.dispatch("click", { detail: 1, stopPropagation() { stopped++; }, preventDefault() {} });
  tapOn();
  expect(stopped).toBe(1);
  foot.dispatch("pointerdown"); tapOn();
  expect(stopped).toBe(1);
});
