import { ChatBoundary, MissingRow } from "../../components/ChatBoundary/ChatBoundary.jsx";
import { memo } from "preact/compat";
import { Fragment } from "preact";
import { waypointLabel, quoteAuthor } from "./waypoint-label.js";
import { useRef, useLayoutEffect, useCallback, useEffect, useState } from "preact/hooks";
import { ArrowDown, ListRestart, Scissors } from "lucide-preact";
import {
  UserWaypoint,
  AssistantDocument,
  ActivityLedger,
  DiffBlock,
  DelegationBlock,
  ArtifactCard,
  CompactionCard,
  EventBlock,
  HeartbeatRow,
  ReportRows,
  VoiceCallBlock,
  SessionMessage,
  HistoryHydrationTail,
  historyHydrationTailVisible,
  UnsentMessages,
  QueuedTail,
} from "../../components/index.js";
import { Prose } from "../../components/AssistantDocument/AssistantDocument.jsx";
import { TurnFoot } from "../../components/AssistantDocument/TurnFoot.jsx";
import { PreviewLinkPills } from "../../components/LivePreview/PreviewLinkPills.jsx";
import { openLivePreview } from "../../data/preview-ref.js";
import { VoiceMinutesForSession } from "../../components/VoiceCallBlock/VoiceMinutesBlock.jsx";
import { TalkNote } from "../../components/TalkNote/TalkNote.jsx";
import { OwnerNote } from "../../components/Owners/OwnerThread.jsx";
import { openSessionPanel } from "../../data/session-panel.js";
import { ownerThreadPage } from "../../data/owner-conversations.js";
import { SkillInvocation } from "../../components/SkillInvocation/SkillInvocation.jsx";
import { SecretBatchCard } from "../../components/SecretBatchCard/SecretBatchCard.jsx";
import { ProviderErrorAction } from "../../components/ProviderErrorAction/ProviderErrorAction.jsx";
import { projectStream, turnFinalResponse, turnFinalMessageId } from "../../data/stream-model.js";
import { fuseLedgerDetails, ledgerDetailFor } from "../../data/util/ledger-details.jsx";
import { parsePreviewReference } from "../../data/util/preview-reference.js";
import { parseDocNotes } from "../../data/doc-notes.js";
import { DocNotesMessage } from "../../components/DocNotes/DocNotesMessage.jsx";
import { parseMentions, plainMessageText } from "../../data/util/mentions.js";
import { MentionedText } from "../../components/UserWaypoint/MentionedText.jsx";
import { parseQuotes, waypointPreview } from "../../data/quotes.js";
import { SelectionQuote, quoteOrToast, dockPill } from "../../components/Quote/Quote.jsx";
import { useBubbleActions, ReactionPills, BubbleMoreButton } from "../../components/BubbleActions/BubbleActions.jsx";
import { bubbleTarget } from "../../data/bubble-gesture.js";
import { clockHHMM } from "../../data/util/clock.js";
import {
  renderMarkdown,
  renderAssistantMarkdown,
  renderStreamingMarkdown,
  renderStreamingAssistantMarkdown,
  renderUserMarkdown,
} from "../../data/util/markdown.js";
import { retryHistoryHydration } from "../../data/api.js";
import { openSession } from "../../data/tile-actions.js";
import { captureHydrationAnchor, restoreHydrationAnchor } from "../../data/stream-hydration-anchor.js";
import { useStreamScroll } from "../../data/stream-scroll.js";
import { pendingPromptKey } from "../../data/stream-scroll-policy.js";
import { ownerMessageSummary, ownerMessageFolds } from "../../data/util/owner-message.js";
import {
  READ_ANCHOR_MARGIN, consumeReadAnchor, hasReadAnchor, readAnchorTargetID, settleReadAnchor,
} from "../../data/stream-read-anchor.js";
import { useUnreadVisit, landingOffset } from "../../data/stream-unread.js";
import { findMessageNode, useMessageJump } from "../../data/stream-message-jump.js";
import { markSearchHit, requestMessageJump } from "../../data/message-search.js";
import { streamSession, closeHistoryWindow, newSinceWindow } from "../../data/history-window.js";
import { store } from "../../data/store.js";
import { useStore } from "../../hooks/useStore.js";
import "./search-hit.css";
import { ColdReturnDivider } from "../../components/ColdReturnDivider/ColdReturnDivider.jsx";
import { UnreadDivider } from "../../components/UnreadDivider/UnreadDivider.jsx";
// The queue lives at the end of the thread: what the owner already said, with
// the one gesture that brings it back to the input.
import { recallQueuedSteers, redirectQueuedSteers, promoteSubagent } from "../../data/session-actions.js";

