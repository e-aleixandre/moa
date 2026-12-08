import { afterEach, beforeEach, expect, test } from "bun:test";
import { setState, store } from "./store.js";
import { closeInbox, openInbox, toggleInbox } from "./events.js";
import { closeSettingsView, openSettingsView, toggleSettingsView } from "./settings-view.js";
import { openTasksView } from "./tasks-view.js";
import { openForYouView } from "./for-you.js";
import { leavePlaces, openSession } from "./tile-actions.js";

// The sidebar's destinations are places: one at a time, and choosing a
// conversation gives the screen back.
beforeEach(() => setState({ view: null, inboxOpen: false, settingsFocus: null, sessions: { a: { id: "a", state: "idle", messages: [] } }, isMobile: true }));
afterEach(() => { leavePlaces(); closeInbox(); });

test("Settings opens as a view and Esc/back returns to where it came from", () => {
  openSettingsView();
  expect(store.get().view).toBe("settings");
  closeSettingsView();
  expect(store.get().view).toBe(null);
  setState({ view: "grid" });
  toggleSettingsView();
  expect(store.get().view).toBe("settings");
  toggleSettingsView();
  expect(store.get().view).toBe("grid");
});

test("a provider request opens Settings with its focus, and a root request clears it", () => {
  const request = { seq: 1, provider: "xai", returnSessionId: "a" };
  openSettingsView(request);
  expect(store.get().settingsFocus).toBe(request);
  openSettingsView({ seq: 2, root: true });
  expect(store.get().settingsFocus).toBe(null);
  closeSettingsView();
  expect(store.get().settingsFocus).toBe(null);
});

test("opening one place replaces another, Events included", () => {
  openTasksView();
  openInbox();
  expect(store.get().view).toBe(null);
  expect(store.get().inboxOpen).toBe(true);
  openSettingsView();
  expect(store.get().inboxOpen).toBe(false);
  expect(store.get().view).toBe("settings");
  openForYouView();
  expect(store.get().view).toBe("foryou");
  toggleInbox();
  expect(store.get().inboxOpen).toBe(true);
  expect(store.get().view).toBe(null);
  toggleInbox();
  expect(store.get().inboxOpen).toBe(false);
});

test("choosing a conversation leaves whichever place is open", () => {
  for (const open of [openSettingsView, openTasksView, openForYouView, openInbox]) {
    open();
    expect(openSession("a")).toBe(true);
    expect(store.get().view).toBe(null);
    expect(store.get().inboxOpen).toBe(false);
  }
});

test("choosing a conversation lands on it even when the place was opened from another place", () => {
  openTasksView();
  openSettingsView();
  openSession("a");
  expect(store.get().view).toBe(null);
});
