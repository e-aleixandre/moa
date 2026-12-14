import { expect, mock, test } from "bun:test";
import { INITIAL, reduce, ev } from "../../data/voice-gestures.js";

const refs = [];
const sent = [];
const steered = [];
// Controls what the steer endpoint answers, so a test can exercise a refusal
// ({queued:false}) as well as an acceptance.
let steerResult = {};
// Controls what the command endpoint answers (and records the calls), so a test
// can exercise the deferred-outcome contract ({queued:true} without an id) and
// a transport failure separately.
let commandResult = { ok: true };
let commandError = null;
const commands = [];
// Session ids the composer handed to the shared queue recall.
const recalled = [];
// Lets a test hold a send in flight, reproducing the window in which the box
// can legitimately acquire other text before the server answers.
let sendResult;
// Voice messages handed to the server (the strip's ↑), and how it answers.
const voiceSent = [];
let voiceSendError = null;

// Lets a test pin one useState slot (by call order within a render) to a value;
// the counter restarts at every Composer() call via beginRender().
let stateCalls = 0;
const stateOverrides = new Map();

let voiceOptions;
// What the dictation hook reports, so a test can put the composer in the
// dictating state without a microphone.
let gesture = INITIAL;
function dispatchVoice(event) { gesture = reduce(gesture, event).state; }
const recordingStream = () => "recording-stream";

// Spread the real hooks first. bun's mock.module replaces the module for the
// whole process and never restores it, so a factory listing only some hooks
// deletes the rest for every file loaded afterwards -- the
// "Export named 'useMemo' not found" that only appears when these files run
// together.
const realHooks = await import("preact/hooks");
mock.module("preact/hooks", () => ({
  ...realHooks,
  useRef(initial) {
    const ref = { current: initial };
    refs.push(ref);
    return ref;
  },
  useCallback(fn) { return fn; },
  useEffect() {},
  useLayoutEffect() {},
  useState(initial) {
    const n = stateCalls++;
    if (stateOverrides.has(n)) return [stateOverrides.get(n), () => {}];
    return [typeof initial === "function" ? initial() : initial, () => {}];
  },
}));

// The slash menu's skills come from the server; this suite exercises the
// composer's own behaviour, so keep it off the network.
mock.module("../../hooks/useSessionSkills.js", () => ({
  useSessionSkills: () => ({ skills: [], refreshSkills() {} }),
}));

mock.module("../../hooks/useVoiceGesture.js", () => ({
  useVoiceGesture: (options) => {
    voiceOptions = options;
    return ({
      handlers: { onClick: () => dispatchVoice(ev.toggle()) },
      send: () => dispatchVoice(ev.send()),
      recording: gesture.phase === "recording", finishing: gesture.phase === "transcribing", transcribing: false,
      supported: true, toggleFromShortcut() {}, cancel: () => dispatchVoice(ev.cancel()),
      capturing: gesture.phase === "recording", getStream: recordingStream,
    });
  },
}));

// Spread the real module first. bun's mock.module REPLACES the whole module
// for the entire process and is never restored, so a partial factory deletes
// every export it does not list -- which is how AskUserPrompt's tests started
// dying on "Export named 'resolveAskUser' not found" whenever this file
// happened to load first. Overriding only what we simulate keeps the rest.
const realSessionActions = await import("../../data/session-actions.js");
mock.module("../../data/session-actions.js", () => ({
  ...realSessionActions,
  sendMessage: async (...args) => { sent.push(args); await sendResult; },
  sendVoiceMessage: async (...args) => {
    voiceSent.push(args);
    if (voiceSendError) throw voiceSendError;
    return { action: "send", text: "dictated" };
  },
  newSteerId: () => "test-id",
  cancelRun: async () => ({}),
  cancelSteers: async () => {},
  execCommand: async (...args) => {
    commands.push(args);
    if (commandError) throw commandError;
    return commandResult;
  },
  execShell: async () => {},
  steerSubagent: async (...args) => { steered.push(args); return steerResult; },
  // The recall itself is tested against the real store in
  // data/session-actions.test.js; here what matters is that the composer
  // delegates to it instead of cancelling steers on its own.
  recallQueuedSteers: (id) => { recalled.push(id); return true; },
  recallSubagentQueue: (id, jobId) => { recalled.push(`${id}/${jobId}`); return true; },
}));

const { Composer, keepCommandSuggestionVisible } = await import("./Composer.jsx");
const { DictationStrip, LiveDraft } = await import("./DictationStrip.jsx");
const { MicButton } = await import("../../components/MicButton/MicButton.jsx");
const { ComposerAurora } = await import("./ComposerAurora.jsx");
// The real store: the recall reads pendingSteers from it, so seeding it is
// closer to the running app than faking the module.
const { updateSession, setState, store } = await import("../../data/store.js");
const { getToasts } = await import("../../data/notifications.js");

test("keyboard command navigation keeps the selected row inside the menu", () => {
  const list = {
    scrollTop: 0,
    clientHeight: 132,
    children: Array.from({ length: 8 }, (_, i) => ({ offsetTop: i * 44, offsetHeight: 44 })),
  };

  keepCommandSuggestionVisible(list, 5);
  expect(list.scrollTop).toBe(132);
  keepCommandSuggestionVisible(list, 2);
  expect(list.scrollTop).toBe(88);
});

function descendants(node, result = []) {
  if (!node || typeof node === "string") return result;
  result.push(node);
  const children = node.props?.children;
  for (const child of Array.isArray(children) ? children : [children]) descendants(child, result);
  return result;
}

const weeklyExecution = {
  phase: "provider_wait",
  wait: { kind: "quota_confirmed", scope: "seven_day" },
};

test("confirmed weekly wait selects suspended copy in the real composer at every density", () => {
  for (const density of [{}, { shortPlaceholder: true }, { compact: true }]) {
    const tree = Composer({ sessionId: "s1", session: { state: "running", providerExecution: weeklyExecution }, ...density });
    const textarea = descendants(tree).find((node) => node.type === "textarea");
    expect(textarea.props.placeholder).toBe("Add instructions for when it resumes…");
  }
});

test("a busy run says Enter queues and names the redirect chord, the child composer too", () => {
  for (const execution of [undefined, { phase: "awaiting_provider" }, { ...weeklyExecution, phase: "working" },
    { ...weeklyExecution, wait: { kind: "transport_retry", scope: "seven_day" } },
    { ...weeklyExecution, wait: { kind: "quota_confirmed", scope: "five_hour" } }]) {
    for (const shortPlaceholder of [false, true]) {
      const tree = Composer({ sessionId: "s1", session: { state: "running", providerExecution: execution }, shortPlaceholder });
      const textarea = descendants(tree).find((node) => node.type === "textarea");
      if (shortPlaceholder) expect(textarea.props.placeholder).toBe("Queue for next turn…");
      else expect(textarea.props.placeholder).toMatch(/^Queue for next turn \((⌘⏎|Ctrl\+⏎) to redirect now\)…$/);
    }
  }
  const child = Composer({ sessionId: "s1", steer: { jobId: "J1", name: "child" }, compact: true, session: { state: "running" } });
  expect(descendants(child).find((node) => node.type === "textarea").props.placeholder).toBe("Queue for next turn…");
  const idle = Composer({ sessionId: "s1", session: { state: "idle", providerExecution: weeklyExecution } });
  expect(descendants(idle).find((node) => node.type === "textarea").props.placeholder).toBe("Message moa");
});

test("a child composer selects only its own confirmed weekly wait copy", () => {
  for (const childWaiting of [false, true]) {
    const tree = Composer({ sessionId: "s1", steer: { jobId: "J1", name: "child" }, compact: true,
      session: { state: "running", providerExecution: childWaiting ? undefined : weeklyExecution,
        subagents: { J1: { providerExecution: childWaiting ? weeklyExecution : undefined } } } });
    const textarea = descendants(tree).find((node) => node.type === "textarea");
    expect(textarea.props.placeholder).toBe(childWaiting
      ? "Add instructions for when it resumes…"
      : "Queue for next turn…");
  }
});

