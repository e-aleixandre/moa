import { test, expect, afterEach } from "bun:test";
import { loadCapabilities, __resetCanTranscribeCache } from "./useCanTranscribe.js";

const origFetch = globalThis.fetch;

afterEach(() => {
  globalThis.fetch = origFetch;
  __resetCanTranscribeCache();
});

test("loadCapabilities fetches /api/capabilities once and shares transcribe + goal_flags", async () => {
  let calls = 0;
  globalThis.fetch = async (url) => {
    calls += 1;
    expect(url).toBe("/api/capabilities");
    return new Response(JSON.stringify({ transcribe: true, goal_flags: ["--max-turns"] }), { status: 200 });
  };

  const [a, b] = await Promise.all([loadCapabilities(), loadCapabilities()]);
  const c = await loadCapabilities();

  expect(calls).toBe(1);
  expect(a).toEqual({ transcribe: true, transcribe_live: false, goal_flags: ["--max-turns"] });
  expect(b).toEqual(a);
  expect(c).toEqual(a);
});

test("loadCapabilities does not cache a failed probe so a later caller retries", async () => {
  let calls = 0;
  globalThis.fetch = async () => {
    calls += 1;
    if (calls === 1) throw new Error("network down");
    return new Response(JSON.stringify({ transcribe: true, transcribe_live: true, goal_flags: [] }), { status: 200 });
  };

  const first = await loadCapabilities();
  expect(first).toEqual({ transcribe: false, transcribe_live: false, goal_flags: [] });
  const second = await loadCapabilities();
  expect(second).toEqual({ transcribe: true, transcribe_live: true, goal_flags: [] });
  expect(calls).toBe(2);
});
