// artifacts-compose.js — the "ask the agent" exits of the Artifacts drawer.
// Both close the drawer and land the owner in the composer of the conversation
// that owns it; they never send anything: what to send is the owner's call.

import { store, setState } from './store.js';
import { closeArtifacts } from './artifacts.js';

// askForFile — empty collection: just put the cursor in the composer.
export function askForFile() {
  closeArtifacts();
  // The drawer is modal on a phone (the app behind is inert) and restores
  // focus to its trigger on close; focus the composer after both have run.
  setTimeout(() => {
    const boxes = Array.from(document.querySelectorAll('textarea.zl-ta'));
    (boxes.find((el) => el.offsetParent !== null) || boxes[0])?.focus();
  }, 60);
}

// askToResend — a moved source: leave the request in the draft through the
// composer's own handoff (composerDrops), which appends to what is typed.
export function askToResend(name) {
  const sessionId = store.get().artifacts?.ownerSessionId;
  closeArtifacts();
  if (!sessionId) return;
  setState((state) => ({
    composerDrops: {
      ...state.composerDrops,
      [sessionId]: { text: `Please send me ${name} again.`, focus: true },
    },
  }));
}