test("ordinary textarea Enter sends through the Composer component", async () => {
  refs.length = 0;
  sent.length = 0;
  const tree = Composer({ sessionId: "s1", session: { state: "idle" } });
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  expect(textarea).toBeDefined();
  // Composer's first ref is its textarea ref. Supplying the DOM-shaped value
  // executes the real onKeyDown -> send barrier -> handleSend path, rather than
  // only testing its extracted activation reducer.
  refs[0].current = { value: "ship this", style: {}, scrollHeight: 24 };
  let prevented = false;
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() { prevented = true; },
  });
  await Promise.resolve();
  await Promise.resolve();
  expect(prevented).toBe(true);
  expect(sent).toHaveLength(1);
  expect(sent[0]).toEqual(["s1", "ship this", []]);
});

test("successive voice transcripts append at the caret without replacing the draft", () => {
  refs.length = 0;
  Composer({ sessionId: "s1", session: { state: "idle" } });
  const textarea = {
    value: "already",
    selectionStart: 7,
    selectionEnd: 7,
    focus() {},
    dispatchEvent() {},
  };
  refs[0].current = textarea;

  voiceOptions.onTranscript("first");
  voiceOptions.onTranscript("second");

  expect(textarea.value).toBe("already first second");
  expect(textarea.selectionStart).toBe("already first second".length);
  expect(textarea.selectionEnd).toBe("already first second".length);
});

test("a transcript returns focus when the textarea had it when recording began", () => {
  refs.length = 0;
  Composer({ sessionId: "s1", session: { state: "idle" } });
  let focused = 0;
  const textarea = {
    value: "draft", selectionStart: 5, selectionEnd: 5,
    focus() { focused += 1; }, dispatchEvent() {},
  };
  refs[0].current = textarea;

  voiceOptions.onRecordingStart(textarea);
  voiceOptions.onTranscript("more");

  expect(textarea.value).toBe("draft more");
  expect(focused).toBe(1);
});

test("a transcript leaves focus alone when recording began away from the textarea", () => {
  refs.length = 0;
  Composer({ sessionId: "s1", session: { state: "idle" } });
  let focused = 0;
  const textarea = {
    value: "draft", selectionStart: 5, selectionEnd: 5,
    focus() { focused += 1; }, dispatchEvent() {},
  };
  refs[0].current = textarea;

  voiceOptions.onRecordingStart({});
  voiceOptions.onTranscript("more");

  expect(textarea.value).toBe("draft more");
  expect(textarea.selectionStart).toBe("draft more".length);
  expect(textarea.selectionEnd).toBe("draft more".length);
  expect(focused).toBe(0);
});

// Dictation used to be switched off in steer mode, on the grounds that a steer
// "targets a subagent, not the parent run" — which describes the rule instead
// of justifying it. The thing that could have justified it is the only thing
// worth defending: a transcript must land in the composer that asked for it.
// Each Composer holds its own voice gesture and writes its OWN textarea, so
// dictating into a subagent's steer box cannot spill into the parent's.
test("a steer composer's transcript lands in its own box, never in the parent's", () => {
  refs.length = 0;
  Composer({ sessionId: "s1", session: { state: "running" } });
  const parentVoice = voiceOptions;
  const parentTextarea = {
    value: "parent draft", selectionStart: 12, selectionEnd: 12,
    focus() {}, dispatchEvent() {},
  };
  refs[0].current = parentTextarea;
  const afterParent = refs.length;

  Composer({
    sessionId: "s1",
    session: { state: "running" },
    steer: { jobId: "sa-1", name: "child" },
  });
  const steerVoice = voiceOptions;
  const steerTextarea = {
    value: "", selectionStart: 0, selectionEnd: 0,
    focus() {}, dispatchEvent() {},
  };
  refs[afterParent].current = steerTextarea;

  // Two mounts, two gestures: the steer box did not inherit the parent's.
  expect(steerVoice).not.toBe(parentVoice);

  steerVoice.onTranscript("stop and report");
  expect(steerTextarea.value).toBe("stop and report");
  expect(parentTextarea.value).toBe("parent draft");
});

// A steer the server refused must not look like it was sent: the composer keeps
// the text so the user can resend it, instead of silently emptying the box on
// any HTTP 200. This is the case that made a lost message indistinguishable
// from a delivered one.
async function pressEnter(value, props) {
  refs.length = 0;
  const tree = Composer(props);
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = { value, style: {}, scrollHeight: 24 };
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() {},
  });
  for (let i = 0; i < 4; i++) await Promise.resolve();
}

test("drafted quotes lead the sent text, and an empty box can still send them", async () => {
  sent.length = 0;
  setState({ quoteDrafts: { s1: [{ key: "q1", kind: "selection", author: "moa", time: "10:14", msgId: "a1", text: "piece" }] } });
  await pressEnter("my comment", { sessionId: "s1", session: { state: "idle" } });
  expect(sent[0][1]).toBe('<quote from="moa" at="10:14" id="a1" scope="selection">\npiece\n</quote>\n\nmy comment');
  expect(store.get().quoteDrafts.s1).toEqual([]);

  sent.length = 0;
  setState({ quoteDrafts: { s1: [{ key: "q2", kind: "message", author: "moa", time: "10:14", msgId: "a1", text: "whole" }] } });
  await pressEnter("", { sessionId: "s1", session: { state: "idle" } });
  expect(sent[0][1]).toBe('<quote from="moa" at="10:14" id="a1" scope="message">\nwhole\n</quote>');
});

test("a subagent steer never carries the session's drafted quotes", async () => {
  steered.length = 0;
  steerResult = { queued: true };
  setState({ quoteDrafts: { s1: [{ key: "q1", kind: "message", author: "moa", time: "10:14", msgId: "a1", text: "whole" }] } });
  await pressEnter("look here", { sessionId: "s1", session: { state: "running" }, steer: { jobId: "sa-1", name: "child" } });
  expect(steered).toHaveLength(1);
  expect(JSON.stringify(steered[0])).not.toContain("<quote");
  expect(store.get().quoteDrafts.s1).toHaveLength(1);
  setState({ quoteDrafts: {} });
});

test("a refused subagent steer keeps the user's text in the composer", async () => {
  refs.length = 0;
  steered.length = 0;
  steerResult = { queued: false };
  const tree = Composer({
    sessionId: "s1",
    session: { state: "running" },
    steer: { jobId: "sa-1", name: "child" },
  });
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = { value: "please stop", style: {}, scrollHeight: 24 };
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() {},
  });
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  expect(steered).toHaveLength(1);
  expect(refs[0].current.value).toBe("please stop");
});

test("an accepted subagent steer clears the composer", async () => {
  refs.length = 0;
  steered.length = 0;
  steerResult = { queued: true };
  const tree = Composer({
    sessionId: "s1",
    session: { state: "running" },
    steer: { jobId: "sa-1", name: "child" },
  });
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = { value: "look at the image", style: {}, scrollHeight: 24 };
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() {},
  });
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  expect(steered).toHaveLength(1);
  expect(refs[0].current.value).toBe("");
});

// Reproduces the message-destroying race caught in production (session
// 83aa2746): an ordinary send waits for the server before emptying the box, and
// in that window a queue recall cancelled the message server-side and restored
// its text to the textarea. The late clear then wiped that restored text, so
// the message was gone from both the server and the screen.
test("a send that resolves late does not wipe text written meanwhile", async () => {
  refs.length = 0;
  sent.length = 0;
  let releaseSend;
  sendResult = new Promise((resolve) => { releaseSend = resolve; });
  const tree = Composer({ sessionId: "race1", session: { state: "running" } });
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = {
    value: "queued message", style: {}, scrollHeight: 24,
    focus() {}, dispatchEvent() {},
  };
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() {},
  });
  await Promise.resolve();

  // A voice transcript lands while the send is still in flight — the same
  // ownership question as a queue recall, through a route the first fix missed.
  // It goes through the composer's real write path, so the epoch it bumps is
  // the one the send captured.
  voiceOptions.onTranscript("second thought");
  expect(refs[0].current.value).toContain("second thought");

  releaseSend();
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  expect(refs[0].current.value).toContain("second thought");
});

