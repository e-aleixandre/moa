// settings-view.js — Settings is a PLACE like For you and Tasks (?view=settings):
// the desktop's middle zone, a full-screen screen on the phone. Leaving it
// goes back to whichever view it was opened from.

import { navigate } from './router.js';
import { store, setState } from './store.js';

let from = null;

// openSettingsView opens Settings. `focus` is a request to land on Providers
// with one provider in focus (data/providers.js): { seq, provider,
// returnSessionId, root }. Without one it opens on the root page.
export function openSettingsView(focus = null) {
  const state = store.get();
  const next = focus && !focus.root ? focus : null;
  if (state.view === 'settings') {
    if (state.settingsFocus !== next) setState({ settingsFocus: next });
    return;
  }
  from = state.view;
  setState({ inboxOpen: false, settingsFocus: next });
  navigate('settings');
}

// forgetSettingsOrigin: see forgetTasksOrigin.
export function forgetSettingsOrigin() { from = null; }

export function closeSettingsView() {
  if (store.get().view !== 'settings') return;
  const back = from === 'settings' ? null : from;
  from = null;
  setState({ settingsFocus: null });
  navigate(back);
}

export function toggleSettingsView() {
  if (store.get().view === 'settings') closeSettingsView();
  else openSettingsView();
}
