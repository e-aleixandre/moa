import { afterEach, expect, test } from "bun:test";
import { latestAnswer, openLinkedAnswer, retireAnswerNotices } from "./answer-notice.js";
import { installNativeNavigation, installOpenSessionNavigation } from "./push-navigation.js";
import { openQuestionOf } from "./for-you.js";
import { setState, store } from "./store.js";

const realFetch = globalThis.fetch;
const settle = async (done) => { for (let i = 0; i < 100 && !done(); i++) await new Promise((r) => setTimeout(r, 5)); };
const thread = (n, at) => [{ id: n, role: "user", text: "?", at }, { id: n + 1, role: "agent", text: "!", at }];
const question = (id, n, extra = {}) => ({ kind: "question", async: true, id, session_id: "s1", since: "2026-12-28T09:00:00Z", questions: [{ question: id }], thread: n ? thread(n, "2026-12-28T10:00:00Z") : [], ...extra });
const serve = (items) => { globalThis.fetch = async () => new Response(JSON.stringify({ items, news: [] }), { status: 200, headers: { "Content-Type": "application/json" } }); };
const reset = () => setState({ openQuestion: null, askRead: {}, sessionsLoaded: true, forYou: { items: [], news: [], loaded: true } });
afterEach(() => { globalThis.fetch = realFetch; reset(); });

test("the notification of an answer opens its question on what was said", async () => {
  reset(); serve([question("q1", 1)]);
  let listen;
  const acks = [];
  const stop = installOpenSessionNavigation({ serviceWorker: { addEventListener: (_, f) => { listen = f; }, removeEventListener() {} }, selectSession: () => true });
  listen({ data: { type: "open-answer", sessionId: "s1", questionId: "q1", requestId: "tap" }, ports: [{ postMessage: (m) => acks.push(m) }] });
  await settle(() => openQuestionOf(store.get()));
  expect(openQuestionOf(store.get())).toEqual({ key: "q1", from: "s1", talk: true });
  expect(acks).toEqual([{ type: "open-answer-ack", requestId: "tap" }]);
  stop();
});

test("in the installed app, which only knows the session, an unread answer that came last is opened", () => {
  expect(latestAnswer([question("q1", 1), question("q2", 5)], "s1", {}).id).toBe("q2");
  expect(latestAnswer([question("q1", 1)], "s1", { q1: 2 })).toBe(null);
  expect(latestAnswer([question("q1", 1)], "other", {})).toBe(null);
  // Something else may be what the notification said.
  expect(latestAnswer([question("q1", 1), question("q2", 0, { since: "2026-12-28T11:00:00Z" })], "s1", {})).toBe(null);
  expect(latestAnswer([question("q1", 1), { kind: "permission", id: "p", session_id: "s1", blocking: true, since: "2026-12-28T09:30:00Z" }], "s1", {})).toBe(null);
});

test("a tap in the installed app opens the answer over its conversation", async () => {
  reset(); serve([question("q1", 1)]);
  setState({ sessions: { s1: { id: "s1", title: "Web", state: "idle" } } });
  const target = {};
  const stop = installNativeNavigation(target);
  expect(await target.MoaNavigation.openSession("s1")).toBe(true);
  await settle(() => openQuestionOf(store.get()));
  expect(openQuestionOf(store.get())).toEqual({ key: "q1", from: "s1", talk: true });
  stop();
});

test("a link that starts the app opens the answer: named on the web, the last one in the installed app", async () => {
  const opened = async (search, shell) => {
    reset(); serve([question("q1", 1), question("q2", 5)]);
    const params = new URLSearchParams(search);
    await openLinkedAnswer(params, "s1", shell);
    expect(params.has("question")).toBe(false);
    return openQuestionOf(store.get())?.key;
  };
  expect(await opened("question=q1", "browser")).toBe("q1");
  expect(await opened("", "native")).toBe("q2");
  expect(await opened("", "browser")).toBeUndefined();
});

test("the container is told the conversation opened, whatever follows", async () => {
  reset(); serve([question("q1", 1)]);
  setState({ sessionsLoaded: false });
  const target = {};
  const stop = installNativeNavigation(target);
  expect(await target.MoaNavigation.openSession("../bad")).toBe(false);
  expect(openQuestionOf(store.get())).toBe(null);
  stop();
});

test("a notification is retired once its answer is read or its question closed, and no other is", async () => {
  const closed = [];
  const notice = (kind, request_id) => ({ data: { kind, request_id }, close: () => closed.push(request_id) });
  const registration = { getNotifications: async () => [notice("ask_reply", "unread"), notice("ask_reply", "old"), notice("ask_reply", "read"), notice("ask_reply", "closed"), notice("ask", "ask")] };
  const items = [question("unread", 1), question("new", 3, { replaces: ["old"] }), question("read", 5)];
  await retireAnswerNotices({ forYou: { items, news: [], loaded: false }, askRead: {} }, registration);
  expect(closed).toEqual([]);
  await retireAnswerNotices({ forYou: { items, news: [], loaded: true }, askRead: { read: 6 } }, registration);
  expect(closed).toEqual(["read", "closed"]);
});