test("a send still clears the composer when its text is untouched", async () => {
  refs.length = 0;
  sent.length = 0;
  sendResult = Promise.resolve();
  const tree = Composer({ sessionId: "s1", session: { state: "idle" } });
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = { value: "ship it", style: {}, scrollHeight: 24 };
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() {},
  });
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  expect(refs[0].current.value).toBe("");
});

// The composer no longer draws the queue: what has been said belongs to the
// thread, and the marker at its end is where it is seen and recalled
// (components/QueuedTail). Alt+\u2191 is the composer's trigger of that same
// gesture, and it must route to the ONE shared action rather than owning a
// second implementation of it.
test("Alt+\u2191 recalls the queue through the shared action", async () => {
  refs.length = 0;
  recalled.length = 0;
  const sessionId = "alt-up-recall";
  // The action reads the queue from the store, so the session must exist there.
  setState({
    sessions: {
      ...store.get().sessions,
      [sessionId]: { id: sessionId, pendingSteers: [{ id: "a", text: "queued thought" }] },
    },
  });
  const tree = Composer({
    sessionId,
    session: { state: "running", pendingSteers: [{ id: "a", text: "queued thought" }] },
  });
  // No queue is painted in the slab any more.
  expect(descendants(tree).find((node) => node.props?.class === "queue-note")).toBeUndefined();
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = { value: "", style: {}, scrollHeight: 24, focus() {}, dispatchEvent() {} };

  let prevented = false;
  textarea.props.onKeyDown({
    key: "ArrowUp", altKey: true, shiftKey: false, metaKey: false,
    isComposing: false, preventDefault() { prevented = true; },
  });
  await Promise.resolve();

  expect(prevented).toBe(true);
  expect(recalled).toEqual([sessionId]);
});

// `/compact` is answered immediately now ({ok:true, queued:true} with no id:
// the compaction was STARTED, its outcome arrives over the WS). The composer
// must come back to life as soon as that response lands — the bug was that the
// POST only answered when the whole compaction finished, leaving the textarea
// readOnly for tens of seconds — and a message typed next must go to the queue.
test("a started /compact frees the composer and the next message is queued", async () => {
  refs.length = 0;
  sent.length = 0;
  commands.length = 0;
  commandError = null;
  commandResult = { ok: true, queued: true };
  sendResult = Promise.resolve();
  const sessionId = "compact-async";
  setState({
    sessions: {
      ...store.get().sessions,
      [sessionId]: { id: sessionId, state: "running", compacting: true },
    },
  });
  const session = { state: "running", compacting: true };
  let tree = Composer({ sessionId, session });
  let textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = { value: "/compact", style: {}, scrollHeight: 24 };
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() {},
  });
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  expect(commands).toHaveLength(1);

  // The input is usable while the session is running/compacting: readOnly is
  // driven by the in-flight send, which the fast response already released.
  refs.length = 0;
  tree = Composer({ sessionId, session });
  textarea = descendants(tree).find((node) => node.type === "textarea");
  expect(textarea.props.readOnly).toBeFalsy();

  // A message written right after goes out (the server queues it as a steer).
  refs[0].current = { value: "meanwhile", style: {}, scrollHeight: 24 };
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() {},
  });
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  expect(sent).toHaveLength(1);
  expect(sent[0][1]).toBe("meanwhile");
});

// Chip reconciliation against the two shapes of `queued`. A command ENQUEUED
// behind a run echoes its id and will be retired by command_dequeued, so the
// optimistic chip is confirmed. A command ACCEPTED AND STARTED answers queued
// without an id and no command_dequeued ever follows: keeping its chip would
// leave a phantom queue entry forever.
test("a queued command with an id keeps its chip; one without an id leaves none", async () => {
  const chipsFor = async (result) => {
    refs.length = 0;
    commands.length = 0;
    commandError = null;
    commandResult = result;
    const sessionId = `chip-${Math.random()}`;
    setState({
      sessions: { ...store.get().sessions, [sessionId]: { id: sessionId, state: "running" } },
    });
    const tree = Composer({ sessionId, session: { state: "running" } });
    const textarea = descendants(tree).find((node) => node.type === "textarea");
    refs[0].current = { value: "/compact", style: {}, scrollHeight: 24 };
    textarea.props.onKeyDown({
      key: "Enter", shiftKey: false, altKey: false, metaKey: false,
      isComposing: false, preventDefault() {},
    });
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
    return store.get().sessions[sessionId].pendingSteers;
  };

  // Enqueued behind a run: the chip survives, confirmed, until command_dequeued.
  const queuedWithId = await chipsFor({ ok: true, queued: true, id: "test-id" });
  expect(queuedWithId).toHaveLength(1);
  expect(queuedWithId[0].id).toBe("test-id");
  expect(queuedWithId[0].confirmed).toBe(true);

  // Started now: no chip may remain.
  expect(await chipsFor({ ok: true, queued: true })).toBeFalsy();

  // Ran immediately (unchanged behaviour): no chip either.
  expect(await chipsFor({ ok: true })).toBeFalsy();
});

// A backgrounded PWA aborts its in-flight fetches, but the server keeps
// compacting and finishes fine. Reporting that abort as "Command error" told
// the user a compaction had failed when it had not: only an ANSWERED request
// (which carries an HTTP status) proves a rejection.
test("a transport failure raises no command error, an answered rejection does", async () => {
  const toastsAfter = async (error) => {
    refs.length = 0;
    commands.length = 0;
    commandError = error;
    commandResult = { ok: true };
    const before = getToasts().length;
    const sessionId = `transport-${Math.random()}`;
    setState({
      sessions: { ...store.get().sessions, [sessionId]: { id: sessionId, state: "idle" } },
    });
    const tree = Composer({ sessionId, session: { state: "idle" } });
    const textarea = descendants(tree).find((node) => node.type === "textarea");
    refs[0].current = { value: "/compact", style: {}, scrollHeight: 24 };
    textarea.props.onKeyDown({
      key: "Enter", shiftKey: false, altKey: false, metaKey: false,
      isComposing: false, preventDefault() {},
    });
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
    return getToasts().slice(before);
  };

  // No status: the request never got an answer — say nothing, the WS carries
  // the truth.
  expect(await toastsAfter(new TypeError("Failed to fetch"))).toHaveLength(0);

  // Answered with a rejection: surfaced exactly as before.
  const rejected = Object.assign(new Error("409: session is busy"), { status: 409 });
  const shown = await toastsAfter(rejected);
  expect(shown).toHaveLength(1);
  expect(shown[0].title).toBe("Command error");
  commandError = null;
});

// A command with no deferred outcome has no event coming to reveal its fate:
// swallowing its transport failure loses the error entirely.
test("a dead request still reports commands whose outcome is not deferred", async () => {
  refs.length = 0;
  commands.length = 0;
  commandError = new TypeError("Failed to fetch");
  commandResult = { ok: true };
  const before = getToasts().length;
  const sessionId = `rename-${Math.random()}`;
  setState({ sessions: { ...store.get().sessions, [sessionId]: { id: sessionId, state: "idle" } } });
  const tree = Composer({ sessionId, session: { state: "idle" } });
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = { value: "/rename Nuevo nombre", style: {}, scrollHeight: 24 };
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() {},
  });
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  const shown = getToasts().slice(before);
  commandError = null;
  expect(shown).toHaveLength(1);
});

