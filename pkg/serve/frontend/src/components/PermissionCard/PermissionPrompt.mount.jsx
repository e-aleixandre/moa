// Run by PermissionPrompt.test.js in a clean process: the real card over the
// real store, as two agents ask and the user answers.
import { expect } from "bun:test";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installMiniDom } from "../../testing/mini-dom.js";

installMiniDom();
let now = 1000;
performance.now = () => now;
const sent = [];
globalThis.fetch = async (path, init) => {
  if (!/\/permission$/.test(path)) return Response.json({});
  sent.push(JSON.parse(init.body));
  return new Response(null, { status: 204 });
};

const { store, setState } = await import("../../data/store.js");
const { useStore } = await import("../../hooks/useStore.js");
const { handleWsPermissionRequest, handleWsPermissionResolved } = await import("../../data/ws-handlers.js");
const { PermissionPrompt } = await import("./PermissionPrompt.jsx");

setState({ isMobile: true, activeSession: "s1", sessions: { s1: { id: "s1", state: "running", permissionMode: "ask", messages: [], subagents: {} } } });
const Host = () => <PermissionPrompt session={useStore((s) => s.sessions.s1)} />;
const root = document.createElement("div");
act(() => render(<Host />, root));

const ask = (id) => act(() => handleWsPermissionRequest("s1", { id, tool_name: "bash", args: { command: `run ${id}` } }));
const command = () => root.byClass("zl-ask-cmd-text")[0]?.textContent;
const allow = () => root.byClass("is-primary")[0];
const tap = async (button) => { await act(async () => { button.dispatch("click"); await new Promise((r) => setTimeout(r)); }); };

ask("a");
const card = allow();
now += 1000;
ask("b");
ask("c");
expect(command()).toBe("run a");
expect(allow()).toBe(card);

// A double tap on Allow: the next card is already there, and it is not answered.
await tap(allow());
expect(command()).toBe("run b");
now += 200;
await tap(allow());
expect(sent.map((s) => s.id)).toEqual(["a"]);
expect(command()).toBe("run b");

// Answered elsewhere with a finger down: the button under it is another one,
// so lifting it presses nothing.
now += 1000;
const pressed = allow();
act(() => handleWsPermissionResolved("s1", { id: "b" }));
expect(command()).toBe("run c");
expect(allow()).not.toBe(pressed);

now += 1000;
await tap(allow());
expect(sent.map((s) => s.id)).toEqual(["a", "c"]);
expect(root.byClass("zl-ask")).toHaveLength(0);
expect(store.get().sessions.s1.pendingPerm).toBe(null);
process.exit(0); // the store keeps timers of its own
