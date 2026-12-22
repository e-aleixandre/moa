import { useEffect } from "preact/hooks";
import { useStore } from "../../hooks/useStore.js";
import { selectSessionTasks, watchSessionTasks } from "../../data/tasks.js";
import { sessionPins } from "../../data/session-pins.js";
import { LiveBar } from "./LiveBar.jsx";

// SessionLiveBar — a conversation's live bar with what it holds for the user:
// its open question comes with the session, its requests and scheduled runs
// from the task database (GET /api/sessions/{id}/tasks and its invalidation,
// never the transcript). The one thing over the composer at every density.
export function SessionLiveBar(props) {
  const session = props.session;
  const id = session?.id;
  useEffect(() => watchSessionTasks(id), [id]);
  const tasks = useStore((s) => selectSessionTasks(s, id));
  return <LiveBar {...props} pins={sessionPins({ ask: session?.pendingAsk, tasks, sessionId: id })} />;
}
