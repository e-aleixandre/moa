// request-error.js — why a request failed, in words for the reader.

export const UNREACHABLE = 'Couldn’t reach moa. Try again.';
export const TOO_LONG = 'moa took too long to answer. Try again.';

// What browsers say when a request gets no answer: Chrome, Safari, Firefox.
const NO_ANSWER = /^(failed to fetch|load failed|networkerror when attempting|network error|the network connection was lost)/i;

// A proxy answering for a server that is down (a restart behind Tailscale) says
// so with an empty body or a page of its own; moa's own errors are words.
export const fromGateway = (status, body) => (status === 502 || status === 503 || status === 504) && (!body.trim() || body.trimStart()[0] === '<');

// unanswered marks an error as "the server did not answer": nothing is known
// about what it asked for.
export function unanswered(message, { name, status } = {}) {
  const error = new Error(message);
  if (name) error.name = name;
  if (status) error.status = status;
  error.unanswered = true;
  return error;
}

// failureReason — the one wording of a failed request. The server's own
// sentence when it gave one, without the status in front.
export function failureReason(error) {
  const text = String(error?.userMessage || error?.message || error || '').replace(/^\d{3}:\s*/, '').trim();
  return NO_ANSWER.test(text) ? UNREACHABLE : text;
}
