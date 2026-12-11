// stream-message-jump.js — taking the conversation stream to a message a
// search found (data/message-search.js requestMessageJump).
//
// The stream holds the newest ~150 records, so the message may be on screen or
// thousands of messages back, before several compactions. If it is rendered,
// the stream scrolls to it. If it is not, one request loads the transcript
// around it into a history window (history-window.js) that replaces what the
// stream shows, and the stream lands on it there. The reader then scrolls the
// past both ways and comes back with "Latest".

import { useEffect, useRef } from "preact/hooks";
import { useStore } from "../hooks/useStore.js";
import { setState } from "./store.js";
import { recordIndex } from "./read-cursor.js";
import { blockForRecord } from "./stream-unread.js";
import { openHistoryWindow } from "./history-window.js";
import { addToast } from "./notifications.js";

// A jump nobody picked up (its conversation never opened) is not carried into
// a visit long after.
export const JUMP_TTL_MS = 30000;

// jumpRecordIndex is the record that draws msgId. An ask_user answer is a
// tool result folded into its call's row, which keeps the result's id aside.
export function jumpRecordIndex(messages, msgId) {
  const at = recordIndex(messages, msgId);
  if (at >= 0 || !msgId || !Array.isArray(messages)) return at;
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i]?._result_msg_id === msgId) return i;
  }
  return -1;
}

// findMessageNode is the element that draws msgId: its own prose or waypoint
// when it has one, else the block that holds its record.
export function findMessageNode(content, blocks, messages, msgId) {
  if (!content || !msgId) return null;
  const own = [...content.querySelectorAll("[data-q-id]")].find((item) => item.dataset.qId === msgId);
  if (own) return own;
  const block = blockForRecord(blocks, jumpRecordIndex(messages, msgId));
  if (!block) return null;
  return [...content.querySelectorAll("[data-stream-anchor]")].find((item) => item.dataset.streamAnchor === block.id) || null;
}

// What the jump should do next, from where the stream is now.
// A message missing from cached history may still arrive with the init that
// replaces it, so the stream waits for that before going to the server.
export function jumpStep({ found, hydrated = true, fetching, fetched }) {
  if (found) return "land";
  if (fetching || !hydrated) return "wait";
  if (fetched) return "missing";
  return "fetch";
}

export const JUMP_FAILED = {
  gone: "That message is no longer in this conversation.",
  missing: "That message is not shown in the conversation.",
  error: "Could not load that message. Check the connection and try again.",
};

export function useMessageJump({ session, blocks, contentRef, land }) {
  const jump = useStore((s) => s.messageJump);
  const progress = useRef({ seq: 0, done: false, fetching: false, fetched: false });

  useEffect(() => {
    if (!jump || !session || jump.sessionId !== session.id) return;
    if (progress.current.seq !== jump.seq) progress.current = { seq: jump.seq, done: false, fetching: false, fetched: false };
    const run = progress.current;
    if (run.done) return;
    const finish = () => {
      run.done = true;
      setState({ messageJump: null });
    };
    if (jump.at && Date.now() - jump.at > JUMP_TTL_MS) {
      finish();
      return;
    }
    const node = findMessageNode(contentRef.current, blocks, session.messages, jump.msgId);
    const step = jumpStep({
      found: !!node,
      hydrated: !!session.historyHydrated && !session.historyPending,
      fetching: run.fetching,
      fetched: run.fetched,
    });
    if (step === "land") {
      finish();
      land(node, { smooth: !run.fetched, terms: jump.terms, center: true });
      return;
    }
    if (step === "wait") return;
    if (step === "missing") {
      finish();
      addToast({ title: JUMP_FAILED.missing, type: "info" });
      return;
    }
    run.fetching = true;
    openHistoryWindow(session.id, jump.msgId).then((outcome) => {
      if (progress.current !== run || run.done) return;
      run.fetching = false;
      run.fetched = true;
      if (outcome === "stale") {
        finish();
        return;
      }
      if (outcome !== "ok") {
        finish();
        addToast({ title: JUMP_FAILED[outcome] || JUMP_FAILED.error, type: "error" });
      }
      // On success the window re-renders the stream, and this effect lands on
      // the message once it is in the DOM.
    });
  }, [jump, session, blocks]);
}
