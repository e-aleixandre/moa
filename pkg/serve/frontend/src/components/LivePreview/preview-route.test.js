import { expect, test } from "bun:test";
import { cleanFrameURL, routeOf, routeURL } from "./preview-route.js";

test("a reported route is a plain path with its query", () => {
  expect(routeOf("/subruta?x=1")).toBe("/subruta?x=1");
  expect(routeOf("//evil.test/")).toBe("");
  expect(routeOf("https://evil.test/")).toBe("");
  expect(routeOf(undefined)).toBe("");
});

test("a route resolves under the frame's own origin, never another", () => {
  expect(routeURL("https://dev.ts.net:7351/?preview_token=a.b", "/subruta?x=1")).toBe("https://dev.ts.net:7351/subruta?x=1");
  expect(routeURL("https://dev.ts.net:7351/", "billing")).toBe("https://dev.ts.net:7351/billing");
  expect(routeURL("https://dev.ts.net:7351/", "")).toBe("https://dev.ts.net:7351/");
  expect(routeURL("https://dev.ts.net:7351/", "//evil.test/x")).toBe("");
  expect(routeURL("", "/a")).toBe("");
});

test("a spent capability is not replayed in another tab", () => {
  expect(cleanFrameURL("https://dev.ts.net:7351/app?a=1&preview_token=x.y")).toBe("https://dev.ts.net:7351/app?a=1");
  expect(cleanFrameURL("https://dev.ts.net:7351/?preview_token=x.y")).toBe("https://dev.ts.net:7351/");
});
