// stream-message-jump.js — taking the conversation stream to a message a
// search found (data/message-search.js requestMessageJump).
//
// The stream holds the newest ~150 records and pages older ones in on demand,
// so the message may be on screen, a few pages back, or far beyond what a
// phone should render (a long session runs to thousands of messages). The jump
// tries each in turn: scroll to it if it is rendered; load up to
// MAX_JUMP_PAGES earlier pages if it is not; and otherwise open the context
// sheet, which shows it among its neighbours from the server. It never ends
// without showing the message.

import { useEffect, useRef } from "preact/hooks";
import { useStore } from "../hooks/useStore.js";
import { setState } from "./store.js";
import { loadOlderHistory, olderHistoryState } from "./history-paging.js";
import { recordIndex } from "./read-cursor.js";
import { blockForRecord } from "./stream-unread.js";
import { openMessageContext } from "./message-search.js";

export const MAX_JUMP_PAGES = 5;
// A jump nobody picked up (its conversation never opened) is not carried into
// a visit long after.
export const JUMP_TTL_MS = 30000;

// findMessageNode is the element that draws msgId: its own prose or waypoint
// when it has one, else the block that holds its record.
export function findMessageNode(content, blocks, messages, msgId) {
  if (!content || !msgId) return null;
  const own = [...content.querySelectorAll("[data-q-id]")].find((item) => item.dataset.qId === msgId);
  if (own) return own;
  const block = blockForRecord(blocks, recordIndex(messages, msgId));
  if (!block) return null;
  return [...content.querySelectorAll("[data-stream-anchor]")].find((item) => item.dataset.streamAnchor === block.id) || null;
}

// What the jump should do next, from where the stream is now.
export function jumpStep({ found, loaded, paging, pagesTried, maxPages = MAX_JUMP_PAGES }) {
  if (found) return "land";
  if (!loaded && paging?.hasMore && pagesTried < maxPages) return paging.loading ? "wait" : "page";
  return "context";
}

export function useMessageJump({ session, blocks, contentRef, land }) {
  const jump = useStore((s) => s.messageJump);
  const progress = useRef({ seq: 0, pages: 0, done: false });

  useEffect(() => {
    if (!jump || !session || jump.sessionId !== session.id) return;
    if (progress.current.seq !== jump.seq) progress.current = { seq: jump.seq, pages: 0, done: false };
    const run = progress.current;
    if (run.done) return;
    if (jump.at && Date.now() - jump.at > JUMP_TTL_MS) {
      run.done = true;
      setState({ messageJump: null });
      return;
    }
    // Cached history is not authoritative: wait for the init it is replaced by.
    if (session.historyPending || !session.historyHydrated) return;

    const finish = () => {
      run.done = true;
      setState({ messageJump: null });
    };
    const node = findMessageNode(contentRef.current, blocks, session.messages, jump.msgId);
    const step = jumpStep({
      found: !!node,
      loaded: recordIndex(session.messages, jump.msgId) >= 0,
      paging: olderHistoryState(session),
      pagesTried: run.pages,
    });
    if (step === "land") {
      finish();
      land(node, { smooth: run.pages === 0, terms: jump.terms });
      return;
    }
    if (step === "wait") return;
    if (step === "page") {
      run.pages += 1;
      loadOlderHistory(session.id).then((ok) => {
        // A page that did not arrive changes nothing the effect watches.
        if (!ok && !run.done && progress.current === run) {
          finish();
          openMessageContext(session.id, jump.msgId, jump.terms);
        }
      });
      return;
    }
    finish();
    openMessageContext(session.id, jump.msgId, jump.terms);
  }, [jump, session, blocks]);
}
