# Project owners

An owner is a standing agent for one codebase. It is not a coding session: it
keeps the project's **book** (what the project is, what was decided and by
whom, who asks for what), starts and directs the ordinary sessions working on
that codebase, receives their reports, and answers the questions the book
already answers so you don't have to.

The problem it solves: with many sessions in flight, decisions made last week
in one conversation are invisible to a session opened today. An owner is the
one place that remembers, and every session of the codebase starts with its
index.

## Model

- **One owner per codebase.** A codebase is identified the way memory scopes
  it (`core.CodebaseKey`): every git worktree of the same repository shares
  the owner.
- **Every session in that codebase is a child.** Nothing to link: a session
  whose working directory resolves to the codebase starts with the book's
  index in its prompt, gets a read-only `book` tool, and reports to the owner
  when its run ends, fails, or stops to ask. You can detach a session
  (yours or one the owner launched) (see [Detaching a session](#detaching-a-session)).
- **A session keeps its owner when its directory goes away.** The codebase
  key is recorded in the session when it is created and wins over the
  directory, so removing a merged worktree does not orphan its sessions.
  Sessions saved before the key was recorded are resolved by directory only.
- **The owner's conversation is a normal session** with `kind: "owner"`,
  hidden from `GET /api/sessions` unless `?include=owners`. It cannot be
  deleted through the generic session route, and an inbox event reaches it only
  as the owner (`owner_id`, or a hook whose target is `owner`), never by its
  `session_id`.
- **The book** lives in `~/.config/moa/codebases/<key>/book/`. It has no size
  limit. Only `PROJECT.md` (capped at 8 KiB) is injected into prompts: it is
  the index, and pointing at the rest of the book is its job. When the index is
  longer, the injected text ends with an `[Index cut: N of M bytes shown. …]`
  mark that sessions see too (N counts the bytes really kept; the mark fits
  inside the 8 KiB). The owner writes
  the book; you can edit the files directly.

## Loops

**Owner → sessions**: the `sessions` tool, scoped to the owner's codebase:
`list` (which also names live sessions in other directories that no owner
watches), `models`, `quotas`, `read`, `send` (message or steer), `new` (create a child in a
directory of the codebase and send its first prompt), `stop` (the UI's Stop, for
sessions the owner started: it ends the current turn, the session stays open and
the next `send` resumes it; refused for the user's sessions), `close` (unload a session
the owner started, as the UI's close does: it stays saved and can be reopened;
refused for the user's sessions and for one that is working; if the session was
the executor of an open task, the result says so) and `answer` (resolve a
pending `ask_user` of a child). `new` accepts `model: "daybreak"` (GPT-6 Sol with
Daybreak) and fails, creating nothing, when the account's OpenAI plan login or
its model catalog does not offer it. `new` needs `task`: the id of an open task on
the owner's checklist, or `"none"` for work nobody tracks. `send` accepts
`task` too, which gives that task to the session it sends to. A task given to
a session is marked in progress when that session starts a run; `list` shows
each session's task, and the owner's `tasks list` shows each task's session
and whether it is working, stopped, or not started yet. [Asynchronous questions](./serve.md#questions-from-the-agent)
are the default: `send` neither answers nor skips them, and they do not block
messages.

### Questions from its sessions

A question from a session the owner started goes to the owner, not to you: no
card, no notification. The session's row says *Waiting for ‹owner›*; inside the
session you can read the question and answer it yourself. The owner then either:

- answers it with `answer`, when the book or its instructions decide it; or
- asks you with `ask_user` and `for_question`, in its own words. You see that
  one question, linked to the original. Your answer reaches the owner and the
  session at once and closes both. It counts as your answer to the question you
  read, never to the session's original wording. Until you answer, the owner can
  answer neither; it can only withdraw what it asked you.

It reaches you as the session wrote it, with the reason and the task the session
is on, when the owner has not handled it in **15 minutes**, or at once if the
owner is waiting for its provider's quota, stops with an error or cannot be
opened, if you detach the session, or if the owner is deleted. If the owner
withdraws the question it asked you, the original is its own again for another
15 minutes. The first answer always wins.

Permissions, password requests and questions marked **Needs your tap** always
come straight to you. The owner can neither answer nor reword them, and
replacing such a question keeps the mark.

An owner may have **five** questions open for you, each with its own answer. Its
live bar and sidebar row show the same number as For you: its questions and
whatever its sessions ask of you. Late runs and sessions stopped with an error
are said beside that number.

If `owner.json` says `"answer_asks": false`, its sessions' questions go to you.

Before starting a child, the owner can use `sessions action="models"` to see
exact model specs and thinking levels. Filter by `provider` or a case-insensitive
`query` substring. Pass a spec to `new`, or use [unique model words](./cli.md#model-aliases).
`quotas` shows available plan readings and reset times.

With the blocking question mode, `send` treats a pending question by origin:
in a session the owner started, it skips an ordinary question (the same answers
as the **Skip** button) and delivers the message; in a session you started, it
is refused and names your question. **`requires_tap` questions are human-only
in either mode:** neither `answer` nor an attempted Skip can resolve them,
and `send` refuses a known blocking tap-only question before queuing its
message. There is deliberately no permission action:
approving what a session wants to do stays yours. That is policy for a
cooperative agent, not a security barrier — the owner has bash like any
session; what bounds it is the session's permission mode and allowed paths.

`read` saves tokens without hiding anything: each message is abridged to its
beginning and end, and the cut is replaced by a notice with how many
characters are missing and the call that reads them (`message_id`, with
`offset` to page a message longer than 20,000 characters; `message_id=last`
is the latest assistant message). Tool calls are left out unless
`tools=true`, which lists them with abridged arguments and results under the
same notice.

**Sessions → owner**: reports. A child's turns produce the same `done`,
`failed` and `needs_input` outcomes as
[automation callbacks](./automation.md#callbacks), delivered as a report into
the owner's conversation (`custom.source = "report"`). Unlike a callback, a
finished turn does not wait indefinitely for the session to go quiet: it waits
up to 15 s for background work (subagents, background shell jobs), then
reports anyway and says how many jobs are still running. When that work ends
and the session continues on its own, its result arrives as a follow-up of the
turn already reported. Every report ends with a `now:` line saying whether
anything still runs and whether the session will continue on its own (idle,
background jobs, waiting for an answer, stopped by an error, or cut by a moa
restart, which is not your **Stop**). When a session stops with a task the
owner gave it still open, the report names the task and asks the owner to
close it with evidence, send the next step, or comment what it waits for; it
says so once per stop, not again until the session runs and stops again. If
moa stopped while such a session was working, the next start tells the owner
once which tasks lost their session. Reports are
batched for up to 60 s while another child is working. The last child's
completion releases the batch; `failed` and `needs_input` flush at once. A long
run reports `needs_input` every time it becomes blocked again, not only the
first time; questions raised together are one report. A report is
written to `codebases/<key>/reports.json` before it is queued, and removed
only once it is in the owner's transcript on disk, so a restart re-delivers
rather than loses it.

What the **user** says inside a session the owner launched (origin `owner`) is
reported too, as a `user_said` entry: a message typed in its chat, or an answer
to its `ask_user`. It carries the session id and title and the user's words
(abridged at 1500 characters, with how to read the rest). It rides the same 60 s
batching window, so a burst is one delivery. Only the human is relayed: what an
agent sends and what the owner itself answers never produce one, nor do sessions
with origin `user`, the owner's own conversation, or detached sessions.

The owner is **never steered**: a batch is delivered only when the owner is
idle with an empty queue and no background work of its own, otherwise it waits
for the owner's run or that work to end. An owner unloaded from memory is
resumed to receive it.

Point a hook at the owner and it dispatches.

## Calls from an owner

Open **Edit owner › Calls from this owner** to choose how that owner may
reach you. The choice is saved immediately, separately from Save changes:

| Level | What happens |
| --- | --- |
| **Never** (`never`, the default) | This owner will not ask to call you; its question is asked in writing instead. |
| **Ask first** (`ask_first`) | You get a notification when it wants to talk. Call back if you want; your phone does not ring. |
| **Ring** (`ring`) | Your phone rings when it wants to talk. You can answer or choose **Write it instead**. |

**Settings › Voice & Devices › Calls from owners** holds the allowed hours, the
pause and the ring duration, plus a list of owners linking to their own controls;
the provider is under **Calls**, beside it.
Hours default to **Any time**; **From – Until** initially proposes 08:00–22:00
in your device's timezone. Ringing defaults to 45 seconds (adjustable from 10
to 120). With no voice plan signed in, enabling Ask first or Ring requires a
ready paid provider and your explicit confirmation of its per-minute cost.
A failed plan does **not** silently fall back to a paid API.

The owner's `request_call` takes a one-line `reason`, an optional `urgency`
and a required `written_fallback` question. It is meant for important work
blocked on a decision, broken production or a real time window, not every
finished turn. Each request rings once at most. If it is missed, declined,
outside allowed hours, paused, disabled or cannot connect through the plan,
the fallback is asked in writing; with asynchronous questions it returns an
acknowledgement immediately and the answer arrives later. It must not call
again about the same unanswered request.

An owner's **own asynchronous `ask_user`** can also carry a durable call
deadline. A tap-only question defaults to 15 minutes, adjustable to 5–240 in
**Calls from owners**; for another question the owner must explicitly set
`call_after_minutes` (5–240). This respects the owner's level, allowed hours
and pause. A deadline outside the window moves to the next allowed window;
a busy line is deferred, not treated as a missed call. The question shows
**Calls you in …**, **Calling you…** or **Missed call**. A missed call is not
retried and leaves the question open.

Answering, Dismiss, withdrawal or **Don't call** cancels the pending question
call; Don't call leaves the question open. **Stop** also cancels it (and hangs
up an active escalation), without dismissing the question. Ordinary sessions,
blocking questions, permissions, `tasks ask` requests and a `request_call`'s
written fallback do not get this automatic escalation.

**Calling is not authorization.** Whatever needs your authorization still
needs your tap on screen: a question marked `requires_tap` is closed only by
your own tap or typed answer. Neither the voice relay, another agent nor automation may
answer it. Actual tool permissions and passwords keep their own cards.

## Whose session is it

| Origin | Who directs it | Questions |
| --- | --- | --- |
| `owner` | The owner | The owner answers what the book or your instructions let it decide. |
| `user` | The user | The owner reports what it would propose; it does not answer for the user. |

Sessions with origin `owner` do not appear in the user's session list. They
remain available in the owner's LiveBar and Overview, and can be opened directly.

### Detaching a session

Any session in an owner's codebase can be detached from the session
panel (**Detach from <owner>**), and reattached the same way. A detached
session sends that owner no reports, drops out of its row and Overview, and the
owner's `sessions` tool only sees that it exists: it cannot read, direct or
answer it. The choice is stored with the session and survives a restart.
A detached session the owner launched pushes to you directly, and its open
questions become yours, since the owner no longer hears it. The owner's own conversation cannot be detached.

## API

```
GET    /api/owners                    list
POST   /api/owners                    {root, name, model?, thinking?, avatar?}
GET    /api/owners/{id}               owner and its session state
PATCH  /api/owners/{id}               {name?, avatar?, can_send_tasks_to?: [owner id], call_level?, cost_ack_provider?}
DELETE /api/owners/{id}               remove owner and its conversation; the book stays
GET    /api/owners/{id}/book          the book's files: title, size and last change
GET    /api/owners/{id}/book-search   ranked search (`q`; `archive=1` adds the archive)
GET    /api/owners/{id}/book/{path}   one file's content, its `revision`, and whether it is editable
PUT    /api/owners/{id}/book/{path}   replace it — PROJECT.md only, 403 otherwise; with the `revision` it started from, 409 if the file changed since
POST   /api/sessions/{id}/owner       {detached: bool} — detach or reattach a session
```

`can_send_tasks_to` replaces the owners this one may send tasks to without
asking you (see [Tasks between owners](./serve.md#tasks-between-owners)); it is
stored in `owner.json`, returned on every owner, and answers `400` for the
owner itself or an unknown ID. Deleting an owner removes it from every list.
An older moa that rewrites `owner.json` (a rename, say) drops the list.

`call_level` is `never`, `ask_first` or `ring`, returned on each owner and
stored in `owner.json`. Without a voice plan, a non-Never level requires
`cost_ack_provider` naming the ready paid provider; the acknowledgement is
bound to that provider, not a general approval of paid calls. Missing
credentials or cost acknowledgement answers `400` without changing the level.

A detached session lists `detached_owner_id` / `detached_owner_name` in place
of `owner_id` / `owner_name`. Detaching answers `409` for a session that cannot
be detached or is busy loading.

There is deliberately **no** `children` endpoint. Every session carries
`owner_id` / `owner_name` in `GET /api/sessions`, resolved where its book and
its reporting were resolved, so a client that holds the roster already knows
an owner's children and groups them with the projection it uses for the
session list. A second, server-side grouping would answer the same question
from a snapshot taken at a different instant, and the dossier and the sidebar
would disagree about which session is waiting.

An owner's conversation stays out of `GET /api/sessions` unless
`?include=owners`; the web client asks for them and filters them out of the
lists of sessions instead, because a conversation you can open has to be in
the roster to be streamed.

Creating or deleting an owner answers `409` while sessions of that codebase
are open: children resolve their owner when they are built, so close or
finish them first. Open the owner's conversation with `/?session=<session_id>`.

## The interface

Owners are a **section of the sidebar's list**, not a mode of it. The segmented
says how the sessions are ORDERED — Recent or By project — and an owner is not
an ordering of your sessions, so it never became a third stop there.

In **Recent** the column reads Owners · Needs attention · Active.
Owners and Active fold away with the project group's own mechanics (chevron,
count kept on the folded heading) and the choice is persisted beside the folder
accordion. Needs attention does not fold: it is a promotion, empty when nothing
is wrong, and a collapsed alarm is an alarm you have chosen not to hear. A
folded Owners heading gains one mark — the most urgent thing it is hiding, and
nothing more.

What is put away is one row each, the closed owners and the saved sessions. The
row opens a screen of its own inside the column, with a filter and a way back.
An owner that has been idle for over a week, with nothing waiting, unread or
working, is **dormant**: it leaves the list for that same screen, and returns as
soon as something needs a look.

In **By project** the owner is the first row of its group, under the heading
that has just named the project, with an `owner` tag. There is no Owners
section there: a row printed in a section and again inside its folder is the
same row twice.

An owner's row says its own state and its children's as two clauses, because
they are two different conversations. The lead is the owner's own state (amber
when it asks, blue when it works, mauve when it wrote something unread); an idle
owner's lead is its children's state in words — `N working` in blue, counting
a running child even when it has an unread result — and is omitted when none
of them work. `N waiting on you` is always amber, because it
is the number that stops work. A parked owner's row is its name alone. An
owner **never** rises into Needs attention: it is standing, and a permanent
row that moves between sections is a row you have to find again every time it
changes (`attentionKind` in `data/util/project-sessions.js`).

Each owner carries an **avatar**: a shape × a colour × a tone — 14 shapes, 8
colours and 3 tones, 336 combinations — chosen in New owner or Edit owner and
stored as `avatar:{shape,color,tone?}` in `owner.json`. Every part is additive.
An owner without an avatar gets a deterministic default derived from its
`codebase_key`, computed identically in `pkg/owner/avatar.go` and
`components/Owners/avatar-identity.js`; it only ever picks from the first six
shapes and the default tone, so adding shapes or tones never changes the face of
an owner that never chose one. The default tone is `deep`; `dark` is more
saturated and `pale` lighter. All three have dark ink eyes. The stored shape
IDs are stable even where the paper cut has changed: `blob` is a speech
bubble, `bean` a heart, and `bell` a cat. Picking or previewing a face does
not migrate existing owners.

**New owner proposes a face nobody has.** Before you touch anything, the picker
holds the combination no existing owner wears that stands furthest from all of
them (a different shape counts most, then how far apart the two body colours
are), with the project folder breaking ties. You can change any axis. With no
owners yet, or with every combination taken, it falls back to the deterministic
default.

The folded corner rises like a blanket when an owner is closed. Idle eyes
glance around, working eyes narrow on a point low and aside, and an owner
asking for input looks straight at you with wide eyes. An error squeezes them
shut (`> <`). Closed and errored faces hold still. The others blink and glance
on one shared timer that sleeps between events, each owner on its own rhythm.
Nothing moves offscreen, in a hidden tab or under reduced motion.

`+ New owner` sits at the end of the section and opens a dialog (a bottom
sheet on a phone), so the list it was launched from stays in view. **Edit
owner**, in the owner's Overview, renames it or changes its avatar.

When nothing is open, moa lands on the most recently active conversation, and
owners count: a child's activity is credited to its owner's conversation, so a
moa whose only live work belongs to owners opens on that owner rather than on
the empty state.

Choosing an owner opens its conversation. Its dossier takes the same zone a
session's does, with two tabs: **Overview**, its children grouped as Waiting on
you / Finished, unread / Working / Idle, each row opening that session; and
**Book**, the files on disk with `PROJECT.md` raised out of the list because it
is the one file a child is given. `PROJECT.md` is editable there; the rest is
read-only, because it is the owner's own record and a half-edited decision file
is worse than none.

A child session wears an `Owner · <name>` chip in its header, carrying the
owner's avatar at 20px, which opens the owner. It is provenance rather than a
state — no dot and no count — though its eyes are the owner's, which is useful
precisely where you are when the owner cannot reach you.

## The book

The book has a shape, because a sheet nobody recognises is a sheet nobody
trusts. A new owner seeds this template — one file per part, each explaining
what belongs in it — and never invents facts to fill it.

```
PROJECT.md               the index every session is given (8 KiB)
OWNER.md                 your instructions for the owner; the book tool refuses to write it
areas/README.md          the shape of an area and of a sheet
areas/<area>/README.md   the area's cover: inspected, gaps, coverage
areas/<area>/<sheet>.md  one feature, in three views
work/<feature>.md        work on a branch, until it is merged
decisions/<date>-<x>.md  one decision, dated
people.md, glossary.md   who asks for what, what the words mean here
```

Nothing under `areas/` is seeded: an example area would be a sheet about
nothing that the owner has to recognise as fake on every search. The shape is
explained inside `areas/README.md`, and "the book is still the template" is
detected by the absence of sheets, not by the absence of the directory.

A **sheet** carries frontmatter — `title`, `aliases`, `verified_at`, optional
`verified_commit` — and six sections: **Producto** (why it exists, who asked,
what was decided), **Uso** (how it is used, screen by screen), **Implementación**
(entities, tables, services, flows), **Ficheros clave**, **Decisiones que atan**,
**Deuda**. A feature is not understood until all three views hold; `unknown` is
a valid value, a guess is not.

The area is the path: there is no per-area index file to keep in sync, and
`list path=areas/erp/` reads the titles from the frontmatter.

For a long sheet, `book action=outline path=…` lists Markdown headings with
line ranges (including subsections), ignoring fenced code. To read `L12-L29`,
use `book action=read path=… start_line=12 end_line=29`. Both bounds are
inclusive and optional (first line through EOF by default). Use a byte
`offset` instead of line numbers to continue a truncated page. For `outline`,
the offset refers to the rendered index, not the source file.

Truth in `areas/` is the **canonical branch**, recorded once at creation as
`canonical_ref` in `owner.json` (`origin/HEAD`, else `master` or `main` if one
of them exists; empty outside git). It is in the owner's prompt and in every
report — `canonical: master · branch: feat/x` — because a branch name alone
does not say which half of the book a delta belongs to, least of all in a
worktree. Edit the field by hand when the project's truth lives elsewhere.
 What a branch changes lives in
`work/<feature>.md` until it is merged — what is being done, what was decided,
what is missing, and what it will change in `areas/` when it lands. Branches
stay open for weeks, and that context is knowledge, not a footnote. The owner
decides which branches deserve a file.

Every child session is asked to end its final message with a `## Book delta`
section: one bullet per book file its work changes, or `none`. The server lifts
that section from the **full** message before it is abridged, and stores it on
the report together with the session's `branch`, short `head` and whether
the tree was `dirty` (three cheap `git` calls, bounded at 3 s). Those three are
**all-or-none**: if any call fails or times out, the report says `git:
unavailable (position unknown)` rather than showing a branch with a clean tree,
which would read as verified work. A report with no delta is rendered as `book
delta: missing`, so the owner asks for it instead of assuming nothing changed.
The delta is capped at 4 KiB, cut on a rune boundary, and ends with a notice of
how many characters were cut.

## How the owner searches

`book search` is ranked, and scans the book on every call — there is no
persistent index to disagree with the files you edit by hand. Scoring is BM25
over weighted fields: `title` and `aliases` count most, then the filename, then
headings, then the body, and only the body's length normalizes the score — a
long sheet does not lose its own title. Accents are folded (`albaran` finds
`albarán`), Spanish and English stopwords are dropped except **negations**
(`sin`, `no`, `not`, `without`: "pedidos sin factura" is not "pedidos con
factura"), prefix matching works in both directions from four letters
(`albaran` ↔ `albaranes`), and a minimal plural rule (-s, -es) makes `api` find
`APIs`. Results are ordered by whether they carry every query term, then by
**score**; what the file is — sheet, index, work file, decision — only breaks a
tie, so a work file that is exactly what you asked about is not buried.

A result is a path, a title, the area and one line of evidence; `limit`
defaults to 10 and caps at 25. The owner reads the sheet the search names; it
never answers from the list. Hidden files, `.git` and anything that is not
`.md` are invisible to every walk. A 500-sheet scan is held to a 200 ms (p50)
budget in the test suite.

## Heartbeat

The heartbeat is **off by default**. The evaluator only reads a file's mtime —
it cannot tell a job that stalled from one that was deliberately parked or
already finished — so it stays quiet until the owner asks for it. Turn it on
in `owner.json`:

```json
"heartbeat": { "enabled": true }
```

`idle_minutes` (30) and `stale_days` (7) are the defaults once it is on; set
them explicitly to override:

```json
"heartbeat": { "enabled": true, "idle_minutes": 30, "stale_days": 7 }
```

An owner without a `heartbeat` block, or with the block but no `enabled` key,
stays off.

When enabled, every 5 minutes a **deterministic** evaluator (Go, no model)
looks for facts that are new since the last beat:

- a session blocked on the user for longer than `idle_minutes`, counted from
  when the question or the permission was actually raised — not from the last
  time something was sent to that session;
- a `work/*.md` file untouched for longer than `stale_days`.

Reports and failures are deliberately not heartbeat facts: the report
coordinator owns every outcome end to end (it persists, retries and resumes
them), and a second reader of the same outbox either duplicates the turn or
announces a failure that was already delivered.

With no new fact it sends nothing, so a quiet project costs nothing. With one,
it wakes the owner with an idle-only prompt (`custom.source = "heartbeat"`,
shown as a row that says in plain words what was left waiting, with the
original text one tap further) listing the facts and asking for its balance. What
was already announced is remembered in `codebases/<key>/heartbeat.json`, so a
session that has been waiting since yesterday wakes the owner once, not every
five minutes. A fact is written down as announced only once the beat is in the
owner's transcript **and** the transcript is flushed to disk, so a crash in that
window retries instead of losing the notice. A busy owner is never steered: the
facts stay unannounced and the next tick tries again. Reports come first: a beat
that finds reports waiting delivers them instead and wakes the owner no further.

## Dreaming: nightly consolidation of the book and the memory

Off by default. With `"dreaming": {"enabled": true, "hour": 3, "tz": "Europe/Madrid", "budget_usd": 3}` in
`owner.json`, once per civil date after `hour` in `tz` (UTC when empty) moa consolidates the sheets that changed since
the last night:

- a cheap model reads each changed sheet (and its `book-tidy` parts) and another plans it, both in single calls
  **without tools**: they only answer;
- code rewrites the sheet as `## Estado actual` + the lines that still hold, verbatim, and moves the rest, verbatim,
  to `archivo/<sheet>/<date>.md`. It proves that every original file rebuilds byte for byte from the two before
  writing, keeps the front matter and title on top, and never touches `OWNER.md`, `PROJECT.md`, `historico/` or an
  existing archive file. A decision that only lives in a sheet gets its own file in `decisions/`, its lines copied
  verbatim;
- decisions are never rewritten. When one changed, the cheap model extracts each decision's points and the planner
  pairs a decision with a later one that replaces it on the same point. Code checks both quotes against the files and
  writes a `Superada por` header, with both quotes, above the decision's untouched text; a decision replaced on every
  point moves, as it is, to `archivo/decisions/`. When it cannot tell which one holds, it asks in the morning news;
- the project memory changed since the last night goes through one more call: each fact is kept, moved verbatim to
  `memory/archivo/<date>/`, or corrected by appending a dated one-line note after its original bytes (only when its
  `description` still holds; otherwise it is listed for you to review). Archiving or correcting needs a source that
  exists: another fact, a sheet or a decision. A fact marked `secret: true`, or that looks like it holds a
  credential, is never sent to a model nor changed: the news names it by file;
- the book and the project memory are versioned in a local git repository in the codebase directory (one snapshot
  and one commit per night), secrets a fact holds included. A sheet or fact anyone changed during the night is left
  alone; writes through the `book` and `memory` tools wait for the night's short write section;
- the morning news in For you says what changed, what was skipped, the questions for the user, the cost and the
  commit. The owner undoes a night with `dreaming_undo`; a sheet edited after that night is left as it is;
- a night costs at most `budget_usd` at catalog prices (every call reserves its maximum cost before it is sent);
  what does not fit waits for the next night. A failed night is not retried the same day.

A night with no changed sheet, decision or fact makes no call and no commit. Search in the `book` tool leaves
`archivo/` out unless asked with `include_archive`.

Archived facts leave the memory index and the `memory` tool does not read them: read
`memory/archivo/` (or the git history) directly, or undo the night.

## OWNER.md

`book/OWNER.md` is your half of the contract: what this owner decides and what
it asks you, how it briefs sessions, what to escalate, tone, conventions. It is read into the owner's
prompt through the same loader `PROJECT.md` uses — edit it and a live owner
picks it up on `/reload` — and the `book` tool **refuses** to write it.
Instructions an agent can rewrite are not instructions.

The owner's built-in prompt describes its role and method, not its permissions:
what it may do comes from your instructions — your `AGENTS.md` files, OWNER.md
and the book's decisions. OWNER.md sits last in its prompt and governs: where it
differs from the built-in role, the owner follows it. Where nothing covers a
decision, the owner asks. Tool permissions are the exception: an owner cannot
approve them, whatever OWNER.md says.

## Building the book: the `book-init` skill

A new owner starts with an empty book, and the code alone cannot fill it: it
says what exists, never why it exists or who asked for it. `book-init` is the
procedure for filling it with you.

It ships inside the binary and is offered to an owner's own conversation — it
means nothing in a session that is writing code, and it is not listed there. The
owner loads it with `load_skill`; you can start it yourself by typing
`/book-init` in the owner's conversation. A copy in
`~/.config/moa/skills/book-init/` overrides the shipped one, so you can edit the
procedure without waiting for a release — and, like any skill in your own
directory, that copy is then visible to your other sessions too.

What it does:

- One cheap subagent maps the candidate verticals of the project — the tree,
  README, docs, routes — and the owner shows you that map in a single question:
  what is missing, what does not belong, where to start. You are never asked to
  enumerate your own project.
- Then one vertical at a time. Subagents read the code and write drafts to a
  scratch directory outside the book and outside the repository
  (`~/.cache/moa/book-init/<project>/`, recorded in `book/INGEST.md`); they
  never write the book. The owner reads the drafts and writes every sheet.
- A sheet is not finished until *Producto*, *Uso* and *Implementación* all
  hold. Whatever the code cannot answer, the owner asks you **the moment the
  question comes up**, one at a time.
- `book/INGEST.md` holds the state — areas, answers, what is next — so the work
  survives compaction, a restart, or a week off, and resumes without re-reading
  anything.
- An area closes with its `README.md` (inspected, gaps, `coverage`) and its
  line in `PROJECT.md`. Coverage is per area; there is no completion
  percentage, because there is nothing to measure it against.

## Keeping the book usable: the `book-tidy` skill

Past a few limits a book keeps its information on disk and loses it for
everyone: sessions get 8192 bytes of `PROJECT.md`, `read` returns 64 KiB of a
file, and `search` skips files larger than 64 KiB. So the `book` tool says so
when a `write` or `append` leaves `PROJECT.md` above 7 KiB or any file above
48 KiB (measured on the final file, in bytes, every time, not just when the line
is crossed). It only warns: nothing is blocked or removed, and a file edited by
hand never triggers it.

The warning points to the built-in `book-tidy` skill (`/book-tidy`, or
`load_skill` by the owner). Its method: freeze the scope; take a snapshot; split
files over 48 KiB into literal parts with a movement map and sha256; test
recovery questions using only what a session has (8 KiB of index, `search`,
`read`); and never delete or summarize on its own authority: the owner proposes
a concrete list and you confirm it with a tap. Decisions are never pruned.

Snapshots go to `~/.config/moa/codebases/<key>/snapshots/<UTC>-<digest>/`, next
to the book (so they are not searched) and inside moa's directory (so removing
moa removes them), directories 0700 and files 0600, with a manifest and a
restore rehearsal. Retention: always the one before a cleanup until it is
accepted; otherwise the last 10 and at least 90 days, telling you before any
purge. Same disk as the book: it guards against a bad edit, not a dead server.

## Limits of this first version

- Only `PROJECT.md` is editable from the interface; the rest of the book is
  edited on disk.
- A live session sees a changed `PROJECT.md` or `OWNER.md` after `/reload`,
  or when it next compacts or starts fresh; new sessions always see the
  current one.
- Reports carry the session's final message, not the session brief: its
  beginning and end, with a notice of what was cut and how to read it whole.
  A turn that ends without a final message is reported as such, not as a bare
  `done`.
- `canonical_ref` is detected once at creation; a repository that later changes
  its default branch needs the field edited by hand.
- Freshness is not checked yet: there is no `book lint`, so a sheet the
  default branch has outgrown is not flagged, and `verified_commit` is written
  by whoever writes the sheet.
- The heartbeat only wakes an owner whose conversation is loaded; it never
  resumes one from disk to tell it something is waiting.
- Ingesting knowledge from past session transcripts is not implemented: the
  book is built from the code and from you.
