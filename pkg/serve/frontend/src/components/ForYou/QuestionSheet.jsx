import { useEffect, useMemo, useRef } from "preact/hooks";
import { X } from "lucide-preact";
import { store } from "../../data/store.js";
import { useStore } from "../../hooks/useStore.js";
import { closeQuestion, findOpenQuestion, forYouSlice, openQuestion, openQuestionOf } from "../../data/for-you.js";
import { offerNextQuestion } from "../../data/next-question.js";
import { caseFromRow } from "../../data/decision-case.js";
import { focusedSessionId } from "../../data/selectors.js";
import { ownersSlice } from "../../data/owners.js";
import { rosterSessions } from "../../data/roster.js";
import { hasBlockingOverlay } from "../../data/overlays.js";
import { isTopLayer } from "../../data/overlay-layers.js";
import { Sheet } from "../Sheet/Sheet.jsx";
import { CaseHead } from "../DecisionCase/CaseReview.jsx";
import { DecisionCase } from "../DecisionCase/DecisionCase.jsx";
import { caseActions, forgetCase, useKnownCase } from "./ForYouCases.jsx";
import { agoOf, joinItems, openConversation } from "./ForYou.jsx";

// findQuestion — the item an opened question is now: For you's, or the version
// that took its place there; a question so new that For you has not read it yet
// is the conversation's own.
export function findQuestion(state, { key, from }) {
  const item = findOpenQuestion(state, key);
  if (item) return item;
  const ask = state.sessions[from]?.pendingAsk;
  return ask?.async && ask.id === key ? ask : null;
}

// findRaised — the question an owner took to the user for this one.
const findRaised = (state, id) => forYouSlice(state).items.find((it) => it.original?.id === id) || null;

// Back in the conversation, its live bar says what else waits, in For you's
// order.
function offerNext(from) {
  const s = store.get();
  offerNextQuestion(from, joinItems(forYouSlice(s).items, rosterSessions(s.sessions), ownersSlice(s).list));
}

// What opened it is often gone by the time it closes: the row and the line go
// with the answer. Then the conversation's composer takes the focus, except on
// the phone, where that would bring the keyboard up.
function composerOf(from) {
  const s = store.get();
  if (s.isMobile || focusedSessionId(s) !== from) return null;
  return document.querySelector(`textarea[data-composer="${CSS.escape(from)}"]`);
}

const LAYER = "question";
// What was already open under it (the artifacts drawer) leaves it the keys.
const underLayer = () => hasBlockingOverlay() || !isTopLayer(LAYER);

function OpenQuestion({ open }) {
  const phone = useStore((s) => s.isMobile);
  const found = useStore((s) => findQuestion(s, open));
  const raised = useStore((s) => findRaised(s, open.key));
  const sessions = useStore((s) => rosterSessions(s.sessions));
  const owners = useStore((s) => ownersSlice(s).list);
  const live = useMemo(() => {
    const item = found && (found.kind ? found : { ...found, kind: "question", session_id: open.from });
    return item ? caseFromRow(joinItems([item], sessions, owners)[0]) : null;
  }, [found, sessions, owners]);
  const closed = useMemo(() => (open.item ? caseFromRow(joinItems([open.item], sessions, owners)[0]) : null), [open.item, sessions, owners]);
  const known = useKnownCase(open.key, live) || closed;
  if (!known) return null;
  const actions = caseActions(known, { age: agoOf, openConversation: (id) => { closeQuestion(); openConversation(id); } });
  // A session's question its owner has: what is asked about it goes to the one
  // the owner took to the user, over this same sheet, or nowhere meanwhile.
  const askAt = !found?.with_owner ? undefined
    : raised ? () => openQuestion(raised.id, open.from, { talk: true }) : null;
  // Its row goes before the sheet: closing would give it back the focus, and
  // the row would take the focus with it.
  const done = () => { forgetCase(known); offerNext(open.from); queueMicrotask(closeQuestion); };
  return (
    <>
      <CaseHead owner={known.owner} closed={!live} project={known.project}>
        <button type="button" class="zl-x" onClick={closeQuestion} aria-label="Close"><X size={16} aria-hidden="true" /></button>
      </CaseHead>
      <DecisionCase
        data={live} initial={known} phone={phone} shortcuts={!phone} covered={underLayer} talkFirst={!!open.talk} askAt={askAt} {...actions}
        onOpenSession={known.sessionId === open.from ? undefined : actions.onOpenSession}
        onDone={done}
      />
    </>
  );
}

// QuestionSheet — a question answered over the conversation it was read in.
// The conversation stays as it is underneath, so every way out (an answer, ✕,
// Escape, Back, a drag) is already back at the same line with the same draft.
export function QuestionSheet() {
  const open = useStore(openQuestionOf);
  const last = useRef(null);
  if (open) last.current = open;
  // Going anywhere else leaves it. The place is read again on opening, first:
  // the tap that opens it can also give its pane the focus.
  const place = useStore((s) => [s.view || "", !!s.inboxOpen, focusedSessionId(s) || ""].join());
  const over = useRef(place);
  useEffect(() => { over.current = place; }, [open]);
  useEffect(() => { if (over.current !== place) closeQuestion(); }, [place]);
  return (
    <Sheet open={!!open} onClose={closeQuestion} layerId={LAYER} class="dc-sheet" ariaLabel="Question" fallbackFocus={() => composerOf(last.current.from)}>
      {last.current && <OpenQuestion key={last.current.key} open={last.current} />}
    </Sheet>
  );
}
