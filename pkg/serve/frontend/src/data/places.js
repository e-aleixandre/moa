// places.js — the sidebar's destinations: For you, Events, Tasks, Settings and
// each conversation. Only the three below are views; Events is held in the
// `inboxOpen` flag.

import { setState, store } from './store.js';

export const PLACE_VIEWS = ['foryou', 'tasks', 'settings'];

// isPlaceView: the views that are places. Events is a place too but lives in
// the `inboxOpen` flag (a toast and a push open it without knowing the view).
export function isPlaceView(view) {
  return PLACE_VIEWS.includes(view);
}

// setPlaceSub: a place that has a page open (a task, a Settings group) owns the
// left edge for going back; at its root the edge opens the drawer.
export function setPlaceSub(open) {
  if (store.get().placeSub !== open) setState({ placeSub: open });
}
