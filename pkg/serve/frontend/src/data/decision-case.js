// decision-case.js — a decision case: a question that carries what the user
// needs to answer it (what is happening, each option's consequence, what was
// checked, the material). Pure model, no DOM and no requests: the views in
// components/DecisionCase only read the shape caseFromRow returns.

// keepUnits glues a figure to its unit so a line never ends in "640" or in
// "€/". Display only: what is sent back is always the original text.
const UNIT = "(?:%|‰|€|\\$|£|°C?|(?:ms|s|min|h|px|km|kg|kB|[KMGT]i?B|días?|horas?|days?|hours?)(?![\\p{L}\\d]))";
const FIGURE_UNIT = new RegExp(`(\\d) (?=${UNIT})`, "gu");
const PER = /([€$£%])\/(?=\p{L})/gu;
export function keepUnits(text) {
  return String(text ?? "").replace(FIGURE_UNIT, "$1\u00a0").replace(PER, "$1/\u2060");
}

const list = (v) => (Array.isArray(v) ? v : []);

function attachment(m, i) {
  const base = { id: `${m.kind}-${i}`, title: m.title || "", note: m.note || "" };
  if (m.kind === "images") {
    return { ...base, kind: "images", images: list(m.images).map((s) => ({ url: s.url, name: s.name || "", caption: s.caption || "" })) };
  }
  if (m.kind === "comparison") {
    const columns = list(m.columns);
    return {
      ...base,
      kind: "comparison",
      columns,
      rows: list(m.rows).map((r) => ({ label: r.label, values: list(r.values), best: r.better ? columns.indexOf(r.better) : -1 })),
    };
  }
  if (m.kind === "page") return { ...base, kind: "page", url: m.url };
  return null;
}

// caseOf — what makes a question a decision case, or null for a plain one.
export function caseOf(item) {
  return (item?.kind === "question" && item.questions?.[0]?.case) || null;
}

// caseFromRow — a For you row ({ item, owner, session, stopped }) as a case,
// or null when the item is a plain question.
export function caseFromRow(row) {
  const item = row?.item;
  const brief = caseOf(item);
  if (!brief) return null;
  const q = item.questions[0];
  const consequences = list(brief.consequences);
  return {
    id: item.id,
    replaces: list(item.replaces),
    sessionId: item.session_id,
    session: row.session || "",
    owner: row.owner || null,
    project: row.owner?.name || row.session || "",
    since: item.since || "",
    stopped: !!row.stopped,
    onlyYou: !!item.requires_tap,
    question: q.question || "",
    summary: q.context || "",
    options: list(q.options).map((label, i, all) => {
      // By place, not only by text: a repeated option is still one recommendation.
      const recommended = !!brief.recommended && i === all.indexOf(brief.recommended);
      return { label, consequence: consequences[i] || "", recommended, why: recommended ? brief.why || "" : "" };
    }),
    ifNoAnswer: brief.if_no_answer || "",
    facts: list(brief.facts).map((f) => ({ text: f.text || "", source: f.source || "" })),
    attachments: list(brief.material).map(attachment).filter(Boolean),
    thread: list(item.thread),
    threadWaiting: !!item.thread_waiting,
    threadFull: !!item.thread_full,
    threadOmitted: item.thread_omitted || 0,
    // The session cannot reply until the user settles something else.
    blocked: !!row.blocked,
    call: item.call_state ? item : null,
  };
}

// findCase — the case an id names now: the question itself, or the version
// that took its place.
export function findCase(cases, id) {
  return cases.find((c) => c.id === id) || cases.find((c) => c.replaces.includes(id)) || null;
}

// closedText says how a question the user was reading ended, from the
// server's outcome; null (it could not be read) says only that it did.
const OUTCOME_MAX = 120;
export function closedText(outcome, project = "") {
  const answer = list(outcome?.answers).join(" · ");
  const quoted = answer.length > OUTCOME_MAX ? `${answer.slice(0, OUTCOME_MAX).trimEnd()}…` : answer;
  switch (outcome?.state) {
    case "answered": {
      const by = { owner: `Already answered by ${outcome.name || project}`, automation: "Already answered by an automation", voice: "Already answered on a call" }[outcome.by]
        || "Already answered";
      return quoted ? `${by}: “${quoted}”` : `${by}.`;
    }
    case "withdrawn":
      return outcome.reason ? `${project || "The session"} withdrew this question: ${outcome.reason}` : `${project || "The session"} withdrew this question.`;
    case "dismissed": return "This question was dismissed.";
    case "invalidated":
      return outcome.reason === "session_deleted" ? "The conversation that asked was deleted." : "The conversation went back to before this question.";
    case "open": return "This question changed. Loading the new version…";
    default: return "This question is closed.";
  }
}

// caseSignature — what the user decides on. When it differs from what is on
// screen the question changed under them: a new version is a new question with
// its own id. The thread, the clock and the call are not part of it.
export function caseSignature(c) {
  return c ? JSON.stringify([c.id, c.question, c.summary, c.options, c.ifNoAnswer]) : "";
}

// A choice is null, { option: i } or { own: true } with its text apart, so
// picking an option never throws away what was typed.
export function answerOf(choice, options, own) {
  if (!choice) return "";
  if (choice.own) return String(own || "").trim();
  return options[choice.option]?.label || "";
}

// reviewOrder — the queue of One by one: projects together, those with
// something stopped first, and inside a project what is stopped first. Within
// a tie the order of the inbox stays.
export function reviewOrder(cases) {
  const groups = new Map();
  for (const c of cases) {
    if (!groups.has(c.project)) groups.set(c.project, []);
    groups.get(c.project).push(c);
  }
  const stoppedFirst = (a, b) => Number(b.stopped) - Number(a.stopped);
  return [...groups.values()]
    .map((g) => [...g].sort(stoppedFirst))
    .sort((a, b) => stoppedFirst(a[0], b[0]))
    .flat();
}

// The review itself: the queue is taken once, on opening. What arrives later
// is not in it, so nothing moves under the user.
export function startReview(cases) {
  const queue = reviewOrder(cases).map((c) => ({ id: c.id, project: c.project, state: "open" }));
  return { queue, at: queue.length ? 0 : -1 };
}

function nextOpen(queue, from) {
  for (let step = 1; step <= queue.length; step++) {
    const i = (from + step) % queue.length;
    if (queue[i].state === "open") return i;
  }
  return -1;
}

// settleReview marks the current case ("done", "later" or "gone") and moves on.
export function settleReview(review, state) {
  if (review.at < 0) return review;
  const queue = review.queue.map((q, i) => (i === review.at ? { ...q, state } : q));
  return { queue, at: nextOpen(queue, review.at) };
}

// resumeReview goes back to the ones left for later.
export function resumeReview(review) {
  const queue = review.queue.map((q) => (q.state === "later" ? { ...q, state: "open" } : q));
  return { queue, at: queue.findIndex((q) => q.state === "open") };
}

export function countReview(review, state) {
  return review.queue.filter((q) => q.state === state).length;
}
