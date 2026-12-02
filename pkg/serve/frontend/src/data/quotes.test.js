import { beforeEach, expect, test } from "bun:test";
import { store, setState } from "./store.js";
import { QUOTES_PREFIX } from "./composer-draft.js";
import {
  MAX_QUOTES, SELECTION_MAX, WHOLE_MAX, addQuote, clearQuotes, hydrateQuotes, parseQuotes,
  quoteBlock, quoteSummary, removeQuote, removeQuotes, rehydrateQuotes, serializeQuotes, waypointPreview,
} from "./quotes.js";

const mem = () => {
  const m = new Map();
  return { getItem: (k) => m.get(k) ?? null, setItem: (k, v) => m.set(k, String(v)), removeItem: (k) => m.delete(k), m };
};
let storage;
beforeEach(() => {
  storage = mem();
  globalThis.localStorage = storage;
  setState({ quoteDrafts: {} });
});

const q = (over = {}) => ({ kind: "message", author: "moa", time: "10:14", msgId: "m1", text: "hello", ...over });

test("a quote and its comment survive the round trip", () => {
  const text = serializeQuotes([q(), q({ kind: "selection", author: "You", msgId: "m2", text: "a\n\nb > c" })], "my comment\nline 2");
  const parsed = parseQuotes(text);
  expect(parsed.comment).toBe("my comment\nline 2");
  expect(parsed.quotes.map(({ kind, author, time, msgId, text }) => ({ kind, author, time, msgId, text }))).toEqual([
    { kind: "message", author: "moa", time: "10:14", msgId: "m1", text: "hello" },
    { kind: "selection", author: "You", time: "10:14", msgId: "m2", text: "a\n\nb > c" },
  ]);
});

test("the agent gets literal blocks first, then the comment", () => {
  expect(serializeQuotes([q({ kind: "selection" })], "ok")).toBe(
    '<quote from="moa" at="10:14" id="m1" scope="selection">\nhello\n</quote>\n\nok',
  );
  expect(serializeQuotes([q()], "  ")).toBe('<quote from="moa" at="10:14" id="m1" scope="message">\nhello\n</quote>');
  expect(serializeQuotes([], "just text")).toBe("just text");
});

test("a closing tag inside the text is escaped and comes back intact", () => {
  for (const body of ["x </quote> y", "x <\\/quote> y", "<\\\\/quote></quote>", "</quote>\n\nnot a comment"]) {
    const block = quoteBlock(q({ text: body }));
    // The only closing tag is the real one, at the end.
    expect(block.indexOf("</quote>")).toBe(block.length - "</quote>".length);
    const parsed = parseQuotes(`${block}\n\ncomment`);
    expect(parsed.quotes).toHaveLength(1);
    expect(parsed.quotes[0].text).toBe(body);
    expect(parsed.comment).toBe("comment");
  }
});

test("quote attributes with quotes and ampersands round trip", () => {
  const parsed = parseQuotes(serializeQuotes([q({ author: 'A "B" & C' })], "x"));
  expect(parsed.quotes[0].author).toBe('A "B" & C');
});

test("a whole message over 1500 chars goes as its first 1000 with a way to read the rest", () => {
  const long = "a".repeat(WHOLE_MAX + 1);
  const block = quoteBlock(q({ text: long }));
  expect(block).toContain(`truncated="first 1000 of ${WHOLE_MAX + 1} chars; full text: history read id=m1"`);
  const parsed = parseQuotes(block);
  expect(parsed.quotes[0].text).toBe(`${"a".repeat(1000)}…`);
  expect(parsed.quotes[0].truncated).toContain("history read id=m1");
  // Exactly at the threshold nothing is cut.
  expect(quoteBlock(q({ text: "a".repeat(WHOLE_MAX) }))).not.toContain("truncated");
});

test("a selection is sent whole up to 4000 chars, cut above", () => {
  const ok = quoteBlock(q({ kind: "selection", text: "s".repeat(SELECTION_MAX) }));
  expect(ok).not.toContain("truncated");
  expect(parseQuotes(ok).quotes[0].text).toHaveLength(SELECTION_MAX);
  const cut = quoteBlock(q({ kind: "selection", text: "s".repeat(SELECTION_MAX + 1) }));
  expect(cut).toContain(`first ${SELECTION_MAX} of ${SELECTION_MAX + 1} chars`);
});

test("a quote read back keeps its truncation note when sent again", () => {
  const first = parseQuotes(quoteBlock(q({ text: "a".repeat(2000) }))).quotes[0];
  const again = parseQuotes(quoteBlock(first)).quotes[0];
  expect(again.truncated).toBe(first.truncated);
  expect(again.text).toBe(first.text);
});

