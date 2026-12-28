import { afterEach, beforeEach, expect, test } from "bun:test";
import { __resetAskOutboxForTests, askOutbox, forgetAsks, sendAsk } from "./ask-outbox.js";
import { __resetWordsForTests, forgetWords, keepWords, moveWords, wordsOf } from "./question-words.js";
import { loadForYou } from "./for-you.js";
import { setState, store } from "./store.js";

const saved = { localStorage: globalThis.localStorage, fetch: globalThis.fetch };
let disk;
// reload is the app starting again with what the device kept.
const reload = () => { __resetWordsForTests(); __resetAskOutboxForTests(); setState({ askOutbox: undefined }); };
beforeEach(() => {
  disk = new Map();
  globalThis.localStorage = {
    get length() { return disk.size; }, key: (i) => [...disk.keys()][i] ?? null,
    getItem: (k) => disk.get(k) ?? null, setItem: (k, v) => disk.set(k, String(v)), removeItem: (k) => disk.delete(k),
  };
  reload();
});
afterEach(() => { Object.assign(globalThis, saved); reload(); setState({ askOutbox: [], forYou: { items: [], news: [], loaded: false } }); });

test("both drafts of a question are there after a reload, until they are sent", () => {
  keepWords("q1", { own: ["", "En enero"], session: "s1" });
  keepWords("q1", { ask: "¿Cuánto?" });
  keepWords("q2", { ask: "¿Y esto?" });
  reload();
  expect(wordsOf("q1")).toMatchObject({ own: ["", "En enero"], ask: "¿Cuánto?", session: "s1" });
  keepWords("q2", { ask: "" });
  forgetWords("q1");
  expect(disk.size).toBe(0);
});

test("a message that was not sent, or was cut short, reads back as failed with its own id", async () => {
  let id;
  await sendAsk({ askId: "q1", session: "s1" }, "¿Cuánto?", (_, client) => { id = client; return Promise.reject(new Error("offline")); });
  sendAsk({ askId: "q1", session: "s1" }, "¿Y si no?", () => new Promise(() => {}));
  await sendAsk({ askId: "q1", session: "s1" }, "Llegó", () => Promise.resolve());
  reload();
  expect(askOutbox(store.get()).map((e) => [e.text, e.state])).toEqual([["¿Cuánto?", "failed"], ["¿Y si no?", "failed"]]);
  expect(askOutbox(store.get())[0].id).toBe(id);
  forgetAsks(askOutbox(store.get()).map((e) => e.id));
  expect(disk.size).toBe(0);
});

test("the version that replaces a question takes its drafts and leaves its messages", () => {
  keepWords("q1", { ask: "¿Cuánto?", unsent: [{ id: "a", askId: "q1", text: "x", state: "failed" }] });
  moveWords("q1", "q2");
  expect([wordsOf("q2").ask, wordsOf("q2").unsent.length]).toEqual(["¿Cuánto?", 0]);
  expect([wordsOf("q1").ask, wordsOf("q1").unsent.length]).toEqual(["", 1]);
});

test("words of a question closed somewhere else go; one its owner has, or that cannot be told, keeps them", async () => {
  const asked = [];
  const answer = { closed: [200, { state: "answered" }], held: [200, { state: "open" }], deleted: [404, {}], unknown: [500, {}] };
  globalThis.fetch = async (url) => {
    if (String(url).endsWith("/api/for-you")) return new Response(JSON.stringify({ items: [{ kind: "question", async: true, id: "new", replaces: ["listed"], questions: [] }], news: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
    const id = String(url).split("/").pop();
    asked.push(id);
    return new Response(JSON.stringify(answer[id][1]), { status: answer[id][0], headers: { "Content-Type": "application/json" } });
  };
  for (const id of ["listed", ...Object.keys(answer)]) keepWords(id, { ask: "a medias", session: "s1" });
  await loadForYou(); await loadForYou();
  for (let i = 0; i < 100 && (wordsOf("closed").ask || wordsOf("deleted").ask); i++) await new Promise((r) => setTimeout(r, 5));
  expect(asked.sort()).toEqual(Object.keys(answer).sort()); // once each
  expect(["listed", "held", "unknown", "closed", "deleted"].map((id) => !!wordsOf(id).ask)).toEqual([true, true, true, false, false]);
});
