// event-hooks.js — the Events hooks on the client: the list, its changes and
// the one screen that manages them (a page of Events; `hooksAt` says where it
// opens). The secret never enters the store: copying a URL asks for it and
// hands it straight to the clipboard.

import { api } from './api.js';
import { store, setState } from './store.js';
import { openInbox } from './events.js';
import { addToast } from './notifications.js';
import { copyToClipboard } from './util/format.js';

const PATH = '/api/event-hooks';

export function hooksSlice(state) {
  return state.eventHooks;
}

function accept(payload) {
  setState({
    eventHooks: {
      loaded: true,
      error: null,
      publicUrl: payload?.public_url || '',
      hooks: Array.isArray(payload?.hooks) ? payload.hooks : [],
    },
  });
  return payload;
}

export async function loadEventHooks() {
  try {
    accept(await api('GET', PATH, undefined, { cache: 'no-store' }));
  } catch (e) {
    setState({ eventHooks: { ...hooksSlice(store.get()), error: reasonOf(e) } });
  }
}

// openEventHooks opens Events on its Hooks page; `at` goes one page further:
// { page: "hook" | "target", name } or { page: "new" }.
export function openEventHooks(at = null) {
  openInbox();
  setState({ hooksAt: at || { page: 'list' } });
}

export function closeEventHooks() {
  setState({ hooksAt: null });
}

// reasonOf is the server's sentence without the status code in front.
export function reasonOf(e) {
  const text = String(e?.message || e || '').replace(/^\d{3}:\s*/, '').trim();
  return text ? text[0].toUpperCase() + text.slice(1) : '';
}

// change runs one request over the hook as the user sees it. The server
// refuses it when the hook is no longer that one; the list is then read again
// so that the second try is over what is really there.
async function change(title, run) {
  try {
    return accept(await run());
  } catch (e) {
    addToast({ title, detail: reasonOf(e), type: 'error' });
    if (e?.status === 409 || e?.status === 404) await loadEventHooks();
    throw e;
  }
}

const at = (hook) => `${PATH}/${encodeURIComponent(hook.name)}`;

export function createEventHook(draft) {
  return change('Could not add the hook', () => api('POST', PATH, draft));
}

export function saveEventHook(hook, patch) {
  return change(`Could not change ${hook.name}`, () => api('PATCH', at(hook), { revision: hook.revision, ...patch }));
}

export function deleteEventHook(hook) {
  return change(`Could not delete ${hook.name}`, () => api('DELETE', `${at(hook)}?revision=${encodeURIComponent(hook.revision)}`));
}

export function renewEventHookSecret(hook) {
  return change(`Could not replace the URL of ${hook.name}`, () => api('POST', `${at(hook)}/rotate`, { revision: hook.revision }));
}

export function savePublicUrl(url) {
  return change('Could not save the address', () => api('PATCH', PATH, { public_url: url }));
}

export function hookAddress(state) {
  return hooksSlice(state).publicUrl || (typeof location === 'undefined' ? '' : location.origin);
}

// copyHookUrl puts the full URL on the clipboard. Safari only allows a write
// that starts inside the tap, so the clipboard gets the promise of the text.
// Where nothing allows it, the URL comes back for the user to copy by hand.
export async function copyHookUrl(name) {
  const text = api('POST', `${PATH}/${encodeURIComponent(name)}/url`)
    .then(({ path }) => hookAddress(store.get()) + path);
  text.catch(() => {}); // reported by the await below
  if (typeof ClipboardItem !== 'undefined' && navigator.clipboard?.write) {
    try {
      await navigator.clipboard.write([
        new ClipboardItem({ 'text/plain': text.then((t) => new Blob([t], { type: 'text/plain' })) }),
      ]);
      return { copied: true };
    } catch { /* not allowed, or the request failed: the await says which */ }
  }
  const url = await text;
  return (await copyToClipboard(url)) ? { copied: true } : { copied: false, url };
}
