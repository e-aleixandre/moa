import { useRef, useCallback, useEffect, useLayoutEffect, useState } from "preact/hooks";
import { ClipboardPaste, Paperclip, Loader2, PhoneCall, PhoneOff, TriangleAlert } from "lucide-preact";
import { MentionSuggestions } from "../../components/MentionSuggestions/MentionSuggestions.jsx";
import { MentionMirror } from "./MentionMirror.jsx";
import { PlusSheet } from "./PlusSheet.jsx";
import { usePresence } from "../../hooks/usePresence.js";
import { useVoiceGesture } from "../../hooks/useVoiceGesture.js";
import { MicButton } from "../../components/MicButton/MicButton.jsx";
import {
  startVoiceCall, hangupVoiceCall, showVoiceCallScreen, voiceCallSupported, voiceCallStream,
} from "../../data/voice-call-session.js";
import { VoiceCallBar } from "../../components/VoiceCall/VoiceCall.jsx";
import { ComposerAurora } from "./ComposerAurora.jsx";
import { DictationStrip, LiveDraft, prepareDictationMeter } from "./DictationStrip.jsx";
import { useStore } from "../../hooks/useStore.js";
import {
  sendMessage, stopRun, execCommand, execShell, newSteerId,
  steerSubagent, recallQueuedSteers, recallSubagentQueue,
  sendVoiceMessage, joinVoiceText,
} from "../../data/session-actions.js";
import { store, updateSession } from "../../data/store.js";
import { consumeComposerDrop } from "../../data/share.js";
import { subagentComposerKey, subagentQueue } from "../../data/subagent-queue.js";
import { appendSharedText } from "../../data/share-target.js";
import { addToast } from "../../data/notifications.js";
import { ownQueue, sendMayClear } from "../../data/composer-queue.js";
import {
  slashSuggestions, findMentionToken, computeMentionInsertion, normalizeDashes,
  ownerSuggestions, sessionSuggestions, flattenMentionGroups, computeLabelInsertion, pickMention,
} from "../../data/composer-suggest.js";
import {
  backspaceMention, mentionsBlock, sessionMentionIds, withLiveMeta,
} from "../../data/util/mentions.js";
import { useSessionSkills } from '../../hooks/useSessionSkills.js';
import { loadCapabilities } from "../../hooks/useCanTranscribe.js";
import { interceptSecretCommand } from "../../data/secrets.js";
import { loadDraft, saveDraft, loadDraftMentions, saveDraftMentions } from "../../data/composer-draft.js";
import { classifyCommand, POLICY_QUEUE, POLICY_REJECT } from "../../data/util/command-policy.js";
import { processFile } from "../../data/util/attachments.js";
import {
  buildPastedFile, insertLiteral, isLongPaste, pasteClipboardAsFile, renameAttachment,
} from "./pasted-text.js";
import { AttachChip } from "./AttachChip.jsx";
import { formatShortcut, isMac } from "../../data/util/shortcut.js";
import {
  SEND_BUTTON_INITIAL, sendButtonEvent, reduceContentSendActivation,
} from "../../data/composer-send-button.js";
import {
  compositionEnded, compositionInputDiscarded, compositionStarted,
  compositionSubmitted, newCompositionState, shouldDiscardLateCompositionInput,
  valueBeforeLateCompositionInput,
} from "../../data/composer-composition.js";
import { createPortal } from "preact/compat";
import { SendLater, SendLaterButton } from "../../components/Tasks/SendLater.jsx";
import { MobileSheet } from "../mobile/MobileSheet/MobileSheet.jsx";
import { QuoteTray } from "../../components/Quote/Quote.jsx";
import { PreviewRefTray } from "../../components/LivePreview/PreviewRefTray.jsx";
import { clearPreviewRef, setPreviewRef } from "../../data/preview-ref.js";
import { feedbackMessage } from "../../data/util/preview-reference.js";
import { serializeQuotes, clearQuotes, removeQuotes, addQuote, hydrateQuotes } from "../../data/quotes.js";
import "./Composer.css";

// Composer — the conversation input. Markup and CSS are the catalogue's
// (catalog/zones-lab.jsx `Composer`, zones-lab.css the `.zl-composer` /
// `.zl-dock` / `.zl-ta` / `.zl-attach` / `.zl-send` block), MOVED here rather
// than imitated: the classes travelled with the rules, so the slab IS the
// accepted design instead of a translation of it. The catalogue imports this
// component now, which is what makes one definition rather than two.
//
// What is NOT the catalogue's is everything the prototype never had, grafted
// on top: send / queue / slash / @-mention / attachments / dictation / the
// draft that survives a reload / the anti-double-send barrier.
//
// TWO ROWS. The text takes a row of its own and the controls live under it,
// always, in both densities. The pill used to have room for exactly one
// control at its end, so on the phone that button was the mic OR Send — and
// with tap-to-record, the moment there was a draft the mic was gone.
// Dictating, fixing a word and dictating some more is the natural way to use
// it, so the mic and Send each have a permanent seat now and a tap always
// means one thing. Send is never peach — peach is the message the text
// becomes after this button.
//
// Stop is NOT here. This slab holds what the owner is about to say; stopping
// the agent is a verb of the row above it, the LiveBar, which is the one that
// says the agent is working. Esc still stops from the keyboard (below). The
// two used to share this row and, with the mic recording, put two red squares
// side by side that meant opposite things (stop the AGENT / stop MY mic).
//
// Subagent steering: when `steer` is set ({ jobId, name, onRebound }) the
// composer becomes a STEER box for a live subagent. It stays visually IDENTICAL
// to the normal composer — the subagent view's header identifies who you're
// writing to, and its Stop lives there too. Enter routes the text through
// steerSubagent instead of sendMessage, and there is no queue/slash/shell
// semantics (those belong to the parent run).
//
// `plusActions` turns the `+` into a menu instead of a direct file picker: the
// surface that hosts the composer contributes the extra entries that belong
// next to Attach files there. Only the phone passes any (Live preview, which
// has no room of its own since the mobile header is gone); on the desktop the
// prop stays empty and `+` opens the picker with a single tap, as before.

function AttachIcon({ size = 18 }) {
  return (
    <svg viewBox="0 0 16 16" width={size} height={size} aria-hidden="true">
      <path d="M8 3.5v9M3.5 8h9" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" />
    </svg>
  );
}

function SendIcon() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M8 13V3.5M8 3.5L3.8 7.7M8 3.5l4.2 4.2" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

const MAX_ATTACHMENTS = 8;

// No allow-list. The old one was a list of extensions, and it never defended
// anything: `accept` only filters what the file picker offers you, and the
// server validates size and count but no format at all -- anything that
// arrives is stored and the agent can read it. All it did was hide a .key, an
// .odp or whatever else the phone reported with a MIME type nobody enumerated,
// and send the owner to scp a file he could have attached.
const ATTACH_ACCEPT = '*/*';

// Per-session input history (survives re-renders, not a page reload). Ported
// from InputBar: getHistory/pushHistory + cursorRow drive the ↑/↓ recall.
const sessionHistories = new Map();
function getHistory(id) {
  if (!sessionHistories.has(id)) sessionHistories.set(id, { entries: [], idx: -1, draft: "" });
  return sessionHistories.get(id);
}
const MAX_HISTORY = 100;

// The mirror paints behind the textarea and has to show the same slice of text:
// it follows the textarea's scroll and is as wide as its text area (a visible
// scrollbar takes width the text then wraps around).
function syncMirrorGeometry(el, mirror) {
  if (!el || !mirror) return;
  if (el.clientWidth) mirror.style.width = `${el.clientWidth}px`;
  mirror.scrollTop = el.scrollTop || 0;
}

export function keepCommandSuggestionVisible(list, index) {
  const item = list?.children?.[index];
  if (!item) return;
  const top = item.offsetTop;
  const bottom = top + item.offsetHeight;
  if (top < list.scrollTop) {
    list.scrollTop = top;
  } else if (bottom > list.scrollTop + list.clientHeight) {
    list.scrollTop = bottom - list.clientHeight;
  }
}

// How "redirect now" is NAMED on this device. Not formatShortcut: that labels
// the modifier Alt off Mac (it avoids Ctrl for browser chords), but Alt+Enter
// is the plain queue; the chord that redirects is Ctrl+Enter there.
const REDIRECT_KEY = isMac ? "⌘⏎" : "Ctrl+⏎";

