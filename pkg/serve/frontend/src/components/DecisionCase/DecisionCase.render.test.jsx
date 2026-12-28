import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { h, render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";
import { fakeStorage } from "../../testing/fake-storage.js";

// Real hooks in a real render, like Requests.render.test.jsx.
const realHooks = { ...(await import("../../../node_modules/preact/hooks/dist/hooks.module.js")) };
mock.module("preact/hooks", () => realHooks);
// The sanitizer needs a browser; this keeps the markdown readable as text.
mock.module("../../data/util/markdown.js", () => ({ renderMarkdown: (text) => `<p>${text.replace(/\*\*/g, "")}</p>` }));
const { DecisionCase } = await import("./DecisionCase.jsx?real-hooks");
const { setState, store } = await import("../../data/store.js");
const { keepWords, wordsOf } = await import("../../data/question-words.js");

const data = {
  id: "c1", askId: "c1", async: true, detailed: true, sessionId: "s1", session: "Flota", owner: null, project: "Norte", asker: { name: "Norte", owner: null }, stopped: true, onlyYou: false,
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

// No motion, and never room for the talk beside the question.
const noWindow = { localStorage: globalThis.localStorage, window: globalThis.window, requestAnimationFrame: globalThis.requestAnimationFrame };
beforeEach(() => {
  globalThis.window = { innerWidth: 390, addEventListener() {}, removeEventListener() {}, matchMedia: () => ({ matches: true }) };
  globalThis.requestAnimationFrame = (f) => setTimeout(f);
});

beforeEach(() => { restore = installMiniDom(); root = document.createElement("div"); sent = []; globalThis.localStorage = fakeStorage(new Map()); setState({ askOutbox: [], askRead: {} }); });
afterEach(() => { render(null, root); restore(); Object.assign(globalThis, noWindow); });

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

// The talk is a page over the question.
const talk = () => root.byClass("dc-talkpage")[0];
const askField = () => talk().byClass("dc-field")[0];
const answers = () => talk().byClass("dc-said").map((n) => n.innerHTML);
const openTalk = async () => { if (!talk()) await press(root.byClass("is-ask")[0]); };

test("the thread promises a reply only while one can come", async () => {
  const asked = { ...data, thread: [{ id: 1, role: "user", text: "¿Cuánto?" }] };
  draw({ data: { ...asked, threadWaiting: true } }); await flush();
  expect(root.byClass("dc-talked")[0].textContent).toContain("Norte is answering you");
  await openTalk();
  expect(root.textContent).toContain("Looking into it");
  draw({ data: asked }); await flush();
  expect(root.textContent).not.toContain("Looking into it");
  expect(root.textContent).toContain("Norte stopped without answering here");
});

const say = async (text) => {
  await openTalk();
  const field = askField();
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
  expect(answers()).toEqual(["<p>Dos horas.</p>"]);
});

test("a message survives closing the question before the server has it", async () => {
  draw({ onAsk: () => new Promise(() => {}) }); await flush();
  await say("¿Cuánto?");
  render(null, root);
  draw(); await flush();
  await openTalk();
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
  expect(askField().value).toBe("¿Y si no?");
});

test("a question too long to send says so and keeps its text", async () => {
  const asked = [];
  draw({ onAsk: (t) => { asked.push(t); return Promise.resolve(); } }); await flush();
  await openTalk();
  const field = askField();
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
  expect(root.byClass("dc-talked")[0].textContent).toContain("4 messages");
  await openTalk();
  expect(root.textContent).toContain("Choose an option, or write your own");
  expect(root.byClass("dc-send").length).toBe(0);
  expect(options().length).toBe(2);
});

test("the start of a long talk is read when it opens, and can be asked for again", async () => {
  const all = [1, 2, 3, 4].map((id) => ({ id, role: id % 2 ? "user" : "agent", text: `m${id}` }));
  let reads = 0;
  const onOutcome = () => { reads++; return reads === 1 ? Promise.reject(new Error("offline")) : Promise.resolve({ state: "open", item: { thread: all } }); };
  draw({ onOutcome, data: { ...data, thread: all.slice(2), threadOmitted: 2 } }); await flush();
  expect(root.byClass("dc-talked")[0].textContent).toContain("4 messages");
  expect(reads).toBe(0);
  await openTalk(); await until(() => root.byClass("dc-talk-more").length);
  await press(root.byClass("dc-talk-more")[0]); await until(() => root.byClass("dc-msg").length === 4);
  expect(root.byClass("dc-msg").map((n) => n.textContent + n.byClass("dc-said").map((x) => x.innerHTML).join(""))).toEqual(["m1", "<p>m2</p>", "m3", "<p>m4</p>"]);
  expect(root.byClass("dc-talk-more").length + root.byClass("dc-talk-hint").length).toBe(0);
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
  for (const part of ["dc-summary", "dc-otherwise", "dc-evidence", "dc-talked", "dc-talkpage", "dc-hint", "dc-session"]) expect(root.byClass(part).length).toBe(0);
  await press(options()[0]);
  await press(confirm());
  expect(sent).toEqual([["p1", ["Sí"]]]);
});

test("asking opens the talk in the same place, and coming back keeps both drafts and the choice", async () => {
  draw({ data: plain([ask("¿Publico hoy?", ["Sí", "No"])], { id: "p7", askId: "p7" }) }); await flush();
  await press(options()[1]);
  await openTalk();
  expect(root.byClass("sheet").length).toBe(0);
  expect(root.byClass("dc").length).toBe(1);
  const field = askField(); field.value = "¿Seguro?"; field.dispatch("input"); await flush();
  await press(talk().byClass("zi-back")[0]); await until(() => !talk());
  expect(talk()).toBeUndefined();
  expect(options()[1].getAttribute("aria-checked")).toBe("true");
  expect(root.byClass("is-ask")[0].textContent).toBe("Draft");
  // Not even closing the question loses it.
  render(null, root); draw({ data: plain([ask("¿Publico hoy?", ["Sí", "No"])], { id: "p7", askId: "p7" }) }); await flush();
  await openTalk();
  expect(askField().value).toBe("¿Seguro?");
});

test("an option touched from the talk is chosen in the question, never sent nor taken back", async () => {
  draw(); await flush();
  await openTalk();
  const chip = (i) => talk().byClass("dc-chip")[i];
  await press(chip(1)); await until(() => !talk());
  expect(options().map((o) => o.getAttribute("aria-checked"))).toEqual(["false", "true"]);
  expect(sent).toEqual([]);
  await openTalk();
  expect(chip(1).getAttribute("aria-pressed")).toBe("true");
  await press(chip(1)); await until(() => !talk());
  expect(options()[1].getAttribute("aria-checked")).toBe("true");
});

test("touching a ticked option from the talk does not untick it", async () => {
  draw({ data: plain([ask("¿Cuáles?", ["Uno", "Dos"], { multiple: true })], { id: "p8", askId: "p8" }) }); await flush();
  await press(tick()[0]);
  await openTalk();
  await press(talk().byClass("dc-chip")[0]); await until(() => !talk());
  expect(tick()[0].getAttribute("aria-checked")).toBe("true");
});

test("an answer is announced under the question until it is read, and says its first words plainly", async () => {
  const thread = [{ id: 1, role: "user", text: "¿Cuánto?" }, { id: 2, role: "agent", text: "**Dos horas.** Sin `cortes`." }];
  draw({ data: { ...data, thread } }); await flush();
  const line = () => root.byClass("dc-talked")[0].textContent;
  expect(line()).toContain("Norte answered you");
  expect(line()).toContain("Dos horas. Sin cortes.");
  await press(root.byClass("dc-talked")[0]);
  await until(() => line().includes("You talked about this"));
  expect(line()).toContain("2 messages");
  expect(line()).not.toContain("Dos horas");
});

test("a question that closed or changed under the talk takes no more, and leads back", async () => {
  draw(); await flush();
  await openTalk();
  draw({ data: { ...data, id: "c3", askId: "c3", replaces: ["c1"], questions: [{ ...data.questions[0], question: "¿Y ahora?" }] } }); await flush();
  expect(talk().byClass("dc-field").length + talk().byClass("dc-chip").length).toBe(0);
  await press(talk().byClass("dc-btn")[0]); await until(() => !talk());
  expect(root.byClass("dc-question")[0].textContent).toBe("¿Y ahora?");
  await openTalk();
  draw({ data: null, onOutcome: () => Promise.resolve({ state: "dismissed" }) }); await flush();
  expect(talk().textContent).toContain("This question is closed.");
  expect(talk().byClass("dc-field").length).toBe(0);
});

test("a question closed somewhere else while the user writes keeps the words in sight until they leave", async () => {
  draw({ data: plain([ask("¿Publico?", ["Sí", "No"])], { id: "p9", askId: "p9" }), onAsk: () => Promise.reject(new Error("offline")) }); await flush();
  const own = root.byClass("dc-field")[0]; own.value = "En enero"; own.dispatch("input"); await flush();
  await say("¿Cuánto?");
  const field = askField(); field.value = "¿Y si"; field.dispatch("input"); await flush();
  // An answer that came after opening it is part of what stays.
  draw({ data: plain([ask("¿Publico?", ["Sí", "No"])], { id: "p9", askId: "p9", thread: [{ id: 1, role: "user", text: "¿Hoy?" }, { id: 2, role: "agent", text: "Hoy." }] }) }); await flush();
  draw({ data: null, onOutcome: () => Promise.resolve({ state: "answered", by: "user", answers: ["Sí"] }) }); await until(() => root.textContent.includes("Already answered"));
  expect(talk().byClass("dc-kept")[0].textContent).toBe("¿Y si");
  expect(talk().byClass("is-you").map((n) => n.childNodes[0].textContent)).toEqual(["¿Hoy?", "¿Cuánto?"]);
  expect(answers()).toEqual(["<p>Hoy.</p>"]);
  expect(root.byClass("dc-field")[0].value).toBe("En enero");
  expect(wordsOf("p9").ask).toBe("¿Y si");
  render(null, root); await flush();
  expect([wordsOf("p9").ask, wordsOf("p9").own.length, store.get().askOutbox.length]).toEqual(["", 0, 0]);
});

test("what was being asked can still be read when the question closes with the user back on it", async () => {
  draw(); await flush();
  await openTalk();
  const field = askField(); field.value = "¿Y si"; field.dispatch("input"); await flush();
  await press(talk().byClass("zi-back")[0]); await until(() => !talk());
  draw({ data: null, onOutcome: () => Promise.resolve({ state: "answered", by: "user", answers: ["Sí"] }) }); await until(() => root.textContent.includes("Already answered"));
  expect(root.byClass("dc-talked").length).toBe(0); // nothing had been said
  await press(root.byClass("is-ask")[0]);
  expect(talk().byClass("dc-kept")[0].textContent).toBe("¿Y si");
  await press(talk().byClass("dc-btn")[0]); await until(() => !talk());
  expect(wordsOf("c1").ask).toBe("¿Y si");
  render(null, root); await flush();
  expect(wordsOf("c1").ask).toBe("");
});

test("a question replaced while it was closed opens with the words written for the earlier one", async () => {
  keepWords("c1", { own: ["En enero"], ask: "¿Cuánto?", session: "s1" });
  draw({ data: { ...data, id: "c9", askId: "c9", replaces: ["c1"] } }); await flush();
  expect(root.byClass("dc-field")[0].value).toBe("En enero");
  await openTalk();
  expect(askField().value).toBe("¿Cuánto?");
});

test("a new version shown under the user takes the words written for the one they were reading", async () => {
  draw(); await flush();
  const own = root.byClass("dc-field")[0]; own.value = "En enero"; own.dispatch("input"); await flush();
  draw({ data: { ...data, id: "c9", askId: "c9", replaces: ["c1"], questions: [{ ...data.questions[0], question: "¿Y ahora?" }] } }); await flush();
  await press(root.byClass("dc-foot")[0].byClass("is-primary")[0]);
  expect(root.byClass("dc-question")[0].textContent).toBe("¿Y ahora?");
  expect(root.byClass("dc-field")[0].value).toBe("En enero");
  expect([wordsOf("c9").own[0], wordsOf("c1").own.length]).toEqual(["En enero", 0]);
});

test("answering drops what was written about the question", async () => {
  draw(); await flush();
  await openTalk();
  const field = askField(); field.value = "¿Y si"; field.dispatch("input"); await flush();
  await press(talk().byClass("zi-back")[0]); await until(() => !talk());
  expect(wordsOf("c1").ask).toBe("¿Y si");
  await press(options()[0]); await press(confirm()); await flush(5);
  expect(wordsOf("c1").ask).toBe("");
});

test("an answer is read once it has been in sight a moment, however short", async () => {
  const saved = globalThis.IntersectionObserver;
  let see;
  globalThis.IntersectionObserver = class { constructor(f) { this.f = f; } observe(el) { if (el.className.includes("dc-said")) see = this.f; } disconnect() {} };
  const sight = (height, of) => see([{ isIntersecting: height > 0, intersectionRect: { height }, boundingClientRect: { height: of } }]);
  const unread = () => root.byClass("ask-dot").length > 0;
  try {
    draw({ data: { ...data, thread: [{ id: 1, role: "user", text: "¿Seguro?" }, { id: 2, role: "agent", text: "Sí." }] } }); await flush();
    await press(root.byClass("dc-talked")[0]); await until(() => see);
    sight(20, 400); await flush(1000);
    expect(unread()).toBe(true); // the tip of a long one
    sight(24, 24); await flush(300);
    sight(0, 24); await flush(800);
    expect(unread()).toBe(true); // passed by
    sight(24, 24); await flush(1000);
    expect(unread()).toBe(false);
  } finally { globalThis.IntersectionObserver = saved; }
});

test("opened from an answer, it opens on the talk", async () => {
  draw({ talkFirst: true, data: { ...data, thread: [{ id: 1, role: "user", text: "¿Cuánto?" }, { id: 2, role: "agent", text: "Dos horas." }] } }); await flush();
  expect(answers()).toEqual(["<p>Dos horas.</p>"]);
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
