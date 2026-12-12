import { store, updateSession } from '../store.js';

// A reconnect may overlap a live event. The same author's emoji is a
// single pill; a delivered receipt supersedes its provisional queue entry.
export function mergeReactions(previous = [], incoming = []) {
  const map = new Map();
  for (const r of [...previous, ...incoming]) {
    const key = JSON.stringify([r.target_msg_id, r.from, r.emoji]);
    if (!r.steer_id || !map.has(key)) map.set(key, r);
  }
  return [...map.values()];
}

export function receiveReactions(id, incoming) {
  const s = store.get().sessions[id];
  if (s && incoming?.length) updateSession(id, { reactions: mergeReactions(s.reactions, incoming) });
}

export function cancelReactions(id, ids) {
  const previous = store.get().sessions[id]?.reactions;
  if (previous?.some(r => ids?.includes(r.steer_id))) {
    updateSession(id, { reactions: previous.filter(r => !ids.includes(r.steer_id)) });
  }
}

// A user reaction is still a turn boundary. Otherwise the next reply would
// be fused with the previous one, changing what Reply and Copy refer to.
export function receiveReactionTurn(id, reaction) {
  const s = store.get().sessions[id];
  if (!s) return;
  const messages = s.messages || [];
  const key = reaction.msg_id;
  updateSession(id, {
    reactions: mergeReactions(s.reactions, [reaction]),
    messages: !key || messages.some(m => m._msg_id === key) ? messages
      : [...messages, { _type: 'reaction', _msg_id: key }],
  });
}
