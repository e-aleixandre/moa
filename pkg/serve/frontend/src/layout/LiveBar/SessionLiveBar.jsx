import { useEffect, useMemo } from "preact/hooks";
import { useStore } from "../../hooks/useStore.js";
import { selectSessionTasks, watchSessionTasks } from "../../data/tasks.js";
import { forYouSlice } from "../../data/for-you.js";
import { ownersSlice } from "../../data/owners.js";
import { rosterSessions } from "../../data/roster.js";
import { sessionPins, waitingOn } from "../../data/session-pins.js";
import { linkShown } from "../../data/connection.js";
import { LiveBar } from "./LiveBar.jsx";

// SessionLiveBar — a conversation's live bar with what it holds for the user:
// what waits for an answer comes from For you, its requests and scheduled runs
// from the task database (GET /api/sessions/{id}/tasks and its invalidation,
// never the transcript). The one thing over the composer at every density.
export function SessionLiveBar(props) {
  const session = props.session;
  const id = session?.id;
  useEffect(() => watchSessionTasks(id), [id]);
  const tasks = useStore((s) => selectSessionTasks(s, id));
  const items = useStore((s) => forYouSlice(s).items);
  const sessions = useStore((s) => rosterSessions(s.sessions));
  const owners = useStore((s) => ownersSlice(s).list);
  const link = useStore(linkShown);
  const ask = session?.pendingAsk;
  const waiting = useMemo(() => waitingOn({ session: { id, pendingAsk: ask }, items, sessions, owners }), [id, ask, items, sessions, owners]);
  return <LiveBar {...props} link={link} pins={sessionPins({ waiting, held: ask?.with_owner ? ask : null, tasks, sessionId: id })} />;
}