test("a /schedule answer is shown as a note that stays long enough to read", async () => {
  refs.length = 0;
  commands.length = 0;
  commandError = null;
  commandResult = { ok: true, message: "scheduled abc for 2026-09-30 03:00 UTC (in 8h)" };
  const before = getToasts().length;
  const sessionId = `schedule-${Math.random()}`;
  setState({ sessions: { ...store.get().sessions, [sessionId]: { id: sessionId, state: "idle" } } });
  const tree = Composer({ sessionId, session: { state: "idle" } });
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = { value: "/schedule in 8h -- x", style: {}, scrollHeight: 24 };
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() {},
  });
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  const shown = getToasts().slice(before);
  expect(shown).toHaveLength(1);
  expect(shown[0]).toMatchObject({ title: "Schedule", type: "info", detail: commandResult.message });
  expect(shown[0].duration).toBeGreaterThan(5000);
  expect(shown[0].scrollDetail).toBe(true);
});

test("the desktop + opens the file picker directly, with no menu", () => {
  refs.length = 0;
  const tree = Composer({ sessionId: "s1", session: { state: "idle" } });
  const nodes = descendants(tree);
  expect(nodes.some((node) => node.type?.name === "PlusSheet")).toBe(false);
  const plus = nodes.find((node) => node.props?.class === "zl-attach");
  expect(plus.props["aria-label"]).toBe("Attach");

  // Composer's second ref is the hidden file input; clicking + must reach it.
  let clicked = 0;
  refs[1].current = { click() { clicked += 1; } };
  plus.props.onClick();
  expect(clicked).toBe(1);
});

test("the slab is the catalogue's: zl-composer, zl-ta, zl-attach, zl-send — and send is never peach", () => {
  refs.length = 0;
  const tree = Composer({ sessionId: "s1", session: { state: "idle" } });
  const nodes = descendants(tree);
  const root = nodes.find((node) => String(node.props?.class || "").split(/\s+/).includes("zl-composer"));
  expect(root).toBeDefined();
  expect(nodes.some((node) => node.type === "textarea" && node.props?.class === "zl-ta")).toBe(true);
  expect(nodes.some((node) => node.props?.class === "zl-attach")).toBe(true);
  const send = nodes.find((node) => String(node.props?.class || "").split(/\s+/).includes("zl-send"));
  expect(send).toBeDefined();
  expect(send.props.class).not.toMatch(/peach/);
});

// The bug this shape exists to fix: the pill had room for one control at its
// end, so on the phone that button was the mic OR Send, and a draft made
// dictation unreachable. Both now sit on a control row of their own, in every
// density — so `+`, mic and Send are siblings there and Send is never the mic.
test("the controls live on their own row, and Send is always Send", () => {
  refs.length = 0;
  const tree = Composer({ sessionId: "s1", session: { state: "idle" } });
  const row = descendants(tree).find((node) => node.props?.class === "zl-controls");
  expect(row).toBeDefined();
  const inRow = descendants(row);
  const plus = inRow.find((node) => node.props?.class === "zl-attach");
  const send = inRow.find((node) => String(node.props?.class || "").split(/\s+/).includes("zl-send"));
  expect(plus).toBeDefined();
  expect(send).toBeDefined();
  // No takeover left: the send button carries none of the faces the phone's
  // mic-or-send button used to borrow, and its label never says "Record".
  expect(send.props.class).toBe("zl-send");
  expect(send.props["aria-label"]).toBe("Send");
});

