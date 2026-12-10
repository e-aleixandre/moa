import { useState } from "preact/hooks";
import { ChevronDown, CornerDownRight, RotateCw, X } from "lucide-preact";
import { summarizeUnread } from "../../data/read-cursor.js";
import "./UnreadDivider.css";

// Summarizing two messages saves nothing: reading them is as quick.
export const SUMMARIZE_MIN_NEW = 3;

export function newMessagesLabel(count, partial) {
  return `${count}${partial ? "+" : ""} new message${count === 1 && !partial ? "" : "s"}`;
}

// The reason a summary failed, as the server worded it for the reader.
function failureText(error) {
  const raw = String(error?.userMessage || error?.message || "");
  const text = raw.replace(/^\d{3}:\s*/, "").trim();
  if (error?.name === "TimeoutError") return "The summary took too long. Try again.";
  return text || "The summary failed. Try again.";
}

// UnreadDivider — the line above the first message the reader has not read,
// pinned for the visit, with an on-demand index of what is below it. Mauve is
// the product's one colour for unread work, so it is the only colour here.
export function UnreadDivider({ sessionId, count, partial, afterMsgId, onJump }) {
  const [summary, setSummary] = useState(null); // { status, items?, error?, open }

  const run = () => {
    setSummary({ status: "loading", open: true });
    summarizeUnread(sessionId, afterMsgId)
      .then((res) => setSummary({ status: "done", open: true, items: res?.items || [], messages: res?.messages || 0, omitted: res?.omitted || 0, model: res?.model || "" }))
      .catch((error) => setSummary({ status: "error", open: true, error: failureText(error) }));
  };

  const canSummarize = count >= SUMMARIZE_MIN_NEW;
  return (
    <div class="ud" data-unread-divider>
      <div class="ud-line" role="separator" aria-label={newMessagesLabel(count, partial)}>
        <span class="ud-label">{newMessagesLabel(count, partial)}</span>
        {canSummarize && !summary && (
          <button type="button" class="ud-action" onClick={run}>Summarize</button>
        )}
      </div>
      {summary && (
        <section class={`ud-card${summary.open ? " is-open" : ""}`} aria-label="Summary of new messages" aria-busy={summary.status === "loading"}>
          <header class="ud-head">
            <button
              type="button"
              class="ud-toggle"
              aria-expanded={summary.open}
              onClick={() => setSummary({ ...summary, open: !summary.open })}
            >
              <ChevronDown class="ud-chev" size={14} aria-hidden="true" />
              <span class="ud-title">Summary</span>
              {summary.status === "done" && summary.model && <span class="ud-meta">{summary.model}</span>}
            </button>
            <button type="button" class="ud-close" aria-label="Close summary" onClick={() => setSummary(null)}>
              <X size={14} aria-hidden="true" />
            </button>
          </header>
          {summary.open && summary.status === "loading" && (
            <div class="ud-loading" aria-label="Summarizing">
              <span /><span /><span />
            </div>
          )}
          {summary.open && summary.status === "error" && (
            <div class="ud-error">
              <p>{summary.error}</p>
              <button type="button" class="ud-retry" onClick={run}>
                <RotateCw size={13} aria-hidden="true" /> Try again
              </button>
            </div>
          )}
          {summary.open && summary.status === "done" && (
            <>
              <ol class="ud-items">
                {summary.items.map((item, i) => (
                  <li key={`${item.msg_id}-${i}`}>
                    <button type="button" class="ud-item" onClick={() => onJump?.(item.msg_id)}>
                      <span class="ud-item-text">{item.text}</span>
                      <CornerDownRight class="ud-item-go" size={14} aria-hidden="true" />
                    </button>
                  </li>
                ))}
              </ol>
              {summary.omitted > 0 && (
                <p class="ud-foot">Covers the last {summary.messages} messages; {summary.omitted} earlier ones were left out.</p>
              )}
            </>
          )}
        </section>
      )}
    </div>
  );
}
