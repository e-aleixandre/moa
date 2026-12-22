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

// useCases — the decision cases of For you and what is open over the list:
// one case, or the review of several. The open case is remembered as it was,
// so it can still be read when the question closes under the user.
export function useCases(rows, { age, openConversation }) {
  const openId = useStore(forYouCaseId);
  const [review, setReview] = useState(null); // the cases One by one started with
  const cases = useMemo(() => rows.map(caseFromRow).filter(Boolean), [rows]);
  const byId = (id) => findCase(cases, id);
  const last = useRef(null); // { openId, seen }: the open case as it last was
  const live = openId ? byId(openId) : null;
  if (live) last.current = { openId, seen: live };
  const known = live || (last.current?.openId === openId ? last.current.seen : null);
  useEffect(() => () => setForYouCase(null), []);

  const actions = (c) => ({
    age: age(c.since),
    // Always the version on screen: the server refuses one that was replaced.
    onAnswer: (text, id) => answerCase(c.sessionId, id, text),
    onDismiss: (id) => dismissCase(c.sessionId, id),
    onAsk: (text, id, clientId) => askAboutCase(c.sessionId, id, text, clientId),
    onOutcome: (id) => readOutcome(c.sessionId, id),
    onOpenSession: () => openConversation(c.sessionId),
  });
  return {
    cases, byId, live, known, openId, actions, review,
    open: (id) => setForYouCase(id),
    close: () => setForYouCase(null),
    startReview: (list) => { setForYouCase(null); setReview(list); },
    endReview: () => setReview(null),
  };
}

// CaseStack — the phone: For you and, over it, the case or the review as a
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
  const edge = useEdgeSwipeBack({ onBack: leave, parentRef, ignore: ".dc-shots, .dcv" });
  useEffect(() => { setPlaceSub(!!over); }, [!!over]);
  useEffect(() => () => setPlaceSub(false), []);
  usePageEscape(!!over, edge.back);
  // Finished with: the page goes, and only then does its row leave the list.
  const done = (id) => { after.current = () => forgetForYouItem(id); edge.back(); };
  return (
    <>
      <div class={`fy-layer${over ? " is-under" : ""}`} ref={parentRef} aria-hidden={over ? "true" : undefined} inert={over ? true : undefined}>{children}</div>
      {over && (
        <div class={`fy-layer is-over dc-surface${edge.dragging ? " is-swiping" : ""}`} ref={edge.screenRef} {...edge.swipeBind} key={over}>
          {review ? (
            <CaseReview cases={review} live={store.byId} actions={store.actions} waiting={waiting} phone onSettled={forgetForYouItem} onExit={edge.back} />
          ) : (
            <>
              <CaseHead owner={known.owner} closed={!live} project={known.project} onBack={edge.back} backLabel="Back to For you" />
              <DecisionCase key={store.openId} data={live} initial={known} phone {...store.actions(known)} doneLabel="Back to For you" onDone={() => done(known.id)} />
            </>
          )}
        </div>
      )}
    </>
  );
}

// CasePane — the desktop: the case beside the list it came from.
export function CasePane({ store, shortcuts }) {
  const { known, live, cases } = store;
  usePageEscape(!!known, store.close);
  if (!known) {
    return (
      <section class="fy-pane is-empty" aria-label="Decision">
        <p>{cases.length > 0 ? "Choose a decision to read it here." : "No decisions waiting."}</p>
      </section>
    );
  }
  return (
    <section class="fy-pane" aria-label={known.question}>
      <div class="fy-pane-case" key={store.openId}>
        <CaseHead owner={known.owner} closed={!live} project={known.project} />
        <DecisionCase data={live} initial={known} shortcuts={shortcuts} {...store.actions(known)} onDone={() => { store.close(); forgetForYouItem(known.id); }} />
      </div>
    </section>
  );
}
