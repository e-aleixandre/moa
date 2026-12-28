// book-draft.js — the unsaved text of a project summary, kept on this device
// until it is saved or discarded: a reload or a lost connection never takes it.
// One key per owner, so two tabs on two owners don't overwrite each other.
// Two tabs on the same owner share it, and the last one written wins, as in
// Ask: that is decided, not an oversight.
export const BOOK_DRAFT_PREFIX = 'moa-next-book-draft:';

const valid = (d) => d && typeof d.text === 'string' && typeof d.base === 'string';

export function loadBookDrafts(storage = globalThis.localStorage) {
  const out = {};
  try {
    for (let i = 0; i < storage.length; i++) {
      const key = storage.key(i);
      if (!key?.startsWith(BOOK_DRAFT_PREFIX)) continue;
      try {
        const d = JSON.parse(storage.getItem(key));
        if (valid(d)) out[key.slice(BOOK_DRAFT_PREFIX.length)] = { text: d.text, base: d.base, revision: String(d.revision || '') };
      } catch { /* not a draft */ }
    }
  } catch { /* localStorage can be unavailable */ }
  return out;
}

export function storeBookDraft(ownerId, draft, storage = globalThis.localStorage) {
  try {
    storage.setItem(BOOK_DRAFT_PREFIX + ownerId, JSON.stringify(draft));
  } catch { /* unavailable or full: the text still waits in memory */ }
}

// forgetBookDraft drops the stored text only while it is `text`: another tab
// may be writing the same page.
export function forgetBookDraft(ownerId, text, storage = globalThis.localStorage) {
  try {
    const kept = JSON.parse(storage.getItem(BOOK_DRAFT_PREFIX + ownerId) || 'null');
    if (kept && kept.text === text) storage.removeItem(BOOK_DRAFT_PREFIX + ownerId);
  } catch { /* localStorage can be unavailable */ }
}
