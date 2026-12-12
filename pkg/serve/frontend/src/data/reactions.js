import { api } from './api.js';
import { addToast } from './notifications.js';

export async function sendReaction(id, target, emoji) {
  try {
    await api('POST', `/api/sessions/${encodeURIComponent(id)}/reactions`, { target_msg_id: target, emoji });
  } catch (error) {
    addToast({ title: 'Could not react', detail: error.message, type: 'error' });
  }
}
