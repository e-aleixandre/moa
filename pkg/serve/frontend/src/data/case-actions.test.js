import { afterEach, expect, test } from "bun:test";
import { openAskedQuestion } from "./case-actions.js";
import { openQuestionOf } from "./for-you.js";
import { setState, store } from "./store.js";

const realFetch = globalThis.fetch;
afterEach(() => { globalThis.fetch = realFetch; setState({ openQuestion: null, forYou: { items: [], news: [], loaded: true } }); });
const serve = (status, body) => { const asked = []; globalThis.fetch = async (url) => { asked.push(String(url)); return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }); }; return asked; };

test("the line of a talk opens the question For you has, or the one it became, without asking the server", async () => {
  const asked = serve(500, {});
  setState({ forYou: { items: [{ kind: "question", async: true, id: "q2", replaces: ["q1"], session_id: "s" }], news: [], loaded: true } });
  await openAskedQuestion("s", "q1", { talk: true });
  expect(openQuestionOf(store.get())).toEqual({ key: "q1", from: "s", talk: true });
  expect(asked).toEqual([]);
});

test("a closed question opens as the server keeps it", async () => {
  const item = { kind: "question", async: true, id: "q1", session_id: "s", questions: [{ question: "?" }] };
  const asked = serve(200, { id: "q1", state: "answered", item });
  await openAskedQuestion("s", "q1", { talk: true });
  expect(asked.length).toBe(1);
  expect(openQuestionOf(store.get()).item).toEqual(item);
});

test("one the server has no more opens nothing", async () => {
  serve(404, {});
  await expect(openAskedQuestion("s", "q1")).rejects.toMatchObject({ status: 404 });
  expect(openQuestionOf(store.get())).toBe(null);
});
