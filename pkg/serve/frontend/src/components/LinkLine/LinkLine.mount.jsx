// Run by LinkLine.test.js in a clean process: real hooks, a fake clock.
import { expect } from "bun:test";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";

installMiniDom();
globalThis.fetch = async () => { throw new TypeError("Failed to fetch"); };
let now = 1_000_000;
Date.now = () => now;
const ticks = new Set();
globalThis.setInterval = (fn) => { ticks.add(fn); return fn; };
globalThis.clearInterval = (fn) => ticks.delete(fn);
const pass = (ms) => { now += ms; act(() => { for (const fn of [...ticks]) fn(); }); };

const { setState } = await import("../../data/store.js");
const { LiveBar } = await import("../../layout/LiveBar/LiveBar.jsx");
const { UnsentMessages } = await import("../UnsentMessages/UnsentMessages.jsx");
const { useElapsed } = await import("../../data/util/use-elapsed.js");

const root = document.createElement("div");
const text = (name) => root.byClass(name)[0]?.textContent ?? null;
const link = (phase) => (phase ? { phase, since: new Date(2026, 11, 28, 17, 59).getTime() } : null);

// The bar: what the agent does is not known without a connection, so the line
// takes the sentence and Stop; what waits in the tally stays.
const session = { id: "s1", state: "running", runStartedAtMs: now - 9000, messages: [{ role: "user" }] };
const child = { kind: "session", id: "c", name: "Menu", state: "running" };
const bar = (phase) => act(() => render(<LiveBar session={session} agents={[child]} link={link(phase)} onStop={() => {}} />, root));
bar(null);
expect(root.byClass("zl-link")).toHaveLength(0);
expect(root.byClass("zl-live-stop")).toHaveLength(1);
bar("reconnecting");
expect(text("zl-link")).toBe("Reconnecting…");
expect(root.byClass("zl-live-stop")).toHaveLength(0);
expect(root.byClass("zl-live-el")).toHaveLength(0);
expect(root.byClass("zl-live-tally")).toHaveLength(1);
bar("offline");
expect(text("zl-link")).toBe("No connectionLast updated 17:59Reconnect");
bar("unreachable");
expect(text("zl-link-t")).toBe("Can’t reach moa");
act(() => render(null, root));

// A running command's counter stands still, and catches up on the way back.
const Clock = () => <i class="clock">{Math.round(useElapsed(started) / 1000)}</i>;
const started = now;
act(() => render(<Clock />, root));
pass(7000);
expect(text("clock")).toBe("7");
act(() => setState({ link: link("doubt") }));
pass(1000);
expect(text("clock")).toBe("8"); // nothing is said yet, nothing stops yet
act(() => setState({ link: link("reconnecting") }));
pass(20000);
expect(text("clock")).toBe("8");
act(() => setState({ link: null }));
expect(text("clock")).toBe("28");
act(() => render(null, root));

// The unsent message says what can be done, and when the device cannot keep it.
const entry = { id: "m1", steerId: "s-m1", sessionId: "s1", text: "Hello", attachments: [], at: 1, state: "failed", saved: true };
const rows = (unsent) => { act(() => setState({ unsent })); act(() => render(<UnsentMessages session={{ id: "s1", messages: [] }} render={(b) => <p class="said">{b.text}</p>} />, root)); };
rows([entry, { ...entry, id: "m2", sessionId: "s2", text: "Of another conversation" }]);
expect(root.byClass("said").map((n) => n.textContent)).toEqual(["Hello"]);
expect(text("unsent-foot")).toBe("Not sentTry againEdit");
expect(text("unsent-note")).toBeNull();
rows([{ ...entry, saved: false }]);
expect(text("unsent-note")).toBe("Couldn’t save it on this device. Keep moa open until it’s sent.");
rows([{ ...entry, state: "sending" }]);
expect(text("unsent-foot")).toBe("Sending…");
process.exit(0);