// Stream — the scrollable conversation area. It renders the REAL
// projected block list from stream-model.js (projectStream), mapping each
// block `kind` to its Studio component. Auto-scroll (stick-to-bottom + "new
// messages" button) and the 200-message / truncation guard are ported verbatim
// from the old SPA's MessageList.jsx — the block list replaces the raw message
// list, but the scroll intent logic is identical.
//
// PermissionCard is intentionally NOT rendered here; AskUserPrompt is passed
// through the optional tail slot. AgentTray/Composer live outside Stream.
//
// `lead` and `tail` (optional) render inside the scroll column before and
// after the projected blocks, respectively, so they scroll WITH the transcript
// instead of being pinned outside it.

// Markdown conversion itself must run below the individual prose boundary.
export function AssistantProse({ block: b, closing }) {
  const html = b.caret ? undefined : (closing ? renderAssistantMarkdown(b.text) : renderMarkdown(b.text));
  const stream = b.caret ? (closing ? renderStreamingAssistantMarkdown(b.text) : renderStreamingMarkdown(b.text)) : undefined;
  return <Prose streaming={!!b.caret} live={!!b.caret} data-q-id={b.msgId || undefined}
    html={html} stream={stream} onOpenSession={openSession} />;
}

// Projection creates fresh blocks every frame. Unchanged prose need not run
// the markdown pipeline again just because a different row is streaming.
const ProseRow = memo(AssistantProse, (a, b) => a.closing === b.closing &&
  a.block.text === b.block.text && a.block.caret === b.block.caret && a.block.msgId === b.block.msgId);

export function docChildren(blocks, onOpenSubagent, visibleDone, sessionId, onExpandBlock, divider = null) {
  const out = [];
  for (let i = 0; i < blocks.length; i++) {
    const b = blocks[i];
    if (divider && b.type === "prose" && b.msgId === divider.msgId) out.push(divider.node);
    const start = out.length;
    switch (b.type) {
      case "prose":
        out.push(<ChatBoundary key={b.id} sessionId={sessionId} kind="assistant" text={b.text}>
          <ProseRow block={b} closing={i === blocks.length - 1} />
        </ChatBoundary>);
        break;
      case "ledger": {
        // Fuse every diff sibling that follows this ledger into its edit
        // rows (opens inside the card); don't render them standalone.
        const siblingDiffs = [];
        while (i + 1 < blocks.length && blocks[i + 1].type === "diff") {
          siblingDiffs.push(blocks[++i]);
        }
        const detailFor = ledgerDetailFor(b.rows, siblingDiffs, sessionId);
        out.push(<ActivityLedger key={b.id} sessionId={sessionId} rows={b.rows} detailFor={detailFor} visibleDone={visibleDone} />);
        break;
      }
      case "diff":
        // A diff not consumed by a preceding ledger (defensive) → standalone.
        out.push(<DiffBlock key={b.id} diffText={b.diffText} filename={b.filename} />);
        break;
      case "file":
        out.push(<ArtifactCard key={b.id} file={b.file} sessionId={sessionId} />);
        break;
      // The owner's message to one of its sessions: who it reached, and what
      // it said, rendered as the session received it.
      case "session_message":
        out.push(
          <SessionMessage
            key={b.id}
            action={b.action}
            sessionId={b.sessionId}
            text={b.text}
            answers={b.answers}
            askId={b.askId}
            cwd={b.cwd}
            model={b.model}
            thinking={b.thinking}
            title={b.title}
            note={b.note}
            extra={b.extra}
            result={b.result}
            onOpenSession={openSession}
            onExpand={onExpandBlock}
          />
        );
        break;
      case "delegation":
        out.push(
          <DelegationBlock
            key={b.id}
            sessionId={sessionId}
            agents={b.agents}
            summary={b.summary}
            settled={b.settled}
            onOpenAgent={onOpenSubagent}
            onPromoteAgent={sessionId ? (jobId) => { promoteSubagent(sessionId, jobId).catch(() => {}); } : undefined}
          />
        );
        break;
      default:
        break;
    }
    if (out.length > start && b.type !== "prose") {
      out[start] = <ChatBoundary key={b.id} sessionId={sessionId} kind={b.type}>{out[start]}</ChatBoundary>;
    }
  }
  return out;
}

