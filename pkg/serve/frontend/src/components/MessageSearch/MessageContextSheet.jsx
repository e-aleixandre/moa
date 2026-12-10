import { useEffect, useState } from "preact/hooks";
import { useStore } from "../../hooks/useStore.js";
import { Sheet } from "../Sheet/Sheet.jsx";
import { closeMessageContext, messageContext, searchWhen } from "../../data/message-search.js";
import { ownersSlice } from "../../data/owners.js";
import { resultAuthor } from "./MessageSearchBar.jsx";
import { SearchSnippet } from "./SearchSnippet.jsx";
import "./MessageSearch.css";

// MessageContextSheet — a message the stream cannot bring into view (it lies
// pages beyond what a phone should render, or the stream draws it inside a
// card), shown among its neighbours as the server reads them from the
// transcript (pkg/history around). It is the jump's last resort, so a search
// result always ends on its message.

function agentNameFor(state, sessionId) {
  const own = ownersSlice(state).list.find((o) => o.session_id === sessionId);
  return own?.name || "moa";
}

export function MessageContextSheet() {
  const ctx = useStore((s) => s.messageContext);
  const agentName = useStore((s) => (ctx ? agentNameFor(s, ctx.sessionId) : "moa"));
  const [state, setState] = useState({ status: "idle", messages: [] });

  useEffect(() => {
    if (!ctx) return undefined;
    let live = true;
    setState({ status: "loading", messages: [] });
    messageContext(ctx.sessionId, ctx.msgId)
      .then((res) => { if (live) setState({ status: "done", messages: res?.messages || [] }); })
      .catch(() => { if (live) setState({ status: "error", messages: [] }); });
    return () => { live = false; };
  }, [ctx?.sessionId, ctx?.msgId]);

  // The target is in the middle of a list that can run past the sheet: start
  // the reader on it, not on the neighbours above.
  useEffect(() => {
    if (state.status !== "done") return;
    requestAnimationFrame(() => {
      document.querySelector(".mctx-item.is-target")?.scrollIntoView?.({ block: "center" });
    });
  }, [state]);

  return (
    <Sheet open={!!ctx} onClose={closeMessageContext} title="Earlier in this conversation" class="mctx-sheet">
      <div class="mctx">
        {state.status === "loading" && <div class="msearch-note">Loading the message…</div>}
        {state.status === "error" && <div class="msearch-note">This message could not be loaded. Close and try the search again.</div>}
        {state.messages.map((m) => (
          <article key={m.id} class={`mctx-item${m.target ? " is-target" : ""}`} aria-current={m.target ? "true" : undefined}>
            <div class="msearch-meta">
              <span class="msearch-who">{resultAuthor(m, agentName)}</span>
              <span class="msearch-when">{searchWhen(m.timestamp)}</span>
            </div>
            <div class="mctx-text">
              {m.target ? <SearchSnippet text={m.text} terms={ctx?.terms || []} /> : m.text}
            </div>
          </article>
        ))}
      </div>
    </Sheet>
  );
}