// The mic is conditioned on voice being usable and on nothing else. A density
// check here would be the old takeover coming back through the side door.
test("the mic button is offered whenever voice works, in both densities", async () => {
  const source = await Bun.file(new URL("./Composer.jsx", import.meta.url)).text();
  expect(source).toMatch(/\{canVoice && \(/);
  expect(source).not.toMatch(/voiceButtonMode|usesVoiceSendButton|micMode|voiceOwnsButton/);
});

test("plusActions turn + into a sheet whose first entry is still Attach files", () => {
  refs.length = 0;
  let previewed = 0;
  const tree = Composer({
    sessionId: "s1",
    session: { state: "idle" },
    compact: true,
    plusActions: [{ id: "preview", icon: () => null, label: "Live preview", onClick: () => { previewed += 1; } }],
  });
  const nodes = descendants(tree);
  const menu = nodes.find((node) => node.type?.name === "PlusSheet");
  expect(menu).toBeTruthy();
  expect(nodes.some((node) => node.type?.name === "ActionMenu")).toBe(false);
  expect(menu.props.actions.map((a) => a.label)).toEqual(["Attach files", "Paste as file", "Live preview"]);

  let clicked = 0;
  refs[1].current = { click() { clicked += 1; } };
  menu.props.actions[0].onClick();
  expect(clicked).toBe(1);
  menu.props.actions[2].onClick();
  expect(previewed).toBe(1);
});

test("dictation takes the footer, cancel discards, confirm transcribes into the existing draft", () => {
  const src = require("node:fs").readFileSync(new URL("./Composer.jsx", import.meta.url), "utf8");
  const slot = src.slice(0, src.indexOf("const [canTranscribe")).split("useState(").length - 1;
  const draft = { value: "already typed", selectionStart: 7, selectionEnd: 7, dispatchEvent() {} };
  function render() {
    refs.length = stateCalls = 0;
    stateOverrides.set(slot, true);
    const nodes = descendants(Composer({ sessionId: "s1", session: { state: "idle" } }));
    refs[0].current = draft;
    return {
      mic: nodes.find(n => n.type === MicButton).props.voice,
      inert: nodes.find(n => n.props?.class === "zl-controls").props.inert,
      strip: nodes.find(n => n.type === DictationStrip)?.props,
      status: nodes.find(n => n.props?.class === "zl-dictation-status").props.children,
    };
  }
  try {
    const idle = render();
    expect(voiceOptions.sessionId).toBe("s1");
    expect(idle.strip).toBeUndefined();
    idle.mic.handlers.onClick();
    const active = render();
    expect(active.inert).toBe(true);
    expect(active.status).toBe("Recording");
    expect(voiceOptions.prepareMeter).toBeFunction();
    expect(active.strip.getStream).toBe(recordingStream);
    active.strip.onCancel();
    expect(gesture.phase).toBe("idle");
    expect(draft.value).toBe("already typed");
    render().mic.handlers.onClick();
    render().strip.onConfirm();
    const waiting = render();
    expect(waiting.inert).toBe(false);
    expect(waiting.strip).toBeUndefined();
    expect(waiting.mic.transcribing).toBe(true);
    expect(waiting.status).toBe("Transcribing…");
    expect(draft.value).toBe("already typed");
    voiceOptions.onTranscript("partially");
    dispatchVoice(ev.transcribeDone());
    expect(render().mic.transcribing).toBe(false);
    expect(draft.value).toBe("already partially typed");
  } finally {
    stateOverrides.clear();
    gesture = INITIAL;
  }
});

test("only live calls use Aurora; dictating uses ink instead", () => {
  const wash = () => {
    refs.length = 0;
    const tree = Composer({ sessionId: "s1", session: { state: "idle" } });
    return {
      aurora: descendants(tree).find((node) => node.type === ComposerAurora),
      voiceClass: tree.props.class.includes("is-voice"),
      firstChild: [].concat(tree.props.children).find(Boolean),
    };
  };
  try {
    let w = wash();
    expect(w.aurora).toBeUndefined();
    expect(w.voiceClass).toBe(false);

    dispatchVoice(ev.toggle());
    w = wash();
    expect(w.aurora).toBeUndefined();
    expect(w.voiceClass).toBe(false);
    gesture = INITIAL;

    for (const phase of ["starting", "connecting", "ending"]) {
      setState({ voiceCall: { sessionId: "s1", phase, active: true, passed: [], asks: 0, maxAsks: 5 } });
      expect(wash().aurora).toBeUndefined();
    }
    setState({ voiceCall: { sessionId: "s1", phase: "listening", active: true, passed: [], asks: 0, maxAsks: 5 } });
    w = wash();
    expect(w.aurora).toBeDefined();
    // The wash reads the call's own microphone (none in this test).
    expect(w.aurora.props.getStream()).toBe(null);
    // The wash is the slab's first child: the positioned content after it
    // paints above it (Composer.css).
    expect(w.firstChild.type).toBe(ComposerAurora);
    dispatchVoice(ev.toggle());
    expect(wash().aurora).toBeUndefined();
  } finally {
    gesture = INITIAL;
    setState({ voiceCall: null });
  }
});

// Picking a folder in the @ menu navigates into it; it must not call focus():
// on iOS a programmatic focus() raised the keyboard every time it was closed.
// The menu's mousedown preventDefault already keeps an open keyboard open.
// Picking a file still returns focus, as before.
function mentionPick(isDir) {
  const src = require("node:fs").readFileSync(new URL("./Composer.jsx", import.meta.url), "utf8");
  const slot = src.slice(0, src.indexOf("const [mentionGroups")).split("useState(").length - 1;
  refs.length = 0;
  stateCalls = 0;
  stateOverrides.clear();
  stateOverrides.set(slot, { files: [{ path: "src", is_dir: true }, { path: "a.go", is_dir: false }] });
  const tree = Composer({ sessionId: "s1", session: { state: "idle" } });
  stateOverrides.clear();
  const menu = descendants(tree).find((n) => typeof n.type === "function" && n.props?.onSelect);
  let focused = 0;
  const events = [];
  refs[0].current = {
    value: "@sr", selectionStart: 3, selectionEnd: 3, style: {}, scrollHeight: 24,
    focus() { focused += 1; }, dispatchEvent(e) { events.push(e.type); },
  };
  menu.props.onSelect(isDir ? { kind: "file", path: "src", is_dir: true } : { kind: "file", path: "a.go", is_dir: false });
  return { focused, textarea: refs[0].current, events };
}

test("navigating into a folder from the @ menu does not focus the textarea", () => {
  const r = mentionPick(true);
  expect(r.textarea.value).toBe("@src/");
  expect(r.events).toContain("input");
  expect(r.focused).toBe(0);
});

test("picking a file from the @ menu still returns focus to the textarea", () => {
  const r = mentionPick(false);
  expect(r.textarea.value).toBe("a.go ");
  expect(r.focused).toBe(1);
});

// The minutes of a call are a record the server saves in the conversation;
// they never reach this box. Driven through the REAL composer, its call
// button, the real call store and controller: only the network, socket and
// audio are doubles. Both an owner's conversation and an ordinary one, empty
// or with text typed before AND during the call.
test("a call's minutes never touch the composer: owner and ordinary sessions keep their text", async () => {
  const { __setVoiceCallDepsForTests } = await import("../../data/voice-call-session.js");
  const { loadDraft, saveDraft } = await import("../../data/composer-draft.js");
  const saved = new Map();
  const storage = {
    getItem: (k) => (saved.has(k) ? saved.get(k) : null),
    setItem: (k, v) => saved.set(k, String(v)),
    removeItem: (k) => saved.delete(k),
  };
  const hadStorage = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  const hadLocation = Object.getOwnPropertyDescriptor(globalThis, "location");
  Object.defineProperty(globalThis, "localStorage", { configurable: true, writable: true, value: storage });
  Object.defineProperty(globalThis, "location", { configurable: true, writable: true, value: { protocol: "https:", host: "moa.test" } });
  const flush = async () => { for (let i = 0; i < 12; i++) await Promise.resolve(); };
  const callButton = (tree) => descendants(tree).find((n) => n.type === "button" && String(n.props?.class || "").includes("zl-call"));
  try {
    for (const [sessionId, owned] of [["owner-session", true], ["ordinary-session", false]]) {
      for (const before of ["", "My unsent draft\n  keep the spacing 👋  "]) {
        const sockets = [];
        const requests = [];
        class FakeWS {
          constructor(url) { this.url = url; this.readyState = 0; this.sent = []; sockets.push(this); }
          send(d) { this.sent.push(d); }
          close() { this.readyState = 3; this.onclose?.(); }
        }
        const audio = { start: async () => {}, play() {}, interrupt() {}, stop() {}, setMuted() {} };
        __setVoiceCallDepsForTests({
          supported: true,
          WebSocket: FakeWS,
          createAudio: () => audio,
          fetch: async (url, init) => {
            requests.push(url);
            if (url.endsWith("/hangup")) return new Response(null, { status: 204 });
            return new Response(JSON.stringify({ call_id: "c1", provider: "chatgpt-plan", billing: { kind: "plan_unverified" }, ws_url: "/api/voice/calls/c1/ws" }), { status: 201 });
          },
        });
        setState({ owners: { ...store.get().owners, list: owned ? [{ id: "o1", name: "Infra", session_id: sessionId }] : [] } });
        if (before) saveDraft(sessionId, before, storage);
        const inputs = [];
        const textarea = {
          value: before, selectionStart: before.length, selectionEnd: before.length,
          style: {}, scrollHeight: 24, focus() {}, dispatchEvent(e) { inputs.push(e.type); },
        };
        refs.length = 0;
        let tree = Composer({ sessionId, session: { state: "idle" } });
        refs[0].current = textarea;
        expect(callButton(tree).props["aria-label"]).toBe("Call");
        callButton(tree).props.onClick();
        await flush();
        sockets[0].readyState = 1;
        sockets[0].onopen();
        await flush();
        sockets[0].onmessage({ data: JSON.stringify({ type: "state", state: "listening" }) });
        expect(store.get().voiceCall).toMatchObject({ sessionId, phase: "listening" });

        // The user types while on the call.
        textarea.value += " and more";
        refs.length = 0;
        tree = Composer({ sessionId, session: { state: "idle" } });
        refs[0].current = textarea;
        expect(callButton(tree).props["aria-label"]).toBe("End call");
        const ending = callButton(tree).props.onClick();
        sockets[0].onmessage?.({ data: JSON.stringify({
          type: "ended", reason: "hangup", minutes_saved: true,
          minutes: "Decided: keep the record in the conversation.", transcript_url: "/api/voice/calls/c1/transcript.md",
        }) });
        await ending;
        await flush();
        refs.length = 0;
        tree = Composer({ sessionId, session: { state: "idle" } });
        refs[0].current = textarea;

        expect(store.get().voiceCall.phase).toBe("ended");
        expect(textarea.value).toBe(`${before} and more`);
        expect(inputs).toEqual([]);
        expect(loadDraft(sessionId, storage)).toBe(before);
        expect(requests).toEqual(["/api/voice/calls", "/api/voice/calls/c1/hangup"]);
        expect(callButton(tree).props["aria-label"]).toBe("Call");
      }
    }
  } finally {
    __setVoiceCallDepsForTests(null);
    setState({ owners: { ...store.get().owners, list: [] } });
    if (hadStorage) Object.defineProperty(globalThis, "localStorage", hadStorage); else delete globalThis.localStorage;
    if (hadLocation) Object.defineProperty(globalThis, "location", hadLocation); else delete globalThis.location;
  }
});

// --- @owner / @session mentions ---------------------------------------------
// The draft's mentions live in the ref initialised to an array (the only one).
const draftMentionsRef = () => refs.find((r) => Array.isArray(r.current));
const infra = { label: "Infra", type: "owner", id: "o1", meta: { root: "/work/infra" } };
const fix = { label: "Fix login cookie", type: "session", id: "3f61a326c0e1aa", meta: { title: "Fix login cookie", state: "idle" } };

async function sendWith(value, mentions, session = { state: "idle" }) {
  refs.length = 0;
  sent.length = 0;
  sendResult = Promise.resolve();
  const tree = Composer({ sessionId: "s1", session });
  draftMentionsRef().current = mentions;
  refs[0].current = { value, style: {}, scrollHeight: 24 };
  descendants(tree).find((n) => n.type === "textarea").props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false,
    isComposing: false, preventDefault() {},
  });
  await Promise.resolve();
  await Promise.resolve();
  return sent[0];
}