// What a user message is made of once its machine blocks are taken off; `text`
// is what the person wrote.
function waypointParts(block) {
  const mentioned = parseMentions(block.text);
  const quoted = parseQuotes(mentioned ? mentioned.comment : block.text);
  const body = quoted ? quoted.comment : mentioned ? mentioned.comment : block.text;
  const parsed = parsePreviewReference(body);
  const docNotes = parseDocNotes(body);
  const text = docNotes ? "" : parsed ? parsed.comment : body;
  return { mentioned, quoted, parsed, docNotes, text };
}

const bubbleHelpers = {
  waypointText: (block) => waypointParts(block).text,
  finalText: turnFinalResponse,
  finalId: turnFinalMessageId,
  // Every message the turn's prose came from: a reaction may point at any.
  ids: (blocks, finalId) => [...new Set([finalId, ...blocks.filter((b) => b.type === "prose" && b.msgId).map((b) => b.msgId)])],
};

export function StreamBlock(props) {
  const { block, sessionId } = props;
  if (block.kind === "failed") return <MissingRow text={block.text} />;
  const kind = block.kind === "waypoint" ? "user" : block.kind;
  return <ChatBoundary key={block.id} sessionId={sessionId} kind={kind} block={block}>
    <BlockContent {...props} />
  </ChatBoundary>;
}

