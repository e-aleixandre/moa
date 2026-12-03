import { test, expect, afterEach } from "bun:test";

const origFetch = globalThis.fetch;
const origWS = globalThis.WebSocket;
const origLocation = globalThis.location;
const origSetTimeout = globalThis.setTimeout;

afterEach(() => {
  globalThis.fetch = origFetch;
  globalThis.WebSocket = origWS;
  globalThis.setTimeout = origSetTimeout;
  if (origLocation === undefined) delete globalThis.location;
  else globalThis.location = origLocation;
});

test("unchanged call_requests WS greeting does not schedule /api/for-you refresh, while a real change does", async () => {
  const scheduled = [];
  globalThis.fetch = async (url) => {
    if (String(url) === "/api/voice/requests") {
      return new Response(JSON.stringify({ requests: [] }), { status: 200 });
    }
    return new Response(JSON.stringify({ items: [], news: [] }), { status: 200 });
  };

  let lastWS = null;
  globalThis.WebSocket = class FakeWS {
    constructor(url) {
      this.url = url;
      this.readyState = 1;
      lastWS = this;
    }
    send() {}
    close() { this.readyState = 3; }
  };
  globalThis.location = { protocol: "http:", host: "127.0.0.1:18099" };

  // Capture the 2000ms follow-up timer so it cannot leak into later test files
  // and so the assertion stays independent of any process-wide mock on for-you.js.
  globalThis.setTimeout = (fn, ms, ...args) => {
    if (ms === 2000) {
      scheduled.push(ms);
      return 0;
    }
    return origSetTimeout(fn, ms, ...args);
  };

  const { startCallRequestsSync, setCallRequests } = await import(`./call-requests.js?dedup=${Date.now()}`);
  setCallRequests([]);
  startCallRequestsSync();
  expect(lastWS).not.toBeNull();

  // Initial empty greeting matches existing [] -> must NOT trigger for-you refresh.
  lastWS.onmessage({ data: JSON.stringify({ type: "call_requests", requests: [] }) });
  await new Promise((r) => origSetTimeout(r, 30));
  expect(scheduled).toEqual([]);

  // Real change ([] -> [r1]) -> MUST trigger for-you refresh + 2000ms follow-up.
  lastWS.onmessage({
    data: JSON.stringify({ type: "call_requests", requests: [{ id: "r1", session_id: "s1", state: "ringing" }] }),
  });
  await new Promise((r) => origSetTimeout(r, 30));
  expect(scheduled).toEqual([2000]);

  // Duplicate snapshot ([r1] -> [r1]) -> must NOT re-trigger.
  lastWS.onmessage({
    data: JSON.stringify({ type: "call_requests", requests: [{ id: "r1", session_id: "s1", state: "ringing" }] }),
  });
  await new Promise((r) => origSetTimeout(r, 30));
  expect(scheduled).toEqual([2000]);

  // Real change ([r1] -> []) -> MUST trigger again.
  lastWS.onmessage({ data: JSON.stringify({ type: "call_requests", requests: [] }) });
  await new Promise((r) => origSetTimeout(r, 30));
  expect(scheduled).toEqual([2000, 2000]);

  setCallRequests([]);
});
