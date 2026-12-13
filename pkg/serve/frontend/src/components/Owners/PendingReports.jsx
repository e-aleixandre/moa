import { useEffect, useState } from "preact/hooks";

export function reportCount(count) {
  return `${count} report${count === 1 ? "" : "s"}`;
}

// Only the label ticks. Schedule the next change against the server deadline,
// not the last tick: a backgrounded tab can miss most of the window.
export function PendingReports({ batch, chat = false }) {
  const [revision, tick] = useState(0);
  const due = batch?.count > 0 ? batch.due_at : 0;
  const seconds = Math.ceil((due - Date.now()) / 1000);
  useEffect(() => {
    if (!(seconds > 0)) return;
    const next = due - (seconds - 1) * 1000;
    const timer = setTimeout(() => tick(n => n + 1), Math.max(0, next - Date.now()));
    return () => clearTimeout(timer);
  }, [due, seconds, revision]);

  if (!(batch?.count > 0)) return null;
  const text = seconds > 0
    ? `${reportCount(batch.count)}${chat ? " arriving" : ""} · ${seconds}s`
    : chat ? `Delivering report${batch.count === 1 ? "" : "s"}…` : "Delivering…";
  return <span class="ow-pending-reports" role="timer">{text}</span>;
}
