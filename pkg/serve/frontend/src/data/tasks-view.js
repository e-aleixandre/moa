// tasks-view.js — the Tasks view is a VIEW like the grid (?view=tasks): the
// desktop's middle zone, a full-screen push on the phone. Leaving it goes
// back to whichever view it was opened from.

import { navigate } from './router.js';
import { store, setState } from './store.js';
import { setTasksSession } from './tasks.js';

let from = null;
let onBack = null;

// openTasksView opens every task, or with { sessionId } only that session's
// (the status line's Tasks item). `back` runs when the view is left again,
// for a caller that closed itself to open it (For you's sheet reopens).
export function openTasksView({ sessionId = null, back = null } = {}) {
  setTasksSession(sessionId);
  onBack = back;
  const view = store.get().view;
  if (view === 'tasks') return;
  from = view;
  if (store.get().inboxOpen) setState({ inboxOpen: false });
  navigate('tasks');
}

// forgetTasksOrigin: the next close lands on the conversation, not on the view
// Tasks was opened from (a conversation was chosen meanwhile).
export function forgetTasksOrigin() { from = null; }

export function closeTasksView() {
  if (store.get().view !== 'tasks') return;
  setTasksSession(null);
  const back = from === 'tasks' ? null : from;
  from = null;
  navigate(back);
  const reopen = onBack;
  onBack = null;
  reopen?.();
}

export function toggleTasksView() {
  if (store.get().view === 'tasks') closeTasksView();
  else openTasksView();
}
