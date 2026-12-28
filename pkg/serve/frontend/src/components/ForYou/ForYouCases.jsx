import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { useStore } from "../../hooks/useStore.js";
import { useEdgeSwipeBack } from "../../hooks/useEdgeSwipeBack.js";
import { caseFromRow, findCase } from "../../data/decision-case.js";
import { answerCase, askAboutCase, dismissCase, readOutcome } from "../../data/case-actions.js";
import { forgetForYouItem, forYouCaseId, setForYouCase } from "../../data/for-you.js";
import { setPlaceSub } from "../../data/places.js";
import { DecisionCase } from "../DecisionCase/DecisionCase.jsx";
import { CaseHead, CaseReview } from "../DecisionCase/CaseReview.jsx";
import { usePageEscape } from "../../hooks/usePageEscape.js";

// caseActions — what a question on screen can do. Always about the version on
// screen: the server refuses one that was replaced.
export function caseActions(c, { age, openConversation }) {
  return {
    age: age(c.since),
    talkAge: age,
    onAnswer: (answers, id) => answerCase(c.sessionId, id, answers),
    onDismiss: (id) => dismissCase(c.sessionId, id),
    onAsk: (text, id, clientId) => askAboutCase(c.sessionId, id, text, clientId),
    // Only a durable question remembers how it ended.
    onOutcome: c.async ? (id) => readOutcome(c.sessionId, id) : undefined,
    onOpenSession: () => openConversation(c.sessionId),
    onOpenOrigin: openConversation,
  };
}

export const forgetCase = (c) => forgetForYouItem(c.askId, c.sessionId);

// useKnownCase — the open question as it last was, so it can still be read
// when it closes under the user.
export function useKnownCase(openId, live) {
  const last = useRef(null);
  if (live) last.current = { openId, seen: live };
  return live || (last.current?.openId === openId ? last.current.seen : null);
}

// useCases — the questions of For you and what is open over the list: one of
// them, or the review of several.
export function useCases(rows, host) {
  const openId = useStore(forYouCaseId);
  const [review, setReview] = useState(null); // the questions One by one started with
  const cases = useMemo(() => rows.map(caseFromRow).filter(Boolean), [rows]);
  const byId = (id) => findCase(cases, id);
  const live = openId ? byId(openId) : null;
  const known = useKnownCase(openId, live);
  useEffect(() => () => setForYouCase(null), []);
  return {
    cases, byId, live, known, openId, review,
    actions: (c) => caseActions(c, host),
    open: (id) => setForYouCase(id),
    close: () => setForYouCase(null),
    startReview: (list) => { setForYouCase(null); setReview(list); },
    endReview: () => setReview(null),
  };
}

// CaseStack — the phone: For you and, over it, the question or the review as a
// page. The list stays mounted underneath, shifted and dimmed, and ‹, Escape
// and the left edge all slide the page away to show it again.
export function CaseStack({ store, waiting, children }) {
  const { known, live, review } = store;
  const over = review ? "review" : known ? store.openId : null;
  const parentRef = useRef(null);
  const after = useRef(null);
  const leave = () => {
    store.endReview();
    store.close();
    const then = after.current;
    after.current = null;
    then?.();
  };
  const edge = useEdgeSwipeBack({ onBack: leave, parentRef, ignore: ".dc-shots, .dcv, .dc-talkpage" });
  useEffect(() => { setPlaceSub(!!over); }, [!!over]);
  useEffect(() => () => setPlaceSub(false), []);
  usePageEscape(!!over, edge.back);
  // Finished with: the page goes, and only then does its row leave the list.
  const done = (c) => { after.current = () => forgetCase(c); edge.back(); };
  return (
    <>
      <div class={`fy-layer${over ? " is-under" : ""}`} ref={parentRef} aria-hidden={over ? "true" : undefined} inert={over ? true : undefined}>{children}</div>
      {over && (
        <div class={`fy-layer is-over dc-surface${edge.dragging ? " is-swiping" : ""}`} ref={edge.screenRef} {...edge.swipeBind} key={over}>
          {review ? (
            <CaseReview cases={review} live={store.byId} actions={store.actions} waiting={waiting} phone onSettled={forgetCase} onExit={edge.back} />
          ) : (
            <>
              <CaseHead owner={known.owner} closed={!live} project={known.project} onBack={edge.back} backLabel="Back to For you" />
              <DecisionCase key={store.openId} data={live} initial={known} phone {...store.actions(known)} doneLabel="Back to For you" onDone={() => done(known)} />
            </>
          )}
        </div>
      )}
    </>
  );
}

// CasePane — the desktop: the question beside the list it came from.
export function CasePane({ store, shortcuts }) {
  const { known, live, cases } = store;
  usePageEscape(!!known, store.close);
  if (!known) {
    return (
      <section class="fy-pane is-empty" aria-label="Question">
        <p>{cases.length > 0 ? "Choose a question to read it here." : "No questions waiting."}</p>
      </section>
    );
  }
  return (
    <section class="fy-pane" aria-label={known.questions[0].question}>
      <div class="fy-pane-case" key={store.openId}>
        <CaseHead owner={known.owner} closed={!live} project={known.project} />
        <DecisionCase data={live} initial={known} shortcuts={shortcuts} {...store.actions(known)} onDone={() => { store.close(); forgetCase(known); }} />
      </div>
    </section>
  );
}
