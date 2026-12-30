import { useEffect } from "preact/hooks";
import { useStore } from "../../hooks/useStore.js";
import { arrivedUnsent, editUnsent, forgetUnsent, retryUnsent } from "../../data/unsent.js";
import { projectStream } from "../../data/stream-model.js";
import "./UnsentMessages.css";

// UnsentMessages — what the user said and moa never confirmed, at the end of
// the conversation. Each one is the message as it would look sent, and under it
// that it was not, with what can be done. `render` draws a transcript block.
export function UnsentMessages({ session, render }) {
  const unsent = useStore((s) => s.unsent);
  const arrived = arrivedUnsent(unsent, session).map((e) => e.id);
  useEffect(() => { if (arrived.length) forgetUnsent(arrived); }, [arrived.join()]);
  const mine = unsent.filter((e) => e.sessionId === session?.id && !arrived.includes(e.id));
  return mine.map((e) => (
    <div key={e.id} class={`unsent${e.state === "sending" ? " is-sending" : ""}`}>
      {render(blockOf(e))}
      <div class="unsent-foot" role="status">
        {e.state === "sending" ? <span class="unsent-wait">Sending…</span> : (
          <>
            <span class="unsent-what">Not sent</span>
            <button type="button" onClick={() => retryUnsent(e.id)}>Try again</button>
            <button type="button" onClick={() => editUnsent(e.id)}>Edit</button>
          </>
        )}
      </div>
      {e.noRoom && <p class="unsent-note" role="status">It doesn’t fit in your draft. Send that first.</p>}
      {e.saved === false && <p class="unsent-note">Couldn’t save it on this device. Keep moa open until it’s sent.</p>}
    </div>
  ));
}

function blockOf(entry) {
  const content = entry.attachments.map((a) => (a.isImage
    ? { type: "image", data: a.data, mime_type: a.mime, filename: a.name }
    : { type: "document", mime_type: a.mime, filename: a.name }));
  if (entry.text) content.push({ type: "text", text: entry.text });
  return projectStream({ id: entry.sessionId, messages: [{ role: "user", _msg_id: entry.id, content }] })[0];
}