test("a message with a live mention carries the block and the session ids", async () => {
  const args = await sendWith("ask @Infra and read @Fix login cookie", [infra, fix]);
  expect(args[1]).toContain("ask @Infra and read @Fix login cookie\n\n[Mentions · moa]\n");
  expect(args[1]).toContain("@Infra = owner/o1 · project infra (/work/infra) · only the project's owner can send it tasks");
  expect(args[1]).toContain("read it with read_session session_id=3f61a326c0e1aa");
  expect(args[3]).toEqual({ sessionMentions: ["3f61a326c0e1aa"] });
});

test("an owner conversation names its own tools in the block", async () => {
  const args = await sendWith("ask @Infra", [infra], { state: "idle", kind: "owner" });
  expect(args[1]).toContain("send it tasks with tasks send to=o1");
});

test("a hand-edited mention is dropped: no block and the same call as before", async () => {
  const args = await sendWith("ask @Infrax", [infra]);
  expect(args).toEqual(["s1", "ask @Infrax", []]);
});

test("Backspace right after a complete mention removes it whole", () => {
  refs.length = 0;
  const tree = Composer({ sessionId: "s1", session: { state: "idle" } });
  draftMentionsRef().current = [infra];
  const events = [];
  refs[0].current = {
    value: "ask @Infra", selectionStart: 10, selectionEnd: 10, style: {}, scrollHeight: 24,
    dispatchEvent(e) { events.push(e.type); },
  };
  let prevented = false;
  descendants(tree).find((n) => n.type === "textarea").props.onKeyDown({
    key: "Backspace", isComposing: false, preventDefault() { prevented = true; },
  });
  expect(prevented).toBe(true);
  expect(refs[0].current.value).toBe("ask ");
  expect(refs[0].current.selectionStart).toBe(4);
  expect(events).toContain("input");
});

test("Backspace elsewhere is left to the browser", () => {
  refs.length = 0;
  const tree = Composer({ sessionId: "s1", session: { state: "idle" } });
  draftMentionsRef().current = [infra];
  refs[0].current = { value: "ask @Infra", selectionStart: 8, selectionEnd: 8, style: {}, scrollHeight: 24 };
  let prevented = false;
  descendants(tree).find((n) => n.type === "textarea").props.onKeyDown({
    key: "Backspace", isComposing: false, preventDefault() { prevented = true; },
  });
  expect(prevented).toBe(false);
  expect(refs[0].current.value).toBe("ask @Infra");
});

test("picking an owner keeps the @, adds the label and a space, and never focuses", () => {
  const src = require("node:fs").readFileSync(new URL("./Composer.jsx", import.meta.url), "utf8");
  const slot = src.slice(0, src.indexOf("const [mentionGroups")).split("useState(").length - 1;
  refs.length = 0;
  stateCalls = 0;
  stateOverrides.clear();
  stateOverrides.set(slot, { owners: [{ kind: "owner", id: "o1", label: "Infra", root: "/work/infra", owner: { id: "o1" } }] });
  const tree = Composer({ sessionId: "s1", session: { state: "idle" } });
  stateOverrides.clear();
  const menu = descendants(tree).find((n) => typeof n.type === "function" && n.props?.onSelect);
  let focused = 0;
  const events = [];
  refs[0].current = {
    value: "ask @in", selectionStart: 7, selectionEnd: 7, style: {}, scrollHeight: 24,
    focus() { focused += 1; }, dispatchEvent(e) { events.push(e.type); },
  };
  menu.props.onSelect({ kind: "owner", id: "o1", label: "Infra", root: "/work/infra", owner: { id: "o1" } });
  expect(refs[0].current.value).toBe("ask @Infra ");
  expect(refs[0].current.selectionStart).toBe(11);
  expect(focused).toBe(0);
  expect(events).toContain("input");
  expect(draftMentionsRef().current).toEqual([
    { label: "Infra", type: "owner", id: "o1", meta: { root: "/work/infra" } },
  ]);
});

// ── Redirect now ──────────────────────────────────────────────────────────
// A message sent while the agent works only QUEUES; ⌘/Ctrl+Enter is the
// explicit "redirect now". The flag rides the same send path (and the same
// anti-double-send reducer) as every other send.
async function keySend(session, key, text = "change course") {
  refs.length = 0;
  sent.length = 0;
  const tree = Composer({ sessionId: "s1", session });
  const textarea = descendants(tree).find((n) => n.type === "textarea");
  refs[0].current = { value: text, style: {}, scrollHeight: 24 };
  let prevented = false;
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false, ctrlKey: false,
    isComposing: false, preventDefault() { prevented = true; }, ...key,
  });
  await Promise.resolve();
  await Promise.resolve();
  return { sent: [...sent], prevented };
}

test("⌘+Enter and Ctrl+Enter redirect while the agent works", async () => {
  for (const key of [{ metaKey: true }, { ctrlKey: true }]) {
    const r = await keySend({ state: "running" }, key);
    expect(r.prevented).toBe(true);
    expect(r.sent).toEqual([["s1", "change course", [], { redirect: true }]]);
  }
});

test("Enter and Alt+Enter only queue: no redirect flag in the call", async () => {
  expect((await keySend({ state: "running" }, {})).sent).toEqual([["s1", "change course", []]]);
  expect((await keySend({ state: "running" }, { altKey: true })).sent).toEqual([["s1", "change course", []]]);
  // AltGr reports Ctrl+Alt on Windows: it must not be mistaken for a redirect.
  expect((await keySend({ state: "running" }, { altKey: true, ctrlKey: true })).sent).toEqual([["s1", "change course", []]]);
});

test("⌘+Enter on an idle session is a plain send", async () => {
  expect((await keySend({ state: "idle" }, { metaKey: true })).sent).toEqual([["s1", "change course", []]]);
});

test("a redirect does not leak into the next send, and never touches commands or shell escapes", async () => {
  expect((await keySend({ state: "running" }, { metaKey: true })).sent).toHaveLength(1);
  expect((await keySend({ state: "running" }, {})).sent).toEqual([["s1", "change course", []]]);
  // A !shell escape is executed, never sent to the agent, redirect or not.
  expect((await keySend({ state: "running" }, { metaKey: true }, "!ls")).sent).toEqual([]);
});

test("redirect composes with session mentions in one options object", async () => {
  // The existing mention suite seeds drafts through refs; here only the shape of
  // the options matters, so it is read from the source of the call.
  const source = await Bun.file(new URL("./Composer.jsx", import.meta.url)).text();
  expect(source).toMatch(/\.\.\.\(sessionIds\.length > 0 \? \{ sessionMentions: sessionIds \} : \{\}\)/);
  expect(source).toMatch(/\.\.\.\(redirect \? \{ redirect: true \} : \{\}\)/);
});

function composerWithText(session) {
  const src = require("node:fs").readFileSync(new URL("./Composer.jsx", import.meta.url), "utf8");
  const slot = src.slice(0, src.indexOf("const [hasText")).split("useState(").length - 1;
  refs.length = 0;
  stateCalls = 0;
  stateOverrides.clear();
  stateOverrides.set(slot, true);
  const tree = Composer({ sessionId: "s1", session });
  stateOverrides.clear();
  return tree;
}

test("while busy the hint and the Send button say queue and redirect, not steer", () => {
  const tree = composerWithText({ state: "running" });
  const nodes = descendants(tree);
  const hint = nodes.find((n) => n.props?.class === "steer-hint");
  expect(hint.props.children).toMatch(/^⏎ queue · (⌘⏎|Ctrl\+⏎) redirect now$/);
  const send = nodes.find((n) => String(n.props?.class || "").split(/\s+/).includes("zl-send"));
  expect(send.props["aria-label"]).toBe("Send — queues for the next step");
  expect(send.props.title).toBe("Send — queues for the next step");
});