// Per-session unsent draft, persisted to localStorage so a reload (iOS evicts
// backgrounded PWAs freely) doesn't lose what you were typing. The prefix is
// deliberately DISTINCT from the old SPA's `moa-draft-` so the two frontends
// don't clobber each other's drafts while they coexist under /next.
export function Composer({ sessionId, session, shortPlaceholder = false, compact = false, steer = null, onSecret, transformMessage, onSent, plusActions = [], onFocusChange }) {
  const { skills, refreshSkills } = useSessionSkills(sessionId);
  const textareaRef = useRef(null);
  const attachInputRef = useRef(null);
  const restoreVoiceFocusRef = useRef(false);
  const sessionState = session?.state;
  // In steer mode the box targets a subagent, not the parent run — so it
  // must never enter the parent's "busy" affordances (Esc-aborts).
  // It always shows a Send button that fires a steer.
  const busy = sessionState === "running" && !steer;
  // A steer box only exists while its child runs, so what it sends is always
  // queued behind the child's current step and can always be a redirect.
  const steerJobId = steer?.jobId || null;
  const canRedirectSend = busy || !!steerJobId;
  const [hasText, setHasText] = useState(false);
  // Safari may emit pointercancel instead of the click that completes a touch
  // activation. The reducer records pointer identity and latches the terminal
  // event before invoking send, so stale attachments cannot be submitted twice.
  const contentSendActivationRef = useRef(SEND_BUTTON_INITIAL);
  const dispatchContentSendRef = useRef(null);
  // Whether the send being dispatched is the explicit "redirect now". It is
  // handed over by the dispatcher only when the activation reducer lets a send
  // through, and consumed (and cleared) at the top of handleSendInner before it
  // can await — so a send the reducer refused can never leave it set for the
  // next one.
  const redirectNextRef = useRef(false);
  const [contentSendPending, setContentSendPending] = useState(false);
  const compositionRef = useRef(newCompositionState());
  // The last normal DOM value lets us remove precisely one stale IME insertion
  // without erasing text typed for the next message after a successful send.
  const inputValueRef = useRef("");
  // Counts every write to the textarea that a send did not make itself: a queue
  // recall or abort restoring messages, a voice transcript, history recall, an
  // accepted suggestion. A send captures the count before awaiting the server
  // and only clears the box if it has not moved.
  //
  // Comparing the text instead is not enough: a recall restores the very
  // message that was just sent, so the two are equal by value.
  //
  // Writes go through writeComposer so a new one cannot forget to bump it —
  // the previous fix listed the routes by hand and missed four.
  const composerEpoch = useRef(0);
  // The text the highlight mirror paints, and the @owner/@session mentions the
  // draft holds. The textarea stays the source of truth for the text; the
  // mirror copy exists only so the highlight re-renders. `draftMentionsRef` is
  // the synchronous read for handlers, the state is for painting.
  const [mirrorText, setMirrorText] = useState("");
  const [draftMentions, setDraftMentionsState] = useState([]);
  const draftMentionsRef = useRef([]);
  const mirrorRef = useRef(null);
  const setDraftMentions = useCallback((next) => {
    draftMentionsRef.current = next;
    setDraftMentionsState(next);
    saveDraftMentions(sessionId, next);
  }, [sessionId]);
  const writeComposer = useCallback((el, value) => {
    if (!el) return;
    el.value = value;
    composerEpoch.current += 1;
    setMirrorText(value);
  }, []);


  // --- Slash command + @-mention suggestion state ---
  const [goalFlags, setGoalFlags] = useState([]);
  const [canTranscribe, setCanTranscribe] = useState(false);
  const [canTranscribeLive, setCanTranscribeLive] = useState(false);
  const [cmdSuggestions, setCmdSuggestions] = useState(null); // null = hidden
  const [cmdCursor, setCmdCursor] = useState(0);
  // The @ menu: { owners, sessions, files } — each group arrives on its own —
  // or null when hidden. `mentionItems` is the same data laid out in menu order.
  const [mentionGroups, setMentionGroups] = useState(null);
  const [mentionCursor, setMentionCursor] = useState(0);
  const mentionItems = flattenMentionGroups(mentionGroups);
  const cmdSuggestionsRef = useRef(null);
  const mentionAbortRef = useRef([]);
  const fileDebounceRef = useRef(null);

  useEffect(() => {
    if (!cmdSuggestions) return;
    keepCommandSuggestionVisible(cmdSuggestionsRef.current, cmdCursor);
  }, [cmdSuggestions, cmdCursor]);

  // --- Send later: the draft as a scheduled task (components/Tasks/SendLater) ---
  const [later, setLater] = useState(null); // null | { text }
  const canLater = !!sessionId && !steer;
  const openLater = useCallback(() => {
    // The quotes go with the text: the scheduled message is what Send would
    // have sent.
    const quotes = store.get().quoteDrafts?.[sessionId] || [];
    const text = serializeQuotes(quotes, (textareaRef.current?.value || "").trim());
    if (!canLater || !text.trim()) return;
    setLater((cur) => (cur ? null : { text }));
  }, [canLater, sessionId]);

  // --- Attachments ---
  const [attachments, setAttachments] = useState([]);
  // Slots reserved by in-flight addFiles calls, so two concurrent loads (e.g.
  // paste + picker) can't each independently reserve up to MAX and overshoot.
  const attachInFlightRef = useRef(0);

  // Fetch /goal flag metadata + transcription capability once (shared across
  // sessions and mounts via loadCapabilities). `transcribe` drives whether the
  // send button doubles as a push-to-talk mic.
  useEffect(() => {
    if (!sessionId) return undefined;
    let live = true;
    loadCapabilities()
      .then((caps) => {
        if (!live) return;
        setGoalFlags(Array.isArray(caps.goal_flags) ? caps.goal_flags : []);
        setCanTranscribe(!!caps.transcribe);
        setCanTranscribeLive(!!caps.transcribe_live);
      })
      .catch(() => {});
    return () => { live = false; };
  }, [sessionId]);

  const autoResize = useCallback(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = "0";
    el.style.height = Math.min(el.scrollHeight, 132) + "px";
    syncMirrorGeometry(el, mirrorRef.current);
  }, []);

  // A scheduled draft leaves the box once the server has it, and only if the
  // box still holds exactly what was scheduled: anything typed since stays.
  const clearScheduled = useCallback((text) => {
    const el = textareaRef.current;
    const quotes = store.get().quoteDrafts?.[sessionId] || [];
    if (!el || serializeQuotes(quotes, el.value.trim()).trim() !== String(text || "").trim()) return;
    clearQuotes(sessionId);
    writeComposer(el, "");
    inputValueRef.current = "";
    saveDraft(sessionId, "");
    setHasText(false);
    autoResize();
  }, [sessionId, autoResize, writeComposer]);

  // Some hosts reuse the same composer when switching sessions.
  useEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.value = loadDraft(sessionId);
    inputValueRef.current = el.value;
    setMirrorText(el.value);
    if (!steer) hydrateQuotes(sessionId);
    const mentions = steer ? [] : loadDraftMentions(sessionId);
    draftMentionsRef.current = mentions;
    setDraftMentionsState(mentions);
    setHasText(!!el.value.trim());
    setCmdSuggestions(null);
    setMentionGroups(null);
    setAttachments([]);
    autoResize();
  }, [sessionId, autoResize]);

  const pushHistory = useCallback((text) => {
    if (!sessionId) return;
    const h = getHistory(sessionId);
    if (h.entries.length === 0 || h.entries[h.entries.length - 1] !== text) {
      h.entries.push(text);
      if (h.entries.length > MAX_HISTORY) h.entries.splice(0, h.entries.length - MAX_HISTORY);
    }
    h.idx = -1;
    h.draft = "";
  }, [sessionId]);

  // --- Dequeue steers (recall to input for editing) ---
  // Alt+↑ is one of the two triggers of THE recall; the other is the marker at
  // the end of the transcript. The work — cancel the queue server-side, put the
  // combined text back in order, report the images that cannot come back — is
  // recallQueuedSteers', shared with that marker, and the text lands here
  // through the composerDrops handoff below, the same way Stop's does.
  // In steer mode the queue is the child's, and it comes back to this box.
  const handleDequeueSteers = useCallback(() => {
    if (!sessionId) return;
    if (steerJobId) recallSubagentQueue(sessionId, steerJobId);
    else recallQueuedSteers(sessionId);
  }, [sessionId, steerJobId]);

  // --- Slash command suggestions ---
  // Recomputes the popup from the textarea's current value/cursor. Ported from
  // InputBar.updateSuggestions, with the filtering/matching logic factored out
  // to data/composer-suggest.js (slashSuggestions).
  const updateSuggestions = useCallback(() => {
    const el = textareaRef.current;
    if (!el) return;
    // Typing "/" is the moment the list matters: re-read it (throttled) so a
    // skill created while this session was open can appear without a restart.
    if (el.value.startsWith('/')) refreshSkills();
    setCmdSuggestions(slashSuggestions(el.value, el.selectionStart, goalFlags, skills));
    setCmdCursor(0);
  }, [goalFlags, skills, refreshSkills]);

  // --- @ menu: Owners, Sessions, Files ---
  const cancelMentionRequests = useCallback(() => {
    for (const controller of mentionAbortRef.current) controller.abort();
    mentionAbortRef.current = [];
  }, []);

  // Cleanup on unmount.
  useEffect(() => {
    return () => {
      cancelMentionRequests();
      clearTimeout(fileDebounceRef.current);
    };
  }, [cancelMentionRequests]);

  // Each group paints when ITS request lands: a slow file listing never holds
  // back the owners (a store read, so instant) or the sessions.
  const updateMentionSuggestions = useCallback(() => {
    const el = textareaRef.current;
    if (!el || !sessionId) return;
    const mention = findMentionToken(el.value, el.selectionStart);
    if (!mention) {
      cancelMentionRequests();
      setMentionGroups(null);
      return;
    }

    cancelMentionRequests();
    // "@dir/" is a folder being browsed: files only. A steer box writes to a
    // subagent, which has nobody to mention.
    const wantsPeople = !steer && !mention.filter.includes('/');
    const owners = wantsPeople
      ? ownerSuggestions(store.get().owners?.list, mention.filter, { excludeSessionId: sessionId })
      : [];
    setMentionGroups((prev) => ({ owners, sessions: wantsPeople ? (prev?.sessions || []) : [], files: prev?.files || [] }));
    setMentionCursor(0);

    const request = (path, onRows) => {
      const controller = new AbortController();
      mentionAbortRef.current.push(controller);
      fetch(`/api/sessions/${sessionId}/${path}`, {
        signal: controller.signal,
        headers: { 'X-Moa-Request': '1' },
      })
        .then(r => (r.ok ? r.json() : []))
        .then(rows => { if (!controller.signal.aborted) onRows(Array.isArray(rows) ? rows : []); })
        .catch(() => {}); // aborted or network error
    };
    const q = encodeURIComponent(mention.filter);
    request(`files?q=${q}&limit=50`, (files) => setMentionGroups((g) => ({ ...(g || {}), files })));
    if (wantsPeople) {
      request(`mention-sessions?q=${q}&limit=5`, (rows) => (
        setMentionGroups((g) => ({ ...(g || {}), sessions: sessionSuggestions(rows) }))
      ));
    }
  }, [sessionId, steer, cancelMentionRequests]);

  const acceptFileMention = useCallback((path, isDir) => {
    const el = textareaRef.current;
    if (!el) return;
    const { value, cursor, retrigger } = computeMentionInsertion(el.value, el.selectionStart, path, isDir);
    writeComposer(el, value);
    el.selectionStart = el.selectionEnd = cursor;
    setMentionGroups(null);
    if (retrigger) setTimeout(updateMentionSuggestions, 50); // navigate into directory
    el.dispatchEvent(new Event('input', { bubbles: true }));
    // Entering a folder keeps browsing: a programmatic focus() would raise the
    // iOS keyboard on every pick. The menu's mousedown preventDefault already
    // leaves an open keyboard open, so only a final file takes focus back.
    if (!isDir) el.focus();
  }, [updateMentionSuggestions]);

  // An owner or a session keeps its "@" and gets its label plus a space. Like a
  // folder it never calls focus(): the menu's mousedown preventDefault already
  // leaves the keyboard as it was.
  const acceptLabelMention = useCallback((item) => {
    const el = textareaRef.current;
    if (!el) return;
    const mention = pickMention(item, draftMentionsRef.current);
    const { value, cursor } = computeLabelInsertion(el.value, el.selectionStart, mention.label);
    writeComposer(el, value);
    el.selectionStart = el.selectionEnd = cursor;
    setMentionGroups(null);
    setDraftMentions([...draftMentionsRef.current.filter((m) => m.label !== mention.label), mention]);
    el.dispatchEvent(new Event('input', { bubbles: true }));
  }, [writeComposer, setDraftMentions]);

  const acceptMention = useCallback((item) => {
    if (item.kind === 'file') acceptFileMention(item.path, item.is_dir);
    else acceptLabelMention(item);
  }, [acceptFileMention, acceptLabelMention]);

  const acceptSuggestion = useCallback((cmd) => {
    const el = textareaRef.current;
    if (!el) return;
    if (cmd.__flag) {
      const val = el.value;
      const cursor = el.selectionStart;
      let tokenStart = cursor;
      while (tokenStart > 0 && val[tokenStart - 1] !== ' ') tokenStart--;
      const before = val.slice(0, tokenStart);
      const after = val.slice(cursor);
      writeComposer(el, before + cmd.name + ' ' + after);
      const newPos = before.length + cmd.name.length + 1;
      el.selectionStart = el.selectionEnd = newPos;
      el.focus();
      el.dispatchEvent(new Event('input', { bubbles: true }));
      setCmdSuggestions(null);
      return;
    }
    if (cmd.args) {
      writeComposer(el, '/' + cmd.name + ' ');
      setCmdSuggestions(null);
      el.focus();
      // Mirror the flag branch: fire input so the draft/hasText/autoResize
      // stay in sync (a reload before the next keystroke would otherwise lose
      // the just-picked command).
      el.dispatchEvent(new Event('input', { bubbles: true }));
    } else {
      writeComposer(el, '/' + cmd.name);
      setCmdSuggestions(null);
      dispatchContentSendRef.current?.(sendButtonEvent.keyActivate());
    }
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  // --- Attachments ---
  // `pastedText` marks the documents made from pasted text: they keep the
  // original so "Paste as text" can hand it back.
  const addFiles = useCallback(async (fileList, { pastedText } = {}) => {
    const files = Array.from(fileList || []);
    if (files.length === 0) return;

    // Reserve slots atomically against both the committed attachments and any
    // still-processing ones, so concurrent addFiles calls can't jointly exceed
    // MAX_ATTACHMENTS.
    const room = MAX_ATTACHMENTS - attachments.length - attachInFlightRef.current;
    if (room <= 0) {
      addToast({ title: 'Too many attachments', detail: `Max ${MAX_ATTACHMENTS} per message`, type: 'info' });
      return;
    }
    const toProcess = files.slice(0, room);
    if (files.length > toProcess.length) {
      addToast({ title: 'Too many attachments', detail: `Max ${MAX_ATTACHMENTS} per message`, type: 'info' });
    }

    attachInFlightRef.current += toProcess.length;
    const results = [];
    try {
      for (const file of toProcess) {
        try {
          results.push(await processFile(file));
        } catch (e) {
          addToast({ title: 'Attachment error', detail: e.message, type: 'error' });
        }
      }
    } finally {
      attachInFlightRef.current -= toProcess.length;
    }
    if (results.length > 0) {
      const added = pastedText == null ? results : results.map((r) => ({ ...r, pastedText }));
      setAttachments((prev) => [...prev, ...added]);
    }
  }, [attachments.length]);

  const renameAttachmentAt = useCallback((idx, typed) => {
    setAttachments((prev) => renameAttachment(prev, idx, typed));
  }, []);

  // "Paste as text": drop the document and put the original text back at the
  // caret, exactly as copied.
  const pasteAttachmentAsText = useCallback((idx) => {
    const a = attachments[idx];
    const el = textareaRef.current;
    if (!a || a.pastedText == null || !el) return;
    const start = el.selectionStart ?? el.value.length;
    const end = el.selectionEnd ?? start;
    const next = insertLiteral(el.value, start, end, a.pastedText);
    writeComposer(el, next.value);
    el.selectionStart = el.selectionEnd = next.caret;
    setAttachments((prev) => prev.filter((_, i) => i !== idx));
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.focus();
  }, [attachments, writeComposer]);

  const attachTextAsFile = useCallback((text) => {
    addFiles([buildPastedFile(text, attachments.map((a) => a.name))], { pastedText: text });
  }, [addFiles, attachments]);

  const handlePasteAsFile = useCallback(() => {
    pasteClipboardAsFile({
      clipboard: typeof navigator !== "undefined" ? navigator.clipboard : null,
      attach: attachTextAsFile,
      toast: addToast,
    });
  }, [attachTextAsFile]);

  const removeAttachment = useCallback((idx) => {
    setAttachments((prev) => prev.filter((_, i) => i !== idx));
  }, []);

  const [plusMenuOpen, setPlusMenuOpen] = useState(false);
  // Never leave the menu hanging over another screen: a session switch remounts
  // this composer, and a send closes it below.
  useEffect(() => { setPlusMenuOpen(false); }, [sessionId]);

  const handleAttachClick = useCallback(() => {
    attachInputRef.current?.click();
  }, []);

  const handleAttachChange = useCallback((e) => {
    addFiles(e.target.files);
    e.target.value = ''; // allow re-selecting the same file
  }, [addFiles]);

  // Something shared into moa from another app, routed to THIS session by the
  // share picker (data/share.js). It lands exactly where a picked file lands —
  // an attachment chip, plus the shared text at the caret — and nothing is
  // sent: the owner writes what to do with it and presses send himself.
  //
  // Not a prop: the choice is made in an overlay that has no path to this
  // component, and the chosen session's composer may not be mounted yet (a
  // saved session is resumed first). The store is the handoff; the drop is
  // consumed on arrival so a re-render cannot place it twice.
  // A steer box takes only the drops addressed to it (its child's recalled
  // queue): shares and the parent's own recalls belong to the parent's box.
  const dropKey = sessionId && steerJobId ? subagentComposerKey(sessionId, steerJobId) : sessionId;
  const drop = useStore((s) => (dropKey ? s.composerDrops[dropKey] : null));
  useEffect(() => {
    if (!drop || !dropKey) return;
    consumeComposerDrop(dropKey);
    if (drop.text) {
      const el = textareaRef.current;
      if (el) {
        writeComposer(el, appendSharedText(el.value, drop.text));
        // A rewound message brings its mentions back highlighted; the server
        // vouched for the sessions among them (data/rewind-edit.js).
        if (!steer && drop.mentions?.length) {
          const keep = draftMentionsRef.current.filter((m) => !drop.mentions.some((d) => d.label === m.label));
          setDraftMentions([...keep, ...drop.mentions]);
        }
        setHasText(!!el.value.trim());
        saveDraft(sessionId, el.value);
        autoResize();
        // A recalled queue (Stop) puts the owner back in the box to edit it;
        // a share does not steal focus, the owner is still choosing.
        if (drop.focus) {
          el.focus();
          el.selectionStart = el.selectionEnd = el.value.length;
        }
      }
    }
    if (drop.files?.length && !steer) addFiles(drop.files);
    if (drop.quotes?.length && !steer) {
      // A rewound or recalled message gets its quotes back as rows. The box
      // holds six; say so rather than drop the rest silently.
      const lost = drop.quotes.filter((q) => !addQuote(sessionId, q)).length;
      if (lost > 0) addToast({ sessionId, title: "Some quotes did not fit", detail: `${lost} more than the 6 a message can carry.`, type: "info" });
      if (drop.focus) textareaRef.current?.focus();
    }
  }, [drop, dropKey, sessionId, steer, addFiles, autoResize, writeComposer, setDraftMentions]);

  const handlePaste = useCallback((e) => {
    const files = Array.from(e.clipboardData?.files || []).filter((f) => f.type.startsWith('image/'));
    if (files.length > 0) {
      e.preventDefault();
      addFiles(files);
      return;
    }

    // A long text becomes a document. Not in a steer box (it sends no
    // attachments), not when the message is already full, and not when it is
    // a /secret command: those keep pasting inline, text intact.
    const long = e.clipboardData?.getData("text/plain");
    const hasRoom = attachments.length + attachInFlightRef.current < MAX_ATTACHMENTS;
    if (!steer && hasRoom && isLongPaste(long) && interceptSecretCommand(long.trim()) === null) {
      e.preventDefault();
      attachTextAsFile(long);
      return;
    }

    // Native text pastes subsequently emit input, which performs the same
    // check. Remove an old draft now as well, before the browser inserts a
    // recognized /secret command into the textarea.
    const pasted = e.clipboardData?.getData("text/plain");
    const el = textareaRef.current;
    if (pasted && el) {
      const start = el.selectionStart ?? el.value.length;
      const end = el.selectionEnd ?? start;
      const nextValue = el.value.slice(0, start) + pasted + el.value.slice(end);
      if (interceptSecretCommand(nextValue.trim()) !== null) saveDraft(sessionId, "");
    }
  }, [addFiles, attachTextAsFile, attachments.length, steer, sessionId]);

  // --- Send / enqueue ---
  // Ported from InputBar.handleSendInner. Slash commands and shell escapes are
  // text-only (attaching files to them doesn't make sense — the server would
  // reject/ignore them anyway); everything else goes through sendMessage, which
  // is the single source of truth for the send-vs-enqueue decision (an idle/
  // errored session runs the message and starts a run; a busy session mints a
  // steer chip, optimistic and reconciled by id).
  const handleSendInner = useCallback(async (el) => {
    const redirect = redirectNextRef.current;
    redirectNextRef.current = false;
    if (!el || !sessionId) return;
    const text = el.value.trim();
    const atts = attachments;
    const hasQuotes = !steer && (store.get().quoteDrafts?.[sessionId] || []).length > 0;
    const hasPreviewRef = !steer && !!store.get().previewRefs?.[sessionId];
    if (!text && atts.length === 0 && !hasQuotes && !hasPreviewRef) return;

    // This client-only command is deliberately intercepted before generic
    // slash handling. It carries aliases only; values are typed exclusively in
    // SecretBatch's local password inputs and never enter this textarea's
    // draft/history lifecycle.
    const secretCommand = interceptSecretCommand(text);
    if (secretCommand !== null) {
      // Clear this before validating: every /secret invocation may contain an
      // accidentally typed value and must never enter composer history or its
      // persisted localStorage draft.
      el.value = secretCommand.composerDraft;
      setMirrorText(el.value);
      saveDraft(sessionId, secretCommand.composerDraft);
      setHasText(false);
      setCmdSuggestions(null);
      setMentionGroups(null);
      autoResize();
      if (atts.length > 0) {
        addToast({ title: 'Cannot attach files here', detail: 'Remove the attachments before storing secrets', type: 'info' });
        return;
      }
      if (steer) {
        addToast({ title: 'Refused /secret command', detail: 'Secrets can only be staged from the main conversation composer. The command was discarded; rotate a value if you typed one.', type: 'error' });
        return;
      }
      if (secretCommand.error) {
        addToast({ title: 'Refused /secret command', detail: `${secretCommand.error} The command was discarded; rotate a value if you typed one.`, type: 'error' });
        return;
      }
      onSecret?.(secretCommand.aliases);
      return;
    }

    // Steer mode: everything the user types goes to the live subagent as a
    // steer. No slash/shell/queue semantics, no attachments (the subagent steer
    // endpoint is text-only). The message shows up in the child's transcript
    // when the child takes it into its context and the server echoes the steer
    // back over the socket; if the subagent already finished, we rebound to the
    // parent.
    if (steer && steer.jobId) {
      if (!text) return;
      const steerEpoch = composerEpoch.current;
      try {
        const res = await steerSubagent(sessionId, steer.jobId, text, { redirect });
        // The server answers whether the child actually took the message; a
        // 200 alone does not mean it was queued. A refused steer must leave the
        // text where the user can resend it rather than silently empty the box.
        if (res && res.queued === false) throw new Error('the subagent did not accept the message');
        pushHistory(text);
        // Same ownership rule as an ordinary send: history recall or an
        // accepted suggestion during the round-trip means the box is no longer
        // this steer's to empty.
        if (!sendMayClear(steerEpoch, composerEpoch.current)) return;
        el.value = '';
        setMirrorText('');
        saveDraft(sessionId, '');
        setHasText(false);
        setCmdSuggestions(null);
        setMentionGroups(null);
        setAttachments([]);
        autoResize();
      } catch (e) {
        console.error('Steer failed:', e);
        if (steer.onRebound) steer.onRebound();
        addToast({ sessionId, title: 'Steer not delivered', detail: String(e.message || e), type: 'error' });
      }
      return;
    }

    if ((text.startsWith('/') || text.startsWith('!')) && atts.length > 0) {
      addToast({ title: 'Cannot attach files here', detail: 'Remove the attachments first, or send them in a separate message', type: 'info' });
      return;
    }

    const sendEpoch = composerEpoch.current;
    const clearSentComposer = () => {
      // Only clear what this send is entitled to clear. An ordinary message
      // waits for the server response before emptying the box, and in that gap
      // the textarea can legitimately hold something else: a queue recall
      // restoring its messages, or an abort dumping them back. Wiping it
      // blindly destroyed text the user never sent — that is how a queued
      // message could vanish from both the server and the screen at once.
      if (!sendMayClear(sendEpoch, composerEpoch.current)) return;
      // Safari can deliver a composition input after the Enter that submitted
      // it. Its epoch identifies it as stale without rejecting a later, new
      // composition.
      compositionRef.current = compositionSubmitted(compositionRef.current);
      el.value = '';
      inputValueRef.current = '';
      setMirrorText('');
      setDraftMentions([]);
      saveDraft(sessionId, '');
      setHasText(false);
      setCmdSuggestions(null);
      setMentionGroups(null);
      setAttachments([]);
      autoResize();
    };

    // Commands and shell escapes retain their established immediate-clear
    // semantics. Ordinary content waits for the server response below, so a
    // rejected attachment send remains a real retry rather than empty text.
    if (text.startsWith('/') || text.startsWith('!')) {
      if (text) pushHistory(text);
      clearSentComposer();
    }

    // Detect slash commands.
    if (text.startsWith('/')) {
      // Mobile keyboards autocorrect a typed "--" into an em/en-dash ("—"/"–"),
      // which breaks flag parsing (/goal … --max 3). Normalize a dash that
      // starts a token back into "--"; a real em-dash inside prose is left
      // untouched.
      const normalized = normalizeDashes(text);
      const commandName = normalized.trim().split(/\s+/, 1)[0].replace(/^\//, '').toLowerCase();
      const hasDeferredOutcome = commandName === 'compact' || commandName === 'prepare-compact';

      // While the session is occupied (running / permission) OR the queue rail
      // is non-empty, a command is classified by policy (mirrors the server's
      // requireIdle + ClassifyCommand gate): reject commands that can't run
      // mid-run, and enqueue "queue" commands as a barrier with an optimistic
      // command chip so they run in strict send order at the next idle point.
      // An idle session with an empty queue runs everything immediately.
      const sessNow = store.get().sessions[sessionId];
      const queueNonEmpty = !!sessNow?.pendingSteers?.length;
      const occupied = sessionState === 'running' || sessionState === 'permission';
      let optimisticCmd = null;
      let cmdId = '';
      if (occupied || queueNonEmpty) {
        const policy = classifyCommand(normalized, skills);
        if (policy === POLICY_REJECT) {
          addToast({ title: 'Cannot run this now', detail: `${normalized.split(/\s+/)[0]} can't run while the agent is working — stop it first.`, type: 'info' });
          return;
        }
        if (policy === POLICY_QUEUE) {
          // Optimistic command chip: minted client-side so it has an
          // authoritative identity before the POST returns (the server echoes
          // the same ID on command_queued). Reconciled by ID like a steer chip.
          cmdId = newSteerId();
          optimisticCmd = { id: cmdId, text: normalized, command: true };
          const steers = sessNow?.pendingSteers || [];
          updateSession(sessionId, { pendingSteers: [...steers, optimisticCmd] });
        }
      }

      try {
        const result = await execCommand(sessionId, normalized, cmdId);
        if (optimisticCmd) {
          if (result && result.queued && result.id) {
            // Enqueued as a barrier under the ID the server echoes: confirm the
            // chip if it's still there (a concurrent command_dequeued may
            // already have removed it); never resurrect.
            const cur = store.get().sessions[sessionId];
            const list = cur?.pendingSteers;
            if (list && list.some((s) => s.id === cmdId)) {
              updateSession(sessionId, {
                pendingSteers: list.map((s) => (s.id === cmdId ? { ...s, confirmed: true } : s)),
              });
            }
            return; // queued — no immediate outcome to surface
          }
          // Either the command was ACCEPTED AND STARTED now (queued without an
          // ID: /compact, whose outcome arrives as WS events), or it ran
          // immediately because the run ended before the POST landed
          // (queued:false). Neither will produce a command_dequeued, so the
          // optimistic chip must be retired here or it stays forever.
          const cur = store.get().sessions[sessionId];
          if (cur?.pendingSteers) {
            const kept = cur.pendingSteers.filter((s) => s !== optimisticCmd);
            updateSession(sessionId, { pendingSteers: kept.length > 0 ? kept : null });
          }
          if (result && result.queued) return; // started — the outcome is not in this response
        } else if (result && result.queued) {
          return; // enqueued or started server-side without an optimistic chip
        }
        if (text.startsWith('/verify') && result) {
          // Verify ran — surface the pass/fail outcome (the spinner is driven
          // by the AutoVerify WS events).
          addToast({
            title: result.ok ? 'Verify passed' : 'Verify failed',
            detail: result.message,
            type: result.ok ? 'done' : 'error',
          });
        } else if (text.startsWith('/rename') && result && result.ok) {
          // Reflect the new title immediately; the poll would otherwise lag
          // (up to 15s on mobile). The server has already persisted it.
          const title = result.message.replace(/^renamed to:\s*/, '');
          updateSession(sessionId, { title });
        } else if (text.startsWith('/schedule') && result && result.ok) {
          // The command changes nothing in the transcript, so its answer (the
          // id, the time, the list) is the only confirmation there is.
          addToast({ title: 'Schedule', detail: result.message, type: 'info', duration: 15000, scrollDetail: true });
        } else if (result && !result.ok) {
          addToast({ title: 'Command failed', detail: result.message, type: 'error' });
        }
      } catch (e) {
        // Roll back the optimistic command chip: a rejected enqueue (e.g. 503
        // queue full, or a network error) must not leave a phantom chip.
        if (optimisticCmd) {
          const cur = store.get().sessions[sessionId];
          if (cur?.pendingSteers) {
            const kept = cur.pendingSteers.filter((s) => s !== optimisticCmd);
            updateSession(sessionId, { pendingSteers: kept.length > 0 ? kept : null });
          }
        }
        // Only deferred compaction commands can still report their outcome over
        // the socket after a dead request. Other commands have no such terminal
        // event, so hiding their transport error would lose the only feedback.
        if (hasDeferredOutcome && e?.status == null) return;
        addToast({ title: 'Command error', detail: e.message, type: 'error' });
      }
      return;
    }

    // Shell escape: !! = silent (user-only), ! = context (sent with next message)
    if (text.startsWith('!')) {
      const silent = text.startsWith('!!');
      const command = (silent ? text.slice(2) : text.slice(1)).trim();
      if (!command) return;
      try {
        await execShell(sessionId, command, silent);
      } catch (e) {
        addToast({ title: 'Shell error', detail: e.message, type: 'error' });
      }
      return;
    }

    // The agent gets the comment plus the block that says who each @mention
    // is, built from what is STILL written (a hand-edited label is dropped) and
    // with the roster's current title/state. Queue and steer carry the same
    // text. Nothing mentioned, nothing appended: the text is what was typed.
    const quotes = steer ? [] : store.get().quoteDrafts?.[sessionId] || [];
    const previewRef = steer ? null : store.get().previewRefs?.[sessionId] || null;
    const typed = transformMessage ? transformMessage(text) : previewRef ? feedbackMessage(text, previewRef) : text;
    const body = serializeQuotes(quotes, typed);
    const mentions = withLiveMeta(draftMentionsRef.current, {
      owners: store.get().owners?.list,
      sessions: store.get().sessions,
    });
    const block = mentionsBlock(text, mentions, { ownerConversation: session?.kind === 'owner' });
    const sessionIds = block ? sessionMentionIds(text, mentions) : [];

    // Slash commands and !shell returned above, so only a message to the agent
    // can be a redirect.
    const options = {
      ...(sessionIds.length > 0 ? { sessionMentions: sessionIds } : {}),
      ...(redirect ? { redirect: true } : {}),
    };
    try {
      await sendMessage(
        sessionId,
        block ? body.replace(/\s+$/, '') + block : body,
        atts,
        ...(Object.keys(options).length > 0 ? [options] : []),
      );
      if (text) pushHistory(text);
      clearSentComposer();
      if (!steer) removeQuotes(sessionId, quotes.map((x) => x.key));
      if (previewRef) clearPreviewRef(sessionId);
      onSent?.();
    } catch (e) {
      console.error('Send failed:', e);
      // sendMessage already rolled back the optimistic echo/chip; surface the
      // reason (e.g. a 400) so it's not silent.
      addToast({ sessionId, title: 'Message not sent', detail: `${String(e.message || e)} Your text and attachments are still here; you can retry.`, type: 'error' });
    }
  }, [sessionId, sessionState, session?.kind, attachments, pushHistory, autoResize, steer, onSecret, transformMessage, onSent, setDraftMentions]);

  const handleSend = useCallback(() => {
    setPlusMenuOpen(false);
    return handleSendInner(textareaRef.current);
  }, [handleSendInner]);
  const finishContentSend = useCallback(() => {
    const { state } = reduceContentSendActivation(
      contentSendActivationRef.current,
      sendButtonEvent.sendFinished(),
    );
    contentSendActivationRef.current = state;
    setContentSendPending(false);
  }, []);
  const dispatchContentSendActivation = useCallback((event, { redirect = false } = {}) => {
    const { state, actions } = reduceContentSendActivation(contentSendActivationRef.current, event);
    contentSendActivationRef.current = state;
    if (actions.some((action) => action.type === "send")) {
      redirectNextRef.current = redirect;
      // The reducer sets sendInFlight synchronously above, before this async
      // handler can observe the current attachments. Every later DOM event is
      // inert until this exact invocation has completed.
      setContentSendPending(true);
      void Promise.resolve(handleSend()).finally(finishContentSend);
    } else if (contentSendActivationRef.current.sendInFlight) {
      addToast({ sessionId, title: 'Message is still sending', detail: 'Wait for the request to finish before sending again.', type: 'info' });
    }
  }, [handleSend, finishContentSend, sessionId]);
  dispatchContentSendRef.current = dispatchContentSendActivation;
  const handleContentSendPointerDown = useCallback((e) => {
    if (e.button != null && e.button !== 0) return;
    dispatchContentSendActivation(sendButtonEvent.pointerDown(e.pointerId));
  }, [dispatchContentSendActivation]);
  const handleContentSendPointerUp = useCallback((e) => {
    dispatchContentSendActivation(sendButtonEvent.pointerUp(e.pointerId));
  }, [dispatchContentSendActivation]);
  const handleContentSendPointerCancel = useCallback((e) => {
    dispatchContentSendActivation(sendButtonEvent.pointerCancel(e.pointerId));
  }, [dispatchContentSendActivation]);
  const handleContentSendClick = useCallback(() => {
    dispatchContentSendActivation(sendButtonEvent.click());
  }, [dispatchContentSendActivation]);
  const handleContentSendKeyDown = useCallback((e) => {
    if (e.repeat || (e.key !== "Enter" && e.key !== " ")) return;
    e.preventDefault();
    dispatchContentSendActivation(sendButtonEvent.keyActivate());
  }, [dispatchContentSendActivation]);
  // --- Voice / push-to-talk ---
  // The draft and caret when recording began. The field is read-only while
  // the live preview covers it, so the final transcript lands where the
  // preview was shown, replacing it whole.
  const voiceAnchorRef = useRef(null);
  // The words heard so far (live preview), null when there is nothing to show.
  const [livePreview, setLivePreview] = useState(null);
  // Voice messages on their way, per session: the server is transcribing and
  // sending them.
  const [voiceSending, setVoiceSending] = useState({});
  const sessionIdRef = useRef(sessionId);
  sessionIdRef.current = sessionId;

  // insertAtCursor drops transcribed text at the textarea caret (with a space
  // separator when needed), then fires input so drafts/hasText/autoResize/
  // suggestions stay in sync. Ported from InputBar.insertAtCursor.
  const insertAtCursor = useCallback((text) => {
    const el = textareaRef.current;
    if (!el) return;
    const anchor = voiceAnchorRef.current;
    voiceAnchorRef.current = null;
    setLivePreview(null);
    const held = anchor && anchor.value === el.value;
    const start = held ? anchor.start : el.selectionStart;
    const end = held ? anchor.end : el.selectionEnd;
    const before = el.value.substring(0, start);
    const after = el.value.substring(end);
    const sep = before.length > 0 && !/\s$/.test(before) ? ' ' : '';
    writeComposer(el, before + sep + text + after);
    const newPos = start + sep.length + text.length;
    el.selectionStart = el.selectionEnd = newPos;
    if (restoreVoiceFocusRef.current) el.focus();
    restoreVoiceFocusRef.current = false;
    el.dispatchEvent(new Event('input', { bubbles: true }));
  }, []);

  const captureVoiceFocus = useCallback((activeElement) => {
    restoreVoiceFocusRef.current = activeElement === textareaRef.current;
    const el = textareaRef.current;
    voiceAnchorRef.current = el
      ? { value: el.value, start: el.selectionStart ?? el.value.length, end: el.selectionEnd ?? el.value.length }
      : null;
    setLivePreview(null);
  }, []);

  const onVoiceError = useCallback((msg) => {
    setLivePreview(null);
    addToast({ title: 'Voice input', detail: msg, type: 'error' });
  }, []);

  const bumpVoiceSending = useCallback((sid, delta) => {
    setVoiceSending((prev) => {
      const next = { ...prev, [sid]: (prev[sid] || 0) + delta };
      if (next[sid] <= 0) delete next[sid];
      return next;
    });
  }, []);

  // sendVoiceAudio — the strip's ↑. The message is the one an ordinary send
  // would build (quotes, preview reference, @mention block) with the
  // transcript at the caret; the server transcribes and sends it, so the box
  // empties now. A failure puts everything back if the box is still empty.
  const sendVoiceAudio = useCallback(async ({ blob, filename }) => {
    const el = textareaRef.current;
    const sid = sessionId;
    const anchor = voiceAnchorRef.current;
    voiceAnchorRef.current = null;
    setLivePreview(null);
    if (!el || !sid || steer) return;
    const value = el.value;
    const held = anchor && anchor.value === value;
    const start = held ? anchor.start : value.length;
    const end = held ? anchor.end : value.length;
    const slot = '\u2063voice\u2063';
    const text = (value.slice(0, start) + slot + value.slice(end)).trim();
    const quotes = store.get().quoteDrafts?.[sid] || [];
    const previewRef = store.get().previewRefs?.[sid] || null;
    const typed = transformMessage ? transformMessage(text) : previewRef ? feedbackMessage(text, previewRef) : text;
    const body = serializeQuotes(quotes, typed);
    const mentions = withLiveMeta(draftMentionsRef.current, {
      owners: store.get().owners?.list,
      sessions: store.get().sessions,
    });
    const block = mentionsBlock(text, mentions, { ownerConversation: session?.kind === 'owner' });
    const sessionIds = block ? sessionMentionIds(text, mentions) : [];
    const [before, after = ''] = (block ? body.replace(/\s+$/, '') + block : body).split(slot);
    const atts = attachments;
    const heldMentions = draftMentionsRef.current;

    writeComposer(el, '');
    inputValueRef.current = '';
    setDraftMentions([]);
    saveDraft(sid, '');
    setHasText(false);
    setCmdSuggestions(null);
    setMentionGroups(null);
    setAttachments([]);
    if (quotes.length > 0) removeQuotes(sid, quotes.map((x) => x.key));
    if (previewRef) clearPreviewRef(sid);
    autoResize();
    const clearedEpoch = composerEpoch.current;

    bumpVoiceSending(sid, 1);
    try {
      const res = await sendVoiceMessage(sid, {
        audio: blob, filename, before, after, attachments: atts, sessionMentions: sessionIds,
      });
      const said = joinVoiceText(value.slice(0, start), res.text, value.slice(end)).trim();
      if (said) pushHistory(said);
      onSent?.();
    } catch (e) {
      // Only into a box nobody has written in since; otherwise the draft
      // would overwrite what the user did next.
      const here = sessionIdRef.current === sid && textareaRef.current === el;
      if (here && sendMayClear(clearedEpoch, composerEpoch.current) && !el.value) {
        writeComposer(el, value);
        el.selectionStart = el.selectionEnd = value.length;
        el.dispatchEvent(new Event('input', { bubbles: true }));
        setDraftMentions(heldMentions);
        setAttachments(atts);
      } else if (!here && value && !loadDraft(sid)) {
        saveDraft(sid, value);
      }
      for (const q of quotes) addQuote(sid, q);
      if (previewRef && !store.get().previewRefs?.[sid]) setPreviewRef(sid, previewRef);
      addToast({ sessionId: sid, title: 'Voice message not sent', detail: String(e?.message || e), type: 'error' });
    } finally {
      bumpVoiceSending(sid, -1);
    }
  }, [sessionId, session?.kind, steer, attachments, transformMessage, onSent, pushHistory, autoResize, setDraftMentions, bumpVoiceSending]);

  const {
    handlers: voiceHandlers, recording, transcribing: uploading, finishing,
    supported: voiceSupported, toggleFromShortcut, cancel: cancelVoice,
    send: sendVoice, getStream: getRecordingStream, capturing, meter,
  } = useVoiceGesture({
    sessionId,
    onTranscript: insertAtCursor,
    onError: onVoiceError,
    onRecordingStart: captureVoiceFocus,
    prepareMeter: prepareDictationMeter,
    // Live text only where repeated transcriptions are free (the plan).
    preview: canTranscribeLive,
    onPreview: setLivePreview,
    onAudio: sendVoiceAudio,
  });

  // ↑ while the draft is a /command or !shell: those are not messages, so
  // the recording is transcribed into the box instead.
  const handleVoiceSend = useCallback(() => {
    if (/^[/!]/.test((textareaRef.current?.value || '').trim())) voiceHandlers.onClick();
    else sendVoice();
  }, [voiceHandlers, sendVoice]);

  const handleVoiceCancel = useCallback(() => {
    voiceAnchorRef.current = null;
    setLivePreview(null);
    cancelVoice();
  }, [cancelVoice]);

  const transcribing = uploading || finishing;
  const voicePending = !!voiceSending[sessionId];
  const showLive = livePreview != null && (recording || transcribing);

  // Voice is usable only when the backend can transcribe AND the browser has a
  // MediaRecorder + mic (needs a secure context). Nothing else gates it: a
  // steer is typed in this same box, by the same thumb, and often while
  // walking — the one situation dictation exists for. The transcript lands in
  // the composer that asked for it (insertAtCursor writes THIS instance's
  // textarea, and useVoiceGesture holds one recorder per composer), so a
  // subagent's steer box cannot spill into the parent's.
  const canVoice = canTranscribe && voiceSupported;

  // --- Voice call ---
  // The call belongs to the app (data/voice-call-session.js): the owner row
  // can start it and the phone shows it full screen. Here it is a row and
  // the call button, which turns into the hang-up while this conversation is
  // on a call. Nothing the call produces is written into this box: the
  // minutes are a record in the conversation, and whatever the user typed
  // during the call stays exactly as typed.
  const call = useStore((s) => s.voiceCall);
  const callHere = call && call.sessionId === sessionId ? call : null;
  const callElsewhere = !!(call?.active && call.sessionId !== sessionId);
  const phoneLayout = useStore((s) => s.isMobile);
  // Never in steer mode: that box writes to a subagent, and a call is a
  // conversation with THIS session.
  const canCall = voiceCallSupported() && !steer && !!sessionId;

  const handleCallToggle = useCallback(() => {
    if (callHere?.active) hangupVoiceCall();
    else startVoiceCall(sessionId);
  }, [callHere?.active, sessionId]);

  // ⌘. (Mac) / Alt+. (elsewhere) toggles push-to-talk for the FOCUSED composer.
  // Ctrl is deliberately excluded (project rule: ⌘ on Mac / Alt elsewhere,
  // never Ctrl). Gated to this composer having focus so multi-pane layouts only
  // toggle the one you're typing in.
  useEffect(() => {
    if (!canVoice) return;
    const onKey = (e) => {
      if (!((e.metaKey || e.altKey) && !e.ctrlKey && e.key === '.')) return;
      const el = textareaRef.current;
      if (!el || document.activeElement !== el) return;
      e.preventDefault();
      toggleFromShortcut();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [canVoice, toggleFromShortcut]);

  // --- Stop / abort ---
  // Esc is the keyboard's Stop. The work (abort, restore only the steers the
  // server confirms it discarded) is stopRun's, shared with the LiveBar's
  // button; the restored text comes back through the composerDrops handoff
  // below, the same way a share lands, so both entry points fill the box the
  // same way.
  const handleStop = useCallback(() => {
    if (!sessionId) return;
    stopRun(sessionId).catch((e) => console.error("Cancel failed:", e));
  }, [sessionId]);

  // Returns the row the cursor is on (0-indexed) / total rows — ported from
  // InputBar to gate ↑/↓ history recall to the first/last line.
  const cursorRow = useCallback(() => {
    const el = textareaRef.current;
    if (!el) return 0;
    const before = el.value.substring(0, el.selectionStart);
    return (before.match(/\n/g) || []).length;
  }, []);

  const totalRows = useCallback(() => {
    const el = textareaRef.current;
    if (!el) return 1;
    return (el.value.match(/\n/g) || []).length + 1;
  }, []);

  const handleKey = useCallback((e) => {
    // Alt+ArrowUp: dequeue pending steers to input (parity with TUI).
    if (e.key === "ArrowUp" && e.altKey) {
      const queue = ownQueue(steerJobId ? subagentQueue(sessionId, steerJobId) : store.get().sessions[sessionId]?.pendingSteers);
      if (queue.length) {
        e.preventDefault();
        handleDequeueSteers({ fromKeyboard: true });
        return;
      }
    }

    // @ menu navigation (takes priority over cmd suggestions).
    if (mentionItems.length > 0) {
      const at = Math.min(mentionCursor, mentionItems.length - 1);
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        setMentionCursor(Math.max(0, at - 1));
        return;
      }
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        setMentionCursor(Math.min(mentionItems.length - 1, at + 1));
        return;
      }
      if (e.key === 'Tab' || (e.key === 'Enter' && !e.shiftKey)) {
        e.preventDefault();
        acceptMention(mentionItems[at]);
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        setMentionGroups(null);
        return;
      }
    }

    // Backspace right after a complete @mention removes the whole mention.
    if (e.key === 'Backspace' && draftMentionsRef.current.length > 0
      && !e.isComposing && !compositionRef.current.composing) {
      const el = textareaRef.current;
      if (el && el.selectionStart === el.selectionEnd) {
        const gone = backspaceMention(el.value, el.selectionStart, draftMentionsRef.current);
        if (gone) {
          e.preventDefault();
          writeComposer(el, gone.value);
          el.selectionStart = el.selectionEnd = gone.cursor;
          el.dispatchEvent(new Event('input', { bubbles: true }));
          return;
        }
      }
    }

    // Command suggestion navigation.
    if (cmdSuggestions) {
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        setCmdCursor(i => Math.max(0, i - 1));
        return;
      }
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        setCmdCursor(i => Math.min(cmdSuggestions.length - 1, i + 1));
        return;
      }
      if (e.key === 'Tab' || (e.key === 'Enter' && !e.shiftKey)) {
        e.preventDefault();
        acceptSuggestion(cmdSuggestions[cmdCursor]);
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        setCmdSuggestions(null);
        return;
      }
    }

    // Esc discards a live recording. This is the cancel route the slide-away
    // gesture used to provide: the mic stops and the audio is thrown away, so
    // nothing you decided not to say reaches the field. It is checked before
    // the agent-stop below because while YOUR mic is live it is the nearer
    // thing to back out of.
    if (e.key === "Escape" && recording) {
      e.preventDefault();
      handleVoiceCancel();
      return;
    }

    // Esc aborts the running agent.
    if (e.key === "Escape" && busy) {
      e.preventDefault();
      handleStop();
      return;
    }

    // ⌘⇧↵ — Send later, before any Enter that sends.
    if (e.key === "Enter" && e.shiftKey && (e.metaKey || e.ctrlKey)) {
      if (e.isComposing || compositionRef.current.composing) return;
      e.preventDefault();
      openLater();
      return;
    }

    // Alt/⌥+Enter enqueues explicitly; sendMessage routes to the queue
    // whenever the session is busy anyway, so it is the same as Enter.
    if (e.key === "Enter" && e.altKey) {
      if (e.isComposing || compositionRef.current.composing) return;
      e.preventDefault();
      dispatchContentSendActivation(sendButtonEvent.keyActivate());
      return;
    }

    // ⌘/Ctrl+Enter is "redirect now" while the agent works: the message is
    // read before its next step instead of after the current one. Idle, there
    // is nothing to redirect and it is a plain send. Alt is checked first
    // above, which also keeps AltGr (Ctrl+Alt on Windows) from redirecting.
    if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
      if (e.isComposing || compositionRef.current.composing) return;
      e.preventDefault();
      dispatchContentSendActivation(sendButtonEvent.keyActivate(), { redirect: canRedirectSend });
      return;
    }

    if (e.key === "Enter" && !e.shiftKey) {
      if (e.isComposing || compositionRef.current.composing) return;
      e.preventDefault();
      dispatchContentSendActivation(sendButtonEvent.keyActivate());
      return;
    }

    if (!sessionId) return;
    const h = getHistory(sessionId);

    if (e.key === "ArrowUp" && cursorRow() === 0 && h.entries.length > 0) {
      e.preventDefault();
      const el = textareaRef.current;
      if (h.idx === -1) {
        h.draft = el.value;
        h.idx = h.entries.length - 1;
      } else if (h.idx > 0) {
        h.idx--;
      }
      writeComposer(el, h.entries[h.idx]);
      autoResize();
      saveDraft(sessionId, el.value); // keep the persisted draft in sync
      el.selectionStart = el.selectionEnd = el.value.length;
      updateSuggestions();
      return;
    }

    if (e.key === "ArrowDown" && h.idx !== -1 && cursorRow() === totalRows() - 1) {
      e.preventDefault();
      const el = textareaRef.current;
      h.idx++;
      if (h.idx >= h.entries.length) {
        h.idx = -1;
        writeComposer(el, h.draft);
        h.draft = "";
      } else {
        writeComposer(el, h.entries[h.idx]);
      }
      autoResize();
      saveDraft(sessionId, el.value); // keep the persisted draft in sync
      el.selectionStart = el.selectionEnd = el.value.length;
      updateSuggestions();
      return;
    }
  }, [
    sessionId, busy, steerJobId, canRedirectSend, mentionItems, mentionCursor, cmdSuggestions, cmdCursor, writeComposer,
    handleDequeueSteers, handleStop, dispatchContentSendActivation, acceptMention, acceptSuggestion,
    cursorRow, totalRows, autoResize, updateSuggestions, recording, handleVoiceCancel,
  ]);

  const handleInput = useCallback((e) => {
    const inputType = e.inputType || e.nativeEvent?.inputType;
    if (shouldDiscardLateCompositionInput(compositionRef.current, {
      inputType, isComposing: e.isComposing || e.nativeEvent?.isComposing,
    })) {
      compositionRef.current = compositionInputDiscarded(compositionRef.current);
      const restored = valueBeforeLateCompositionInput(inputValueRef.current, e.target.value, e.data || e.nativeEvent?.data);
      if (restored != null) {
        e.target.value = restored;
        inputValueRef.current = restored;
        setMirrorText(restored);
        saveDraft(sessionId, restored);
        setHasText(!!restored.trim());
      }
      autoResize();
      return;
    }
    inputValueRef.current = e.target.value;
    setMirrorText(e.target.value);
    autoResize();
    updateSuggestions();
    // saveDraft recognizes /secret from its first line and removes any prior
    // draft instead of retaining a command that may have pasted a value below.
    saveDraft(sessionId, e.target.value);
    setHasText(!!e.target.value.trim());
    // File suggestions with debounce.
    clearTimeout(fileDebounceRef.current);
    fileDebounceRef.current = setTimeout(updateMentionSuggestions, 100);
  }, [sessionId, autoResize, updateSuggestions, updateMentionSuggestions]);

  const handleCompositionStart = useCallback(() => {
    compositionRef.current = compositionStarted(compositionRef.current);
  }, []);
  const handleCompositionEnd = useCallback(() => {
    compositionRef.current = compositionEnded(compositionRef.current);
  }, []);

  // Cache-expiry warning: the prompt cache goes cold `cacheExpiresAt` ms after
  // the last run. We tick a clock while idle so the warning appears on its own
  // once the cache has expired (writing then pays a fresh cache-write). Only
  // relevant when the backend reported an expiry (Anthropic and OpenAI; see
  // cacheWindow in pkg/serve/cacheclock.go). Ported from InputBar; the
  // original SPA's copy is in Spanish — this one is in English per the
  // project's UI-text convention.
  const cacheExpiresAt = session?.cacheExpiresAt || 0;
  const [nowTick, setNowTick] = useState(() => Date.now());
  useEffect(() => {
    if (!cacheExpiresAt || busy) return;
    setNowTick(Date.now());
    const t = setInterval(() => setNowTick(Date.now()), 15000);
    return () => clearInterval(t);
  }, [cacheExpiresAt, busy]);
  const cacheExpired = cacheExpiresAt > 0 && !busy && nowTick >= cacheExpiresAt;
  // "Start fresh" rides the warning: optional, no confirmation. The server
  // offers it only when a cut would drop something, so a short or already
  // cut conversation shows the warning alone.
  const canStartFresh = cacheExpired && !steer && !!session?.canStartFresh;
  const [startingFresh, setStartingFresh] = useState(false);
  const handleStartFresh = useCallback(async () => {
    if (!sessionId || startingFresh) return;
    setStartingFresh(true);
    try {
      const res = await execCommand(sessionId, "/start-fresh");
      if (!res || !res.ok) throw new Error(res?.message || "start fresh failed");
      // The server says the same on the next poll; until then, stop offering it.
      updateSession(sessionId, { canStartFresh: false });
      if (res.message && res.message !== "started fresh") {
        addToast({ title: "Nothing to cut", detail: "This conversation is already short.", type: "info" });
      }
    } catch (e) {
      addToast({ title: "Could not start fresh", detail: String(e.message || e), type: "error" });
    } finally {
      setStartingFresh(false);
    }
  }, [sessionId, startingFresh]);

  const short = compact || shortPlaceholder;
  // "Message moa" everywhere. The keyboard hints used to be printed here — 71
  // characters of instructions inside the field, which is the noisiest place in
  // the product to teach a shortcut and the one the eye returns to most. The
  // shortcuts themselves are unchanged; only their advertisement is gone.
  const idlePlaceholder = "Message moa";
  // A busy run QUEUES on Enter and redirects only on the explicit chord
  // (decisions/encolar-por-defecto-redirigir-explicito, P2-C: the subagent's
  // own composer too), so the copy says that, not "steer". Mobile's pill has
  // no room for the chord.
  const execution = steer
    ? session?.subagents?.[steer.jobId]?.providerExecution
    : session?.providerExecution;
  const weeklyWait = execution?.phase === "provider_wait"
    && execution.wait?.kind === "quota_confirmed" && execution.wait?.scope === "seven_day";
  const busyPlaceholder = weeklyWait
    ? "Add instructions for when it resumes…"
    : short
      ? "Queue for next turn…"
      : `Queue for next turn (${REDIRECT_KEY} to redirect now)…`;
  const placeholder = (steer || busy) ? busyPlaceholder : idlePlaceholder;

  /* `is-armed` — there is something to send. The send button is a quiet
      control until then, so the accent marks a real action rather than
      decorating an empty box. Attachments count: a photo with no caption is
      as sendable as a sentence. */
  const quoteCount = useStore((s) => (steer ? 0 : s.quoteDrafts?.[sessionId]?.length || 0));
  const hasPreviewRef = useStore((s) => !steer && !!s.previewRefs?.[sessionId]);
  const armed = hasText || attachments.length > 0 || quoteCount > 0 || hasPreviewRef;
  const callLive = callHere?.phase === 'listening' || callHere?.phase === 'speaking' || callHere?.phase === 'consulting';
  const voiceLit = callLive && !recording;
  const dictation = usePresence(recording);
  const footerRef = useRef(null);
  const returnToMic = useRef(false);
  useLayoutEffect(() => {
    const footer = footerRef.current;
    if (!footer) return;
    const active = document.activeElement;
    const mic = footer.querySelector('.zl-mic');
    // Keep keyboard focus in this footer, unless the user moved elsewhere
    // (including back into the draft) while transcription was in flight.
    if (recording) {
      if (active === mic) footer.querySelector('.zl-dictation-confirm')?.focus({ preventScroll: true });
      return;
    }
    const inStrip = footer.querySelector('.zl-dictation')?.contains(active);
    if (inStrip) returnToMic.current = true;
    if (!transcribing && returnToMic.current) {
      if (inStrip || active === document.body) mic?.focus({ preventScroll: true });
      returnToMic.current = false;
    }
  }, [recording, transcribing]);

  /* The composer draws NO queue: what has been said belongs to the thread,
     and the marker at the end of the transcript is where it is seen and
     recalled (components/QueuedTail). This slab holds what is about to be
     said. */
  return (
    <div class={`zl-composer${busy ? " is-busy" : ""}${armed ? " is-armed" : ""}${voiceLit ? " is-voice" : ""}`}>
      {/* First child on purpose: the slab's content is positioned after it
          while the voice is live (Composer.css), so it paints above the wash. */}
      {voiceLit && <ComposerAurora getStream={voiceCallStream} />}
      {later && !compact && (
        <SendLater sessionId={sessionId} text={later.text} onClose={() => setLater(null)} onScheduled={clearScheduled} />
      )}
      {compact && canLater && textareaRef.current?.closest(".mconv") && createPortal(
        <MobileSheet open={!!later} onClose={() => setLater(null)} title="Send later">
          {later && <SendLater phone sessionId={sessionId} text={later.text} onClose={() => setLater(null)} onScheduled={clearScheduled} />}
        </MobileSheet>,
        textareaRef.current.closest(".mconv"),
      )}
      {cacheExpired && (
        <div class="cache-warn" title="Cache expired: your next message costs more">
          <TriangleAlert class="cache-warn-icon" size={14} strokeWidth={1.75} aria-hidden="true" />
          <span class="cache-warn-text">Prompt cache expired</span>
          {canStartFresh && (
            <button
              type="button"
              class="cache-warn-action"
              disabled={startingFresh}
              onClick={handleStartFresh}
              title="Stop sending older messages to the model. The transcript keeps them."
            >
              Start fresh
            </button>
          )}
        </div>
      )}
      {/* The call is a flat row inside this slab, not a card: the input stays
          reachable during a call on purpose. */}
      {callHere && !steer && (
        <VoiceCallBar
          call={callHere}
          onOpenScreen={phoneLayout ? () => showVoiceCallScreen(true) : undefined}
        />
      )}
      {!steer && (
        <QuoteTray sessionId={sessionId} disabled={contentSendPending} />
      )}
      {!steer && (
        <PreviewRefTray sessionId={sessionId} disabled={contentSendPending} />
      )}
      {attachments.length > 0 && (
        <div class="attach-preview-strip">
          {attachments.map((a, i) => (
            <AttachChip
              key={i}
              a={a}
              disabled={contentSendPending}
              onRemove={() => removeAttachment(i)}
              onRename={(typed) => renameAttachmentAt(i, typed)}
              onPasteAsText={() => pasteAttachmentAsText(i)}
            />
          ))}
        </div>
      )}
      <input
        ref={attachInputRef}
        type="file"
        multiple
        hidden
        accept={ATTACH_ACCEPT}
        onChange={handleAttachChange}
      />
      {mentionItems.length > 0 && !cmdSuggestions && (
        <MentionSuggestions
          items={mentionItems}
          cursor={Math.min(mentionCursor, mentionItems.length - 1)}
          onSelect={acceptMention}
          onHover={setMentionCursor}
        />
      )}
      {cmdSuggestions && (
        <div class="cmd-suggestions" ref={cmdSuggestionsRef}>
          {cmdSuggestions.map((cmd, i) => (
            <div
              key={cmd.__flag ? cmd.name : '/' + cmd.name}
              class={`cmd-suggestion-item ${i === cmdCursor ? "selected" : ""}`}
              onMouseDown={(e) => { e.preventDefault(); acceptSuggestion(cmd); }}
              onMouseEnter={() => setCmdCursor(i)}
            >
              <span class="cmd-suggestion-name">{cmd.__flag ? cmd.name : '/' + cmd.name}</span>
              {cmd.args && <span class="cmd-suggestion-args">{cmd.args}</span>}
              <span class="cmd-suggestion-desc">{cmd.desc}</span>
            </div>
          ))}
        </div>
      )}
      <div class={`zl-composer-field${showLive ? " is-live" : ""}`}>
        <MentionMirror text={mirrorText} mentions={draftMentions} mirrorRef={mirrorRef} />
      <textarea
        ref={textareaRef}
        rows={1}
        class="zl-ta"
        data-composer={steer ? undefined : sessionId}
        aria-label="Message moa"
        placeholder={placeholder}
        onInput={handleInput}
        onKeyDown={handleKey}
        onCompositionStart={handleCompositionStart}
        onCompositionEnd={handleCompositionEnd}
        onPaste={handlePaste}
        onFocus={onFocusChange ? () => onFocusChange(true) : undefined}
        onBlur={onFocusChange ? () => onFocusChange(false) : undefined}
        readOnly={contentSendPending || showLive}
        onScroll={() => syncMirrorGeometry(textareaRef.current, mirrorRef.current)}
      />
      {showLive && <LiveDraft anchor={voiceAnchorRef.current} text={livePreview} />}
      </div>
      {canRedirectSend && hasText && (
        <span class="steer-hint" aria-hidden="true">{`⏎ queue · ${REDIRECT_KEY} redirect now`}</span>
      )}
      <div class="zl-footer" ref={footerRef}>
        <span class="zl-dictation-status" role="status">{recording ? "Recording" : transcribing ? "Transcribing…" : voicePending ? "Transcribing & sending…" : ""}</span>
        <div class="zl-controls" inert={recording}>
          {plusActions.length > 0 ? (
            <PlusSheet
              open={plusMenuOpen}
              onOpenChange={setPlusMenuOpen}
              icon={AttachIcon}
              label="More"
              disabled={contentSendPending}
              actions={[
                { id: "attach", icon: Paperclip, label: "Attach files", onClick: handleAttachClick },
                ...(steer ? [] : [{ id: "paste-file", icon: ClipboardPaste, label: "Paste as file", onClick: handlePasteAsFile }]),
                ...plusActions,
              ]}
            />
          ) : (
            <button type="button" class="zl-attach" title="Attach files" aria-label="Attach" onClick={handleAttachClick} disabled={contentSendPending}>
              <AttachIcon />
            </button>
          )}
          <span class="zl-controls-spring">
            <span class="zl-transcribing" aria-hidden="true">{transcribing ? "Transcribing…" : voicePending ? "Transcribing & sending…" : ""}</span>
          </span>
          {canVoice && (
            <MicButton
              voice={{ transcribing, handlers: voiceHandlers }}
              disabled={contentSendPending}
              idleTitle={`Dictate (${formatShortcut(".", { mod: true })})`}
            />
          )}
          {canCall && (
            /* The call button: calls this conversation, and while this
               conversation is on a call it is the hang-up. It sits next to
               dictation because both are "speak instead of type", but they are
               different verbs, hence a phone glyph, never a second mic. */
            <button
              type="button"
              class={`zl-attach zl-call${callHere?.active ? " in-call" : ""}`}
              aria-label={callHere?.active ? "End call" : "Call"}
              title={
                callHere?.active ? "End call"
                  : callElsewhere ? "Hang up your other call first"
                    : "Call — talk with this conversation"
              }
              disabled={contentSendPending || callElsewhere || callHere?.phase === 'ending'}
              onClick={handleCallToggle}
            >
              {callHere?.phase === 'starting' || callHere?.phase === 'ending'
                ? <Loader2 size={15} class="spin" />
                : callHere?.active ? <PhoneOff size={15} /> : <PhoneCall size={15} />}
            </button>
          )}
          {canLater && (hasText || quoteCount > 0 || later) && (
            <SendLaterButton on={!!later} disabled={contentSendPending} onClick={openLater} />
          )}
          {/* Send is always Send now. It no longer has to ask whose turn it is:
              the mic is a button beside it, so one tap has exactly one meaning
              in every state and density. */}
          <button
            type="button"
            class="zl-send"
            aria-label={contentSendPending ? "Sending" : canRedirectSend ? "Send — queues for the next step" : "Send"}
            title={
              contentSendPending ? "Sending…"
                : canRedirectSend ? "Send — queues for the next step"
                  : "Send"
            }
            disabled={!armed}
            onPointerDown={handleContentSendPointerDown}
            onPointerUp={handleContentSendPointerUp}
            onPointerCancel={handleContentSendPointerCancel}
            onClick={handleContentSendClick}
            onKeyDown={handleContentSendKeyDown}
          >
            {contentSendPending ? <Loader2 size={16} class="spin" /> : <SendIcon />}
          </button>
        </div>
        {dictation.mounted && (
          <DictationStrip
            leaving={dictation.leaving}
            getStream={capturing ? getRecordingStream : null}
            meter={meter}
            onCancel={handleVoiceCancel}
            onConfirm={voiceHandlers.onClick}
            onSend={steer ? undefined : handleVoiceSend}
          />
        )}
      </div>
    </div>
  );
}
