import { useLayoutEffect, useRef } from "preact/hooks";
import { sanitizeHtml } from "../../util/sanitize.js";
import { mountSessionMentions } from "../SessionChip/SessionMention.jsx";
import "./AssistantDocument.css";

// AssistantDocument — a turn of assistant work. Markup and CSS are the
// catalogue's (catalog/zones-lab.jsx the `.zl-turn` / `.zl-prose` block),
// MOVED here rather than imitated. The turn has no frame: the canvas IS the
// page, and only objects on it (ledger, artifact) get a tone. The catalogue
// imports these components now, which is what makes one definition rather
// than two.
//
// `Prose` is the reading text inside a turn. Production feeds it sanitized
// markdown (renderMarkdown, or renderStreamingMarkdown while it streams); the catalogue's
// streaming lab feeds it burst spans. Same class, two sources.
//
// What is NOT the catalogue's is everything markdown can emit that the lab
// never drew by hand: fenced code, tables, headings other than h3, links,
// quotations, rules. Those keep the catalogue's tonal ladder rather than
// the old mauve/sky decoration.
//
// The caret is the catalogue's: a 2px block in the text colour, steady while
// words arrive, blinking only when idle (thinking, or waiting on the next
// delta). It is NOT green — green means running, and a write-head is not a
// status dot.

export function Prose({
  streaming = false,
  done = false,
  live = false,
  className = "",
  children,
  html,
  stream,
  onOpenSession,
  ...rest
}) {
  // With a way to open sessions, session ids in the prose become chips.
  const ref = useRef(null);
  useLayoutEffect(
    () => (html != null && onOpenSession ? mountSessionMentions(ref.current, onOpenSession) : undefined),
    [html, onOpenSession],
  );
  useStreamingHtml(ref, stream, onOpenSession);
  const busy = streaming && !done;
  const cls = `zl-prose${busy ? " is-streaming" : ""}${done ? " is-done" : ""}${live ? " is-live" : ""}${className ? ` ${className}` : ""}`;
  if (stream) {
    return <div ref={ref} class={cls} aria-busy={busy || undefined} {...rest} />;
  }
  if (html != null) {
    return (
      <div
        ref={ref}
        class={cls}
        aria-busy={busy || undefined}
        dangerouslySetInnerHTML={{ __html: html }}
        {...rest}
      />
    );
  }
  return (
    <div class={cls} aria-busy={busy || undefined} {...rest}>
      {children}
    </div>
  );
}

// `stream` is renderStreamingMarkdown's { stable, tail }. The stable blocks
// only grow by appending, so their nodes, and the session chips mounted in
// them, are kept from frame to frame and only the tail's nodes are replaced.
// Setting innerHTML instead recreated, and laid out again, the whole message
// on every frame: most of a frame's cost once the markdown itself is
// incremental. insertAdjacentHTML parses like innerHTML in this element.
function useStreamingHtml(ref, stream, onOpenSession) {
  const kept = useRef(null);
  useLayoutEffect(() => {
    if (!stream) {
      unmountKept(kept.current);
      kept.current = null;
      return;
    }
    const el = ref.current;
    let k = kept.current;
    if (!k || k.el !== el || k.onOpen !== onOpenSession || el.childNodes.length < k.count
      || !stream.stable.startsWith(k.stable)) {
      unmountKept(k);
      el.textContent = "";
      k = kept.current = { el, onOpen: onOpenSession, stable: "", count: 0, mentions: [], tailMentions: [] };
    }
    for (const unmount of k.tailMentions) unmount();
    k.tailMentions = [];
    while (el.childNodes.length > k.count) el.lastChild.remove();
    if (stream.stable.length > k.stable.length) {
      appendHtml(el, stream.stable.slice(k.stable.length), onOpenSession, k.mentions);
      k.stable = stream.stable;
      k.count = el.childNodes.length;
    }
    appendHtml(el, stream.tail, onOpenSession, k.tailMentions);
  }, [stream?.stable, stream?.tail, onOpenSession]);
  useLayoutEffect(() => () => unmountKept(kept.current), []);
}

function unmountKept(k) {
  if (!k) return;
  for (const unmount of [...k.mentions, ...k.tailMentions]) unmount();
}

function appendHtml(el, html, onOpenSession, mentions) {
  const from = el.childNodes.length;
  el.insertAdjacentHTML("beforeend", html);
  if (!onOpenSession) return;
  for (let i = from; i < el.childNodes.length; i++) {
    const node = el.childNodes[i];
    if (node.nodeType === 1) mentions.push(mountSessionMentions(node, onOpenSession));
  }
}

export function AssistantDocument({
  children,
  html,
  streaming = false,
  className = "",
  ...rest
}) {
  if (html != null) {
    return (
      <div class={`zl-turn${className ? ` ${className}` : ""}`} {...rest}>
        <Prose html={sanitizeHtml(html)} streaming={streaming} live={streaming} />
        {streaming && <span class="zl-caret is-idle" aria-hidden="true" />}
      </div>
    );
  }
  return (
    <div class={`zl-turn${className ? ` ${className}` : ""}`} {...rest}>
      {children}
      {streaming && <span class="zl-caret is-idle" aria-hidden="true" />}
    </div>
  );
}