test("the composer offers no redirect button: the marker and the key carry it", () => {
  const nodes = descendants(composerWithText({ state: "running" }));
  expect(nodes.some((n) => /redirect/i.test(String(n.props?.class || "")))).toBe(false);
});

// ── A subagent's steer box ───────────────────────────────────────────────
// Its child is always working, so it behaves like the busy main composer: ⏎
// queues, ⌘/Ctrl+Enter redirects, the hint says so, and Alt+↑ brings back the
// CHILD's queue (data/subagent-queue.test.js covers where the text lands).
async function steerKeySend(key) {
  refs.length = 0;
  steered.length = 0;
  steerResult = { queued: true };
  const tree = Composer({ sessionId: "s1", session: { state: "idle" }, steer: { jobId: "sa-1", name: "child" } });
  const textarea = descendants(tree).find((n) => n.type === "textarea");
  refs[0].current = { value: "change course", style: {}, scrollHeight: 24 };
  textarea.props.onKeyDown({
    key: "Enter", shiftKey: false, altKey: false, metaKey: false, ctrlKey: false,
    isComposing: false, preventDefault() {}, ...key,
  });
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  return [...steered];
}

test("in a subagent box ⌘/Ctrl+Enter redirects the child and Enter queues", async () => {
  for (const key of [{ metaKey: true }, { ctrlKey: true }]) {
    expect(await steerKeySend(key)).toEqual([["s1", "sa-1", "change course", { redirect: true }]]);
  }
  expect(await steerKeySend({})).toEqual([["s1", "sa-1", "change course", { redirect: false }]]);
  expect(await steerKeySend({ altKey: true })).toEqual([["s1", "sa-1", "change course", { redirect: false }]]);
});

test("a subagent box shows the queue/redirect hint even while the parent is idle", () => {
  const src = require("node:fs").readFileSync(new URL("./Composer.jsx", import.meta.url), "utf8");
  const slot = src.slice(0, src.indexOf("const [hasText")).split("useState(").length - 1;
  refs.length = 0;
  stateCalls = 0;
  stateOverrides.clear();
  stateOverrides.set(slot, true);
  const tree = Composer({ sessionId: "s1", session: { state: "idle" }, steer: { jobId: "sa-1", name: "child" } });
  stateOverrides.clear();
  const nodes = descendants(tree);
  expect(nodes.find((n) => n.props?.class === "steer-hint").props.children).toMatch(/^⏎ queue · (⌘⏎|Ctrl\+⏎) redirect now$/);
  const send = nodes.find((n) => String(n.props?.class || "").split(/\s+/).includes("zl-send"));
  expect(send.props["aria-label"]).toBe("Send — queues for the next step");
});

test("Alt+\u2191 in a subagent box recalls the child's queue, not the parent's", async () => {
  refs.length = 0;
  recalled.length = 0;
  setState({
    sessions: {
      ...store.get().sessions,
      sq: { id: "sq", pendingSteers: [{ id: "p", text: "parent" }], subagents: { J1: { jobId: "J1", status: "running", pendingSteers: [{ id: "c", text: "child" }] } } },
    },
  });
  const tree = Composer({ sessionId: "sq", session: store.get().sessions.sq, steer: { jobId: "J1", name: "child" } });
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = { value: "", style: {}, scrollHeight: 24, focus() {}, dispatchEvent() {} };
  let prevented = false;
  textarea.props.onKeyDown({
    key: "ArrowUp", altKey: true, shiftKey: false, metaKey: false,
    isComposing: false, preventDefault() { prevented = true; },
  });
  expect(prevented).toBe(true);
  expect(recalled).toEqual(["sq/J1"]);
});

test("a subagent box takes only the drops addressed to it", async () => {
  const source = await Bun.file(new URL("./Composer.jsx", import.meta.url)).text();
  expect(source).toMatch(/const dropKey = sessionId && steerJobId \? subagentComposerKey\(sessionId, steerJobId\) : sessionId;/);
  expect(source).toMatch(/consumeComposerDrop\(dropKey\)/);
});

// handlePaste: long text is diverted into a document, everything else pastes
// inline untouched. (The chip itself is state; the pure parts are covered in
// pasted-text.test.js.)
function pasteInto(props, text, files = []) {
  refs.length = 0;
  stateCalls = 0;
  const tree = Composer({ sessionId: "s1", session: { state: "idle" }, ...props });
  const textarea = descendants(tree).find((node) => node.type === "textarea");
  refs[0].current = { value: "", selectionStart: 0, selectionEnd: 0, style: {}, scrollHeight: 24 };
  let prevented = false;
  textarea.props.onPaste({
    preventDefault() { prevented = true; },
    clipboardData: { files, getData: () => text },
  });
  return prevented;
}

test("a short paste goes inline; a long one (chars or lines) becomes a document", () => {
  expect(pasteInto({}, "just a sentence")).toBe(false);
  expect(pasteInto({}, "x".repeat(1999))).toBe(false);
  expect(pasteInto({}, "x".repeat(2000))).toBe(true);
  expect(pasteInto({}, Array(30).fill("line").join("\n"))).toBe(true);
});

test("a steer box keeps long pastes inline: it sends no attachments", () => {
  expect(pasteInto({ steer: { jobId: "J1", name: "child" }, compact: true, session: { state: "running" } }, "x".repeat(5000))).toBe(false);
});

test("a full message (MAX_ATTACHMENTS) keeps the long paste inline, text intact", () => {
  const src = require("node:fs").readFileSync(new URL("./Composer.jsx", import.meta.url), "utf8");
  const slot = src.slice(0, src.indexOf("const [attachments")).split("useState(").length - 1;
  stateOverrides.set(slot, Array.from({ length: 8 }, (_, i) => ({ name: `f${i}.txt`, size: 1, mime: "text/plain", data: "" })));
  try {
    expect(pasteInto({}, "x".repeat(5000))).toBe(false);
  } finally {
    stateOverrides.delete(slot);
  }
});

test("a pasted /secret command is never turned into a file", () => {
  expect(pasteInto({}, "/secret set KEY " + "x".repeat(3000))).toBe(false);
});

test("the phone's + sheet offers Paste as file, but a steer box does not", () => {
  const sheet = (props) => descendants(Composer({ sessionId: "s1", session: { state: "idle" }, compact: true, plusActions: [{ id: "p", icon: () => null, label: "Live preview", onClick() {} }], ...props }))
    .find((node) => node.type?.name === "PlusSheet");
  expect(sheet({}).props.actions.map((a) => a.label)).toEqual(["Attach files", "Paste as file", "Live preview"]);
  expect(sheet({ steer: { jobId: "J", name: "c" } }).props.actions.map((a) => a.label)).toEqual(["Attach files", "Live preview"]);
});

// The useState slot (by call order) a Composer declares `name` in, so a test
// can pin it the way the dictation test pins canTranscribe.
function stateSlot(name) {
  const src = require("node:fs").readFileSync(new URL("./Composer.jsx", import.meta.url), "utf8");
  // useStore holds a useState of its own.
  const head = src.slice(src.indexOf("export function Composer("), src.indexOf(`const [${name},`));
  return head.split("useState(").length - 1 + head.split("useStore(").length - 1;
}