test("only blocks at the very start count", () => {
  const block = quoteBlock(q());
  expect(parseQuotes(`hello\n\n${block}`)).toBeNull();
  expect(parseQuotes(`${block}\n\nmiddle\n\n${block}`).quotes).toHaveLength(1);
  expect(parseQuotes(`${block}\n\nmiddle\n\n${block}`).comment).toBe(`middle\n\n${block}`);
  expect(parseQuotes("> not a quote")).toBeNull();
  expect(parseQuotes("<quote>no attrs but unterminated")).toBeNull();
});

test("rehydrateQuotes gives plain text back untouched", () => {
  expect(rehydrateQuotes("plain")).toEqual({ comment: "plain", quotes: [] });
  const r = rehydrateQuotes(serializeQuotes([q()], "c"));
  expect(r.comment).toBe("c");
  expect(r.quotes).toHaveLength(1);
});

test("the queue marker summarises quotes instead of showing raw blocks", () => {
  expect(quoteSummary(serializeQuotes([q()], "do it"))).toBe("1 quote · do it");
  expect(quoteSummary(serializeQuotes([q(), q({ msgId: "m2" })], ""))).toBe("2 quotes");
  expect(quoteSummary("plain")).toBe("plain");
});

test("the draft holds up to 6 quotes, without duplicates", () => {
  for (let i = 0; i < MAX_QUOTES; i++) expect(addQuote("s1", q({ msgId: `m${i}` }))).toBe(true);
  expect(addQuote("s1", q({ msgId: "m0" }))).toBe(true); // already there
  expect(addQuote("s1", q({ msgId: "extra" }))).toBe(false);
  expect(store.get().quoteDrafts.s1).toHaveLength(MAX_QUOTES);
  expect(addQuote("s1", q({ text: "  " }))).toBe(false);
});

test("quotes are saved with the draft and a reload brings them back", () => {
  addQuote("s1", q());
  addQuote("s1", q({ kind: "selection", text: "piece", msgId: "m2" }));
  expect(storage.m.has(QUOTES_PREFIX + "s1")).toBe(true);

  setState({ quoteDrafts: {} }); // a reload: the store is empty again
  hydrateQuotes("s1");
  expect(store.get().quoteDrafts.s1.map((x) => [x.kind, x.text])).toEqual([["message", "hello"], ["selection", "piece"]]);

  removeQuote("s1", store.get().quoteDrafts.s1[0].key);
  setState({ quoteDrafts: {} });
  hydrateQuotes("s1");
  expect(store.get().quoteDrafts.s1).toHaveLength(1);

  clearQuotes("s1");
  expect(storage.m.has(QUOTES_PREFIX + "s1")).toBe(false);
  setState({ quoteDrafts: {} });
  hydrateQuotes("s1");
  expect(store.get().quoteDrafts.s1).toBeUndefined();
});

test("a corrupt saved draft is ignored", () => {
  storage.setItem(QUOTES_PREFIX + "s1", "{nope");
  hydrateQuotes("s1");
  expect(store.get().quoteDrafts.s1).toBeUndefined();
});

test("a selection over 4000 chars keeps 4000 of them, and says so about the selection", () => {
  const sel = "s".repeat(SELECTION_MAX + 1000);
  const block = quoteBlock(q({ kind: "selection", text: sel }));
  expect(block).toContain(`first ${SELECTION_MAX} of ${SELECTION_MAX + 1000} chars; whole message: history read id=m1`);
  const parsed = parseQuotes(block).quotes[0];
  expect(parsed.text).toBe(`${"s".repeat(SELECTION_MAX)}…`);
  // Sent again after a rewind it is not cut a second time.
  const again = parseQuotes(quoteBlock(parsed)).quotes[0];
  expect(again.text).toBe(parsed.text);
  expect(again.truncated).toBe(parsed.truncated);
});

test("removeQuotes drops only the quotes that were sent", () => {
  addQuote("s1", q({ msgId: "a" }));
  const sent = [...store.get().quoteDrafts.s1];
  addQuote("s1", q({ msgId: "b" })); // added while the send was in flight
  removeQuotes("s1", sent.map((x) => x.key));
  expect(store.get().quoteDrafts.s1.map((x) => x.msgId)).toEqual(["b"]);
  setState({ quoteDrafts: {} });
  hydrateQuotes("s1");
  expect(store.get().quoteDrafts.s1.map((x) => x.msgId)).toEqual(["b"]);
});

test("the rewind picker shows the comment, or the quote count, never the tag", () => {
  expect(waypointPreview("my comment", "<quote …>")).toBe("my comment");
  expect(waypointPreview("", serializeQuotes([q()], ""))).toBe("1 quote");
  expect(waypointPreview("", "")).toBe("");
});