function BlockContent({ reactionPills, reactionButton, block, onOpenSubagent, sessionId, rewind, waypointAccent, visibleDone, onExpandBlock, quotable, divider }) {
  switch (block.kind) {
    case "system":
      if (block.systemType === "trim_marker") {
        return (
          <div class="zl-sys zl-sys--trim">
            <Scissors class="zl-sys-icon" size={14} strokeWidth={1.75} aria-hidden="true" />
            {block.text.replace(/^\s*✂\s*/, "")}
          </div>
        );
      }
      if (block.systemType === "fresh_marker") {
        return (
          <div class="zl-sys zl-sys--trim">
            <ListRestart class="zl-sys-icon" size={14} strokeWidth={1.75} aria-hidden="true" />
            {block.text}
          </div>
        );
      }
      return <div class="zl-sys">{block.text}</div>;
    case "secret_batch":
      return <SecretBatchCard aliases={block.aliases} />;
    case "compaction":
      return <CompactionCard summary={block.summary} tokensBefore={block.tokensBefore} timestamp={block.timestamp} readFiles={block.readFiles} modifiedFiles={block.modifiedFiles} />;
    // wake-on-event: an event delivered into this conversation gets its own
    // block — it is not the owner's turn, so it is never a waypoint.
    case "event":
      // Reports from the owner's sessions say who and what on their own rows.
      if (block.reports?.length > 0) {
        return <ReportRows reports={block.reports} latest={block.latest} time={block.time} onOpenSession={openSession} onExpand={onExpandBlock} />;
      }
      if (block.source === "heartbeat") {
        return <HeartbeatRow facts={block.facts} count={block.count} body={block.body} time={block.time} onOpenSession={openSession} onExpand={onExpandBlock} />;
      }
      return <EventBlock source={block.source} title={block.title} body={block.body} time={block.time} steer={block.steer} autorun={block.autorun} scheduledFor={block.scheduledFor} deliveredAt={block.deliveredAt} sessions={block.sessions} onOpenSession={openSession} />;
    // A voice call the owner had with the delegate: the questions it asked
    // this session and what this session answered, grouped as one exchange
    // between two agents — never as the owner's own messages.
    // An owner wrote to another owner, or another owner wrote to this one.
    case "owner_note":
      return <OwnerNote block={block} sessionId={sessionId} onOpen={(sid, otherId, threadId) => openSessionPanel(sid, ownerThreadPage(otherId, threadId))} />;
    case "talk":
      return <TalkNote block={block} sessionId={sessionId} />;
    case "voice_call":
      return <VoiceCallBlock exchanges={block.exchanges} time={block.time} />;
    // The record a call left at hangup, with its transcript to download.
    case "voice_minutes":
      return <VoiceMinutesForSession text={block.text} minutes={block.minutes} attachments={block.attachments} time={block.time} sessionId={sessionId} />;
    case "skill":
      return (
        <SkillInvocation
          rows={fuseLedgerDetails([block.row], [], sessionId)}
          command={block.command}
          onRewind={rewind && block.msgId ? () => rewind.to(block.msgId, { edit: true }) : undefined}
          rewindDisabled={rewind?.disabled}
          onOpenTimeline={rewind?.openTimeline}
        />
      );
    case "waypoint": {
      // A message sent from the Live Preview carries the feedback block the
      // agent needs verbatim; the transcript paints it as a reference tied to
      // the message's spine and shows only the comment as text. Messages
      // without the block (and every older transcript) are untouched.
      // The @mentions block (util/mentions.js) is last, so it comes off first;
      // its comment may still carry a preview reference. Neither is shown raw.
      const { mentioned, quoted, parsed, docNotes, text } = waypointParts(block);
      // Your own messages rewind to just before them and come back to the
      // composer; the owner's and the parent agent's are not yours to edit.
      const rewindEditable = !block.fromOwner && !block.fromParent && !block.fromSystem;
      return (
        <UserWaypoint
          reactionButton={reactionButton}
          reactionPills={reactionPills}
          time={block.time}
          label={waypointLabel(block)}
          tone={block.fromOwner || block.fromParent ? "parent" : undefined}
          accent={block.fromOwner || block.fromParent ? waypointAccent : undefined}
          attachments={block.attachments}
          sessionId={sessionId}
          reference={parsed?.reference}
          quotes={quoted?.quotes}
          // Quoting your message quotes what you wrote, never the quotes it
          // carried: no nesting. A message that is only quotes offers nothing.
          onQuote={quotable && sessionId && text ? () => quoteOrToast(sessionId, {
            kind: "message", author: quoteAuthor(block), time: clockHHMM(block.time), msgId: block.msgId,
            text,
          }) : undefined}
          // The waypoint's own rewind mark, offered only when the block carries
          // the message id the branch API needs (see stream-model.js).
          onRewind={rewind && block.msgId ? () => rewind.to(block.msgId, { edit: rewindEditable }) : undefined}
          rewindOpen={!!block.msgId && rewind?.confirmId === block.msgId}
          onRewindOpenChange={rewind && ((open) => rewind.request(open ? block.msgId : null))}
          rewindEdit={rewindEditable}
          rewindMidTurn={!!block.midTurn}
          onOpenTimeline={rewind?.openTimeline}
          rewindDisabled={rewind?.disabled}
          rewindPreview={waypointPreview(text, plainMessageText(block.text))}
          // The owner's messages are assignments, and an assignment is long
          // enough to bury the conversation it arrived in — on a phone it is
          // the whole screen. It arrives folded, with a line saying what it
          // was about. Short ones (and everything that is not the owner) are
          // untouched: folding two lines of text hides nothing.
          collapsible={!!block.fromOwner && ownerMessageFolds(text)}
          summary={block.fromOwner ? ownerMessageSummary(text) : undefined}
          onExpand={onExpandBlock}
        >
          {/* Presentation only: block.text (rewind preview, model input) is
              untouched. Same sanitizer as assistant prose via markdown.js. */}
          {docNotes && <DocNotesMessage parsed={docNotes} sessionId={sessionId} />}
          {text && (mentioned
            ? <MentionedText text={text} mentions={mentioned.mentions} />
            : <div class="zl-prose wp-md" dangerouslySetInnerHTML={{ __html: renderUserMarkdown(text) }} />)}
        </UserWaypoint>
      );
    }
    case "document":
    case "streaming":
      const proseHasCaret = block.blocks.some((b) => b.type === "prose" && b.caret);
      return (
        <AssistantDocument streaming={block.kind === "streaming" && block.textLive === true && !proseHasCaret}>
          {docChildren(block.blocks, onOpenSubagent, visibleDone, sessionId, onExpandBlock, divider)}
          {/* The foot marks the END of a turn, so a turn still running has
              none: there is no final response yet and no hour to stamp on it.
              It lands under the last line rather than inside it, so nothing
              shifts on the frame it appears. */}
          {block.kind === "document" && sessionId && (
            <PreviewLinkPills text={turnFinalResponse(block.blocks)} onOpen={(url) => openLivePreview(sessionId, url)} />
          )}
          {block.kind === "document" && (
            <TurnFoot
              reactionButton={reactionButton}
              reactionPills={reactionPills}
              time={block.time}
              text={turnFinalResponse(block.blocks)}
              onQuote={quotable && sessionId ? () => quoteOrToast(sessionId, {
                kind: "message", author: "moa", time: clockHHMM(block.time), msgId: turnFinalMessageId(block.blocks),
                text: turnFinalResponse(block.blocks),
              }) : undefined}
            />
          )}
        </AssistantDocument>
      );
    default:
      return null;
  }
}

