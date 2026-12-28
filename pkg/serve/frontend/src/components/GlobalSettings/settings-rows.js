// Pure model for the settings sheet's SHAPE: which rows there are, what each
// one says on its right, and which of them push a page.
//
// Kept out of the component because that shape is the thing the migration
// decided and the thing a later change is most likely to break by accident. A
// test can state "a choice between several is a row with a caret and a page
// behind it" without a DOM.

// The identity hues, from the catalogue (zones-lab.jsx:44). Deliberately none
// of them peach: that one means "you wrote this" and may not be spent on
// decoration. The same six the project monogram uses (util/format.js:424),
// restated here rather than imported because that module keeps them private
// to the monogram and exporting them would make an internal a contract.
const HUES = [210, 265, 170, 320, 40, 190];

// The pages this sheet can push. A row whose value is a choice between several
// options opens one of these; everything else is settled on the row itself
// (a switch) or on the page it already has (the number field lives on the
// compaction page, beside the choice that makes it relevant).
export const SETTINGS_PAGES = {
  "providers-models": "Providers & Models",
  conversations: "Conversations",
  "voice-devices": "Voice & Devices",
  about: "About moa",
  "compact-at": "Compact at",
  "compact-strategy": "Before compacting",
  "compact-model": "Summarize with",
  "subagent-models": "Subagent models",
  "dreaming-reader": "Read with",
  "dreaming-organizer": "Organize with",
  "saved-secrets": "Saved passwords",
  "voice-model": "Requests run on",
  calls: "Calls",
  "owner-calls": "Calls from owners",
  "this-device": "This device",
  "paired-devices": "Paired devices",
  "connected-apps": "Connected apps",
  "app-alerts": "Alerts to apps",
};

// The four groups of the root, in order. Everything else in SETTINGS_PAGES is
// a page inside one of them: GROUP_OF says which, so the desktop's column keeps
// the group lit while one of its pages is open.
export const SETTINGS_GROUPS = ["providers-models", "conversations", "voice-devices", "about"];

export const GROUP_OF = {
  "compact-at": "conversations",
  "compact-strategy": "conversations",
  "compact-model": "providers-models",
  "subagent-models": "providers-models",
  "dreaming-reader": "providers-models",
  "dreaming-organizer": "providers-models",
  "voice-model": "providers-models",
  calls: "voice-devices",
  "owner-calls": "voice-devices",
  "this-device": "voice-devices",
  "paired-devices": "voice-devices",
  "connected-apps": "voice-devices",
  "app-alerts": "voice-devices",
  "saved-secrets": "voice-devices",
};

// The few pages that open from another page rather than from their group.
const PAGE_PARENT = { "saved-secrets": "this-device" };

// ancestorsOf — the pages between the root and this one, outermost first: what
// ‹ walks back through when Settings opens straight on it.
export function ancestorsOf(page) {
  return [GROUP_OF[page], PAGE_PARENT[page]].filter(Boolean);
}

export function isGroup(page) {
  return SETTINGS_GROUPS.includes(page);
}

// providerHue — the catalogue's identity hue (zones-lab.jsx:46), so a provider
// is the same colour here as its monogram is in the list. Exported for the
// component; kept here so the two never derive it differently.
export function providerHue(name) {
  let h = 0;
  const text = String(name || "");
  for (let i = 0; i < text.length; i++) h = (h * 31 + text.charCodeAt(i)) >>> 0;
  return HUES[h % HUES.length];
}

// compactAtValue — what the "Compact at" row shows on its right.
//
// The row states the THRESHOLD, not the mode: "Automatic" would name the
// setting back at itself, while "350k" is the answer to the question the row
// asks. Automatic has no number, so it says the word.
export function compactAtValue(tokens, loaded) {
  if (!loaded) return null;
  return tokens > 0 ? `${Math.round(tokens / 1000)}k` : "Automatic";
}

// strategyValue / STRATEGY_OPTIONS — what the agent gets before an automatic
// compaction. Order is by how much it intervenes.
export const STRATEGY_OPTIONS = [
  { value: "plain", label: "None", desc: "Summarize with no warning." },
  { value: "notify", label: "Warn", desc: "Warn the agent as the limit approaches, so it can save unfinished work first. Free." },
  { value: "prepare", label: "Prepare", desc: "Give the agent a full turn to write things down before summarizing. Costs a request." },
];

export function strategyValue(strategy, loaded) {
  if (!loaded) return null;
  const match = STRATEGY_OPTIONS.find((option) => option.value === strategy);
  return match ? match.label : strategy;
}

// subagentValue — the allowlist, as one word plus a count when it is limited.
// A non-empty policy may match zero models in the current catalog.
export function subagentValue({ allowed, models, loaded, scope }) {
  if (!loaded) return null;
  if (scope === "all") return "All";
  return `${allowed.length} of ${models.length}`;
}

// thisDeviceReading — how this device reaches you, for its row: push first,
// because it is the one that works with moa closed.
export function thisDeviceReading(push, sound) {
  if (push === "subscribed") return { value: "Notifications on", tone: "ok" };
  if (push === "denied") return { value: "Blocked", tone: "warn" };
  return sound ? { value: "Sound only", tone: "ok" } : { value: "Silent", tone: "muted" };
}