function dictating({ steer = null, value = "Contexto: PR 482.", caret = value.length, overrides = {} } = {}) {
  const draft = {
    value, selectionStart: caret, selectionEnd: caret, style: {}, scrollHeight: 24,
    events: 0, focus() {}, dispatchEvent() { this.events++; },
  };
  function render() {
    refs.length = stateCalls = 0;
    stateOverrides.clear();
    stateOverrides.set(stateSlot("canTranscribe"), true);
    for (const [name, v] of Object.entries(overrides)) stateOverrides.set(stateSlot(name), v);
    const nodes = descendants(Composer({ sessionId: "s1", session: { state: "idle" }, steer }));
    refs[0].current = draft;
    return {
      nodes,
      strip: nodes.find(n => n.type === DictationStrip)?.props,
      live: nodes.find(n => n.type === LiveDraft)?.props,
      field: nodes.find(n => typeof n.props?.class === "string" && n.props.class.startsWith("zl-composer-field")),
      textarea: nodes.find(n => n.type === "textarea"),
      status: nodes.find(n => n.props?.class === "zl-dictation-status").props.children,
      spring: nodes.find(n => n.props?.class === "zl-transcribing").props.children,
    };
  }
  return { draft, render };
}

test("the strip offers ✕, ✓ and ↑: ✓ transcribes into the box, ↑ sends the recording", async () => {
  voiceSent.length = 0;
  try {
    const { draft, render } = dictating();
    render().nodes.find(n => n.type === MicButton).props.voice.handlers.onClick();
    const strip = render().strip;
    expect(strip.onCancel).toBeFunction();
    expect(strip.onConfirm).toBeFunction();
    expect(strip.onSend).toBeFunction();

    // ✓: a plain stop, the transcript lands in the box.
    strip.onConfirm();
    expect(gesture.phase).toBe("transcribing");
    expect(voiceSent).toHaveLength(0);
    dispatchVoice(ev.transcribeDone());

    // ↑: the audio goes to the server with the draft around the caret, and the
    // box empties at once instead of waiting for the transcription.
    render().nodes.find(n => n.type === MicButton).props.voice.handlers.onClick();
    const live = render();
    voiceOptions.onRecordingStart(draft);
    live.strip.onSend();
    expect(gesture.phase).toBe("transcribing");
    const pending = voiceOptions.onAudio({ blob: { size: 900 }, filename: "recording.mp4" });
    expect(draft.value).toBe("");
    expect(voiceSent).toHaveLength(1);
    const [sid, payload] = voiceSent[0];
    expect(sid).toBe("s1");
    expect(payload).toMatchObject({ audio: { size: 900 }, filename: "recording.mp4", before: "Contexto: PR 482.", after: "" });
    await pending;
    expect(draft.value).toBe("");
    dispatchVoice(ev.transcribeDone());

    // ✕ throws the recording away and leaves the draft as it was.
    draft.value = "kept";
    render().nodes.find(n => n.type === MicButton).props.voice.handlers.onClick();
    render().strip.onCancel();
    expect(gesture.phase).toBe("idle");
    expect(draft.value).toBe("kept");
    expect(voiceSent).toHaveLength(1);
  } finally {
    stateOverrides.clear();
    gesture = INITIAL;
  }
});

test("↑ keeps the transcript's place between the text around the caret", async () => {
  voiceSent.length = 0;
  try {
    const { draft, render } = dictating({ value: "antes después", caret: 5 });
    render().nodes.find(n => n.type === MicButton).props.voice.handlers.onClick();
    render();
    voiceOptions.onRecordingStart(draft);
    await voiceOptions.onAudio({ blob: { size: 900 }, filename: "recording.webm" });
    expect(voiceSent[0][1]).toMatchObject({ before: "antes", after: " después" });
  } finally {
    stateOverrides.clear();
    gesture = INITIAL;
  }
});

test("a voice message that fails puts the draft back and says so", async () => {
  voiceSent.length = 0;
  voiceSendError = Object.assign(new Error("No speech detected. Try again a bit closer to the mic."), { status: 422 });
  try {
    const { draft, render } = dictating();
    render().nodes.find(n => n.type === MicButton).props.voice.handlers.onClick();
    render();
    voiceOptions.onRecordingStart(draft);
    await voiceOptions.onAudio({ blob: { size: 900 }, filename: "recording.webm" });
    expect(draft.value).toBe("Contexto: PR 482.");
    const toast = getToasts().at(-1);
    expect(toast.title).toBe("Voice message not sent");
    expect(toast.detail).toContain("No speech detected");
  } finally {
    voiceSendError = null;
    stateOverrides.clear();
    gesture = INITIAL;
  }
});

test("while a voice message is on its way the composer says it is transcribing and sending", () => {
  try {
    const { render } = dictating({ overrides: { voiceSending: { s1: 1 } } });
    const view = render();
    expect(view.status).toBe("Transcribing & sending…");
    expect(view.spring).toBe("Transcribing & sending…");
    const other = dictating({ overrides: { voiceSending: { s2: 1 } } }).render();
    expect(other.status).toBe("");
  } finally {
    stateOverrides.clear();
  }
});

test("a steer box dictates into itself only; a /command draft turns ↑ into ✓", () => {
  voiceSent.length = 0;
  try {
    const steerBox = dictating({ steer: { jobId: "J1", name: "child" } });
    steerBox.render().nodes.find(n => n.type === MicButton).props.voice.handlers.onClick();
    expect(steerBox.render().strip.onSend).toBeUndefined();
    gesture = INITIAL;

    const command = dictating({ value: "/goal " });
    command.render().nodes.find(n => n.type === MicButton).props.voice.handlers.onClick();
    command.render().strip.onSend();
    expect(gesture.phase).toBe("transcribing");
    // A plain stop: no audio is handed over, so nothing is sent as a message.
    expect(voiceSent).toHaveLength(0);
  } finally {
    stateOverrides.clear();
    gesture = INITIAL;
  }
});

test("the live preview covers the field without the old label, and the final text replaces it", () => {
  try {
    const { draft, render } = dictating({ overrides: { livePreview: "revisa el login" } });
    expect(voiceOptions.preview).toBe(false);
    render().nodes.find(n => n.type === MicButton).props.voice.handlers.onClick();
    const live = render();
    expect(live.live.text).toBe("revisa el login");
    expect(live.field.props.class).toBe("zl-composer-field is-live");
    expect(live.textarea.props.readOnly).toBe(true);
    const src = require("node:fs").readFileSync(new URL("./Composer.jsx", import.meta.url), "utf8")
      + require("node:fs").readFileSync(new URL("./DictationStrip.jsx", import.meta.url), "utf8");
    expect(src).not.toMatch(/provisional<|Live ·/);
    // The preview never enters the textarea: the final transcript lands once,
    // after the draft that was there.
    voiceOptions.onRecordingStart(draft);
    voiceOptions.onTranscript("revisa el login en Safari.");
    expect(draft.value).toBe("Contexto: PR 482. revisa el login en Safari.");
    dispatchVoice(ev.transcribeDone());
    stateOverrides.clear();
    gesture = INITIAL;
    expect(dictating({ overrides: { livePreview: "stale" } }).render().live).toBeUndefined();
  } finally {
    stateOverrides.clear();
    gesture = INITIAL;
  }
});

test("live preview is asked for only where the server says it is free", () => {
  try {
    dictating({ overrides: { canTranscribeLive: true } }).render();
    expect(voiceOptions.preview).toBe(true);
    expect(voiceOptions.onPreview).toBeFunction();
    dictating().render();
    expect(voiceOptions.preview).toBe(false);
  } finally {
    stateOverrides.clear();
  }
});

test("LiveDraft shows the draft around the provisional words, with a cursor", () => {
  const tree = LiveDraft({ anchor: { value: "antes después", start: 5, end: 5 }, text: "hola" });
  const flat = tree.props.children.flat();
  expect(flat.filter(c => typeof c === "string").join("")).toBe("antes  después");
  expect(flat.find(c => c?.props?.class === "zl-live-text").props.children).toBe("hola");
  expect(flat.some(c => c?.props?.class === "zl-live-caret")).toBe(true);
  expect(tree.props["aria-hidden"]).toBe("true");
});