// Who said a block, for a selection inside it to be quoted.
function quoteSource(block) {
  if (block.kind === "waypoint") {
    return { "data-q-author": quoteAuthor(block), "data-q-time": clockHHMM(block.time) || "", "data-q-id": block.msgId || undefined };
  }
  if (block.kind === "document") {
    return { "data-q-author": "moa", "data-q-time": clockHHMM(block.time) || ""};
  }
  return {};
}

// Shared so the fragile hydration and read-anchor behavior cannot silently
// drift between desktop and mobile implementations.
export function ConversationStream(props) {
  const id = props.session?.id;
  const tail = props.tail && <ChatBoundary sessionId={id} kind="event">{props.tail}</ChatBoundary>;
  return <ChatBoundary key={id} sessionId={id} kind="conversation" panel landmark={props.landmark} tail={!props.record && tail}>
    <ProjectedStream {...props} tail={tail} />
  </ChatBoundary>;
}

function ProjectedStream(props) {
  // Subagent records already supply their own projected blocks.
  if (props.record) return <TranscriptBody {...props} blocks={props.record.blocks} />;
  if (props.blocks) return <TranscriptBody {...props} />;
  const session = streamSession(props.session);
  return <TranscriptBody {...props} session={session} blocks={projectStream(session)} />;
}

