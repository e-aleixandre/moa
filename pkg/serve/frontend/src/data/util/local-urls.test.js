import { expect, test } from "bun:test";
import { findLocalURLs } from "./local-urls.js";

test("a localhost address with a port is found, path included", () => {
  expect(findLocalURLs("Open http://localhost:5173/billing to see it.")).toEqual(["http://localhost:5173/billing"]);
});

test("127.0.0.1 and trailing sentence punctuation", () => {
  expect(findLocalURLs("Running at http://127.0.0.1:3000, then http://localhost:8080/a?b=1.")).toEqual([
    "http://127.0.0.1:3000",
    "http://localhost:8080/a?b=1",
  ]);
});

test("a markdown link or a code span does not drag its delimiters along", () => {
  expect(findLocalURLs("[app](http://localhost:5173/x) and `http://localhost:4000`")).toEqual([
    "http://localhost:5173/x",
    "http://localhost:4000",
  ]);
});

test("no port, other hosts, and repeats are not offered", () => {
  expect(findLocalURLs("http://localhost/ and https://example.com:8080 and localhost:3000")).toEqual([]);
  expect(findLocalURLs("http://localhost:5173 http://localhost:5173")).toEqual(["http://localhost:5173"]);
});

test("an out-of-range port is not a server", () => {
  expect(findLocalURLs("http://localhost:99999/")).toEqual([]);
});

test("at most two are offered", () => {
  expect(findLocalURLs("http://localhost:1111 http://localhost:2222 http://localhost:3333")).toHaveLength(2);
});