function TranscriptBody({
  session, blocks = [], lead = null, tail = null, onOpenSubagent, onScrollEl, rewind, waypointAccent,
  visibleDone, dense = false,
  // A subagent's view is not the session's conversation: nothing in it can be
  // quoted into the session's draft.
  quotable = true,
  // The phone has no <main> around the conversation (the desktop screen does):
  // its frame takes the landmark role instead.
  landmark = false,
}) {
  const hydrationAnchor = useRef(null);
  // Length of the in-flight tool's streaming output (a tool_update grows this
  // without changing block/message count or streamingText), so it must be its
  // own follow-content signal or a live bash tail would push content below the
  // fold without re-anchoring — the P3 mini-logtail case, worst on mobile.
  const msgs = session?.messages;
  const lastMsg = msgs && msgs.length > 0 ? msgs[msgs.length - 1] : null;
  const liveToolTailLen =
    lastMsg && lastMsg._type === "tool_start" && lastMsg.streamingResult
      ? lastMsg.streamingResult.length
      : 0;
  const searchOpen = useStore((st) => st.messageSearch?.sessionId === session?.id);
  // Reading the past (data/history-window.js): `session` is then the window
  // streamSession drew, and nothing live is drawn below it.
  const pastWindow = session?.historyWindow || null;
  // While the connection is in doubt or gone the live bar says it, once for
  // everything; a conversation with nothing to show still explains itself.
  const link = useStore((st) => st.link);
  const linkSays = !!link && session?.messages?.length > 0 && (link.phase !== "doubt" || !!session.historyStale);
  const unsentCount = useStore((st) => st.unsent.filter((e) => e.sessionId === session?.id).length);
  const { containerRef, contentRef, setScrollEl, checkScroll, scrollToBottom, placeReadAnchor, showNewBtn, stickToBottom } = useStreamScroll({
    session,
    sessionId: session?.id,
    pendingPromptKey: pastWindow ? "" : pendingPromptKey(session),
    onScrollEl,
    followSignals: [
      blocks.length,
      session?.messages?.length,
      session?.streamingText,
      session?.thinkingText,
      session?.historyPending,
      liveToolTailLen,
      unsentCount,
    ],
  });

  // The init snapshot replaces cached blocks wholesale. A reader who is not
  // following the tail keeps the same rendered block at the same viewport
  // offset when that block survives the swap; if it does not, preserve their
  // absolute position rather than yanking them to the refreshed tail.
  useLayoutEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const pending = !!session?.historyPending;
    restoreHydrationAnchor(el, hydrationAnchor.current, session?.id, pending, stickToBottom.current);
    hydrationAnchor.current = pending ? captureHydrationAnchor(el, session?.id, true) : null;
  }, [session?.id, session?.historyPending, blocks]);

  // After the hydration anchor above (which keeps a cached reader in place when
  // init lands, and would undo the landing) and before the read anchor below,
  // whose one-shot place the divider takes for the visit.
  const unreadVisit = useUnreadVisit({ session, blocks, containerRef, contentRef, placeReadAnchor, stickToBottom });

  // The visibility action armed this only while the unread completed result
  // still existed. Cached history cannot consume it: wait for the
  // authoritative init and then for its durable block to be in the DOM.
  useLayoutEffect(() => {
    const el = containerRef.current;
    const targetID = readAnchorTargetID(session, blocks);
    if (!el || !targetID || !hasReadAnchor(session)) return undefined;
    const node = [...el.querySelectorAll('[data-stream-anchor]')]
      .find((item) => item.dataset.streamAnchor === targetID);
    if (!node || !consumeReadAnchor(session)) return undefined;
    const reposition = (target) => placeReadAnchor(target, READ_ANCHOR_MARGIN);
    reposition(node);
    return settleReadAnchor(el, contentRef.current, node, reposition);
  }, [session, blocks, placeReadAnchor]);

  // A message the reader unfolds grows by thousands of pixels under their
  // thumb. Without this the tail-follow reads that growth as new content and
  // pins the bottom, so the tap lands the reader at the END of what they
  // opened. The disclosure keeps the place it had instead — the same primitive
  // the read anchor uses, with no margin: the reader chose this line.
  const placeOpenedBlock = useCallback((node) => placeReadAnchor(node, 0), [placeReadAnchor]);
  // Lands the reader on a message's node and lights it once. A search hit also
  // keeps a quiet mark, with its matching words painted, while the search is
  // open. The landing clears the search bar and its results when they float
  // over this transcript, so the message is never drawn underneath them.
  const landOnMessage = useCallback((node, { smooth = true, terms = null, center = false } = {}) => {
    const el = containerRef.current;
    if (!el || !node) return;
    const frame = el.getBoundingClientRect();
    let offset = landingOffset(el, READ_ANCHOR_MARGIN * 4);
    const overlay = typeof document !== "undefined" ? document.querySelector("[data-msearch-overlay]") : null;
    const cover = overlay?.getBoundingClientRect();
    if (cover && cover.left < frame.right && cover.right > frame.left) {
      offset = Math.max(offset, cover.bottom - frame.top + READ_ANCHOR_MARGIN * 2);
    }
    // A search result is centred in what is left of the screen, so what led
    // to it and what followed are both in view; one taller than that starts
    // at the top.
    if (center) {
      const below = typeof getComputedStyle === "function" ? parseFloat(getComputedStyle(el).paddingBottom) || 0 : 0;
      const room = frame.height - offset - below;
      const height = node.getBoundingClientRect().height;
      if (height < room) offset += (room - height) / 2;
    }
    stickToBottom.current = false;
    const top = el.scrollTop + node.getBoundingClientRect().top - frame.top - offset;
    el.scrollTo({ top: Math.max(0, top), behavior: smooth ? "smooth" : "auto" });
    if (!smooth) settleReadAnchor(el, contentRef.current, node, (target) => placeReadAnchor(target, offset));
    // A search hit lights with its own mark (search-hit.css); anything else
    // flashes once like the unread landing it shares.
    if (terms) {
      markSearchHit(node, terms, { transient: store.get().messageSearch?.sessionId !== session?.id });
      return;
    }
    node.classList.remove("zl-unread-flash");
    void node.offsetWidth;
    node.classList.add("zl-unread-flash");
    node.addEventListener("animationend", () => node.classList.remove("zl-unread-flash"), { once: true });
  }, [placeReadAnchor, session?.id]);
  // A summary line takes the reader to its message, and lights it once. One
  // that is not rendered yet goes through the same jump a search result does.
  const jumpToMessage = useCallback((msgId) => {
    if (!msgId) return;
    const node = findMessageNode(contentRef.current, blocks, session?.messages, msgId);
    if (node) landOnMessage(node);
    else requestMessageJump(session?.id, msgId);
  }, [blocks, session?.messages, session?.id, landOnMessage]);
  useMessageJump({ session, blocks, contentRef, land: landOnMessage });
  // A window belongs to the visit that opened it: leaving the conversation
  // brings it back live next time.
  useEffect(() => {
    const id = session?.id;
    return () => closeHistoryWindow(id);
  }, [session?.id]);

  const divider = unreadVisit.divider;
  const dividerNode = divider && (
    <UnreadDivider
      key={`unread-${session?.id}`}
      sessionId={session?.id}
      count={divider.count}
      partial={divider.partial}
      afterMsgId={divider.afterMsgId}
      onJump={jumpToMessage}
    />
  );
  const newCount = pastWindow ? newSinceWindow(session) : unreadVisit.unreadCount;
  const frameRef = useRef(null);
  const [phone, setPhone] = useState(false);
  const bubbleOf = (block) => (quotable && session?.id ? bubbleTarget(block, bubbleHelpers) : null);
  const blocksRef = useRef(blocks);
  blocksRef.current = blocks;
  const sessionId = session?.id;
  // The foot and the long-press menu open the same waypoint confirmation.
  const [confirmId, requestRewind] = useState(null);
  useEffect(() => { requestRewind(null); }, [sessionId, rewind?.disabled]);
  const waypointRewind = rewind && { ...rewind, confirmId, request: requestRewind };
  const bubbles = useBubbleActions({
    onRewind: rewind ? requestRewind : undefined,
    rewindDisabled: rewind?.disabled,
    frameRef,
    sessionId,
    reactions: session?.reactions,
    enabled: quotable && !!sessionId,
    targetFor: (anchorId) => {
      const block = blocksRef.current.find((b) => b.id === anchorId);
      const t = block && bubbleOf(block);
      return t && { ...t, author: block.kind === "document" ? "moa" : quoteAuthor(block), time: clockHHMM(block.time) };
    },
    quote: (t) => {
      const text = t.getText();
      if (text && sessionId) quoteOrToast(sessionId, { kind: "message", author: t.author, time: t.time, msgId: t.msgId, text });
    },
  });
  useLayoutEffect(() => {
    // Whether the system's own selection menu is what the hand reaches for:
    // a touch screen, whatever the layout.
    const mq = globalThis.matchMedia?.("(pointer: coarse)");
    const sync = () => setPhone(dockPill());
    sync();
    mq?.addEventListener?.("change", sync);
    return () => mq?.removeEventListener?.("change", sync);
  }, []);

  return (
    <div class="zl-transcript-frame" ref={frameRef} role={landmark ? "main" : undefined}>
      <div class="ba-controls">
        {/* Don't carry the pill's touch grace period across Select text / Done. */}
        {quotable && <SelectionQuote key={bubbles.selecting} frameRef={frameRef} sessionId={session?.id} phone={phone} onQuoted={bubbles.endSelect} />}
        {bubbles.overlay}
      </div>
      <div
        class={`zl-transcript${dense ? " is-dense" : ""}`}
        ref={setScrollEl}
        onScroll={(event) => {
          checkScroll(event);
          // The past is not news: reading it moves no read cursor.
          if (!pastWindow) unreadVisit.onScroll();
        }}
      >
        <div ref={contentRef}>
          {lead}
          {blocks.map((block) => {
            const bubble = bubbleOf(block);
            return (
            <Fragment key={block.id}>
            {divider?.beforeBlockId === block.id && dividerNode}
            <div
              key={block.id}
              data-stream-anchor={block.id}
              data-bubble={bubble ? (block.kind === "waypoint" ? "user" : "assistant") : undefined}
              {...(quotable ? quoteSource(block) : {})}
            >
              <StreamBlock
                reactionPills={bubble && <ReactionPills reactions={session?.reactions} ids={bubble.ids} />}
                reactionButton={bubble && <BubbleMoreButton onOpen={bubbles.openFromButton} />}
                block={block} onOpenSubagent={onOpenSubagent} sessionId={session?.id}
                rewind={waypointRewind}
                waypointAccent={waypointAccent} visibleDone={visibleDone} onExpandBlock={placeOpenedBlock} quotable={quotable}
                divider={divider?.insideBlockId === block.id ? { msgId: divider.beforeProseMsgId, node: dividerNode } : null}
              />
            </div>
            </Fragment>
            );
          })}
          {pastWindow ? (
            <div class="zl-sys zl-past-newer" aria-hidden="true">{pastWindow.loadingNewer ? "Loading newer messages…" : "Newer messages…"}</div>
          ) : (
            <>
              <ColdReturnDivider session={session} />
              <ProviderErrorAction session={session} />
              {tail}
              {quotable && <UnsentMessages session={session} render={(block) => <StreamBlock block={block} sessionId={session?.id} />} />}
              <QueuedTail
                queue={session?.pendingSteers}
                onBringBack={() => recallQueuedSteers(session?.id)}
                onRedirect={() => redirectQueuedSteers(session?.id)}
              />
            </>
          )}
          {!pastWindow && !linkSays && historyHydrationTailVisible(session) && (
            <HistoryHydrationTail
              hasCachedTranscript={(session.messages || []).length > 0}
              stale={session.historyStale}
              onRetry={() => retryHistoryHydration(session.id)}
            />
          )}
        </div>
      </div>

      {(pastWindow || (showNewBtn && !searchOpen)) && (
        // It shows whenever the reader is above the bottom, new content or
        // not, so it names where it goes rather than promising news. While
        // this conversation is searched it stays out of the way of the hit,
        // unless the reader is in the past: then it is the way back, always.
        <button
          class={`zl-transcript-new${newCount ? " has-new" : ""}`}
          onClick={scrollToBottom}
          aria-label={newCount ? `Jump to the latest message, ${newCount} new` : "Scroll to the latest message"}
        >
          <ArrowDown size={16} aria-hidden="true" />
          {newCount ? `${newCount} new` : "Latest"}
        </button>
      )}
    </div>
  );
}
