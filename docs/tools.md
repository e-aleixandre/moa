# Tools

## Built-in tools

Always registered:

| Tool | Description |
|------|-------------|
| `bash` | Execute shell commands (streamed, timeout, truncation + spill file). Persists `cwd` and exported env between calls in a session |
| `bash_status` | Check a background bash job's status and output |
| `bash_wait` | Block until a background bash job finishes and return its result |
| `bash_cancel` | Cancel a running background bash job |
| `read` | Read text, image and PDF files with offset/limit (PDF needs `pdftotext`). An image goes to the model as vision input and, in the web UI, shows as a thumbnail in the tool's row (see [Reading the transcript](./serve.md#reading-the-transcript)) |
| `write` | Create or overwrite files (atomic: temp file + rename) |
| `edit` | Text replacement that tolerates whitespace/indentation differences; the match must be unique unless `replaceAll` is set (atomic write) |
| `multiedit` | Atomic batch of edits to a single file |
| `apply_patch` | Add, delete and update several files in one `*** Begin Patch` block |
| `grep` | Search file content (prefers `rg` if installed) |
| `find` | Search files by glob (prefers `fd` if installed; on Debian and Ubuntu, where that program is called `fdfind`, it uses that) |
| `ls` | List directory contents |
| `fetch_content` | Fetch a URL and extract readable markdown |
| `memory` | Search/read/update persistent cross-session notes |
| `history` | Read-only search of this session's own original messages. See [History](#history) |
| `subagent` | Spawn a child agent (sync or async) |
| `subagent_status` | Poll async subagent jobs |
| `subagent_wait` | Block until an async subagent job finishes and return its result |
| `subagent_cancel` | Cancel a running async subagent |
| `subagent_steer` | Send instructions or a correction to a subagent that is still running |
| `tasks` | Your checklist and requests to the owner (`ask`, which does not block you). Shared through the [task database](./serve.md#tasks); an agent only sees its own checklist and requests. The project's backlog of undecided ideas belongs to its owner: in an owner's conversation, `create` with `place: "backlog"` adds an idea, `claim` takes one onto the checklist, and `list` counts them unless asked for `place: "backlog"`. `create` with `when` (plain text: `in 20m`, `tomorrow at 09:00`, `every monday at 09:00`, in English or Spanish) [schedules](./serve.md#scheduled-tasks) the task for this session only: it is read in the timezone of the device that created the session (UTC, said in the result, when unknown), an unqualified hour such as `at 9` is refused with both readings so nothing is scheduled by accident, and `list` shows these apart from the checklist; `pause`, `resume` and `delete` act on a task this session scheduled, and only on those (the user's tasks and other sessions' schedules are refused). `withdraw` with a `note` closes a request to the user that is no longer needed: the session that asked can, and so can its project's owner, whose `list` also shows its sessions' requests; the request goes to Done as "Withdrawn by …: note". A subagent cannot pause, resume, delete or withdraw. `comment` writes in the thread of a task between owners or of your own request; a task another owner sent you is closed with `done`, `outcome` (`done` or `cant_do`) and a `note`. In an owner's conversation, `send` gives a task to another owner ([Tasks between owners](./serve.md#tasks-between-owners)) and `list` shows it under Sent |
| `verify` | Run the project's [verification checks](#verify) |
| `load_skill` | Load a [skill](./serve.md#skills-and-reload) by name. Skills are discovered per call, so one written mid-session is loadable. Most skills return their content; `context: fork` runs an isolated subagent instead |
| `moa_docs` | Read moa's own documentation (this page included), embedded in the binary |

Conditionally registered:

| Tool | Condition |
|------|-----------|
| `web_search` | A connected plan or configured search API is available under the selected [web search](#web-search) policy |
| `ask_user` | The web UI is active (not headless). In `moa serve`, asynchronous by default: posts a durable question, returns its ID immediately and receives the answer later as a `question_answer` event. Options, multiple choices and free text are supported. See [Asynchronous questions](#asynchronous-questions) for context, continuation limits and human-only approvals |
| `run_with_secret` | The web UI is active. Runs a command in a terminal and types the password the owner enters on a card at its password prompts. See [Passwords for one action](#passwords-for-one-action) |
| `browser_fill_secret` | The web UI is active and an MCP server exposes `browser_type` and `browser_evaluate` (Playwright). Types what the owner enters on a card into fields of the open page. See [Passwords for one action](#passwords-for-one-action) for its limits |

In a `moa serve` session the agent also gets `send_file`, which publishes a file
to the conversation's [Artifacts](./serve.md#files-sent-by-the-agent) as well
as showing its download card in the chat. Custom
[script tools](#custom-script-tools) and [MCP](./configuration.md#mcp-servers)
tools are registered on top of all of this.

In a codebase that has a [project owner](./owners.md), every session also gets
`book`, read-only, to read the owner's book. The owner's own conversation gets
`book` with write access, `sessions` to list, read, message, start and answer
the sessions of its codebase, and the built-in skills its role relies on
through `load_skill`.

Serve also registers these role-specific tools (not part of the ordinary
CLI tool set):

- **`notify`** — in owners and sessions in projects without an owner. Posts
  deliberate updates to [For you › News](./serve.md#for-you), with `kind`
  (`done`, `deployed`, `problem`, `info`), `title`, `body` and an optional
  `key` to update the same item. `action: "list"` shows that session's news
  and read state. Only `problem` sends push. Sessions under an owner report
  to it instead.
- **`request_call`** — in the owner's own conversation. Takes `reason`,
  optional `urgency` (`normal` or `urgent`) and a required `written_fallback`
  question. It obeys the owner's [call level](./owners.md#calls-from-an-owner),
  hours and pause. If no call happens, the fallback becomes a written
  question (acknowledgement now, answer later with async questions). A call
  contacts the user; it never authorizes an action. The fallback must keep
  `requires_tap` for deployment, merge, release or permission-like approvals.
- **`read_session`** — in non-owner conversations, not inherited by
  subagents. Reads only same-project sessions the user explicitly selected
  with [@session in this conversation](./serve.md#mentioning-owners-and-sessions).
  Takes `session_id`, optional `limit` (default 20, max 60), `message_id`
  (`"last"` for the latest assistant message), `offset`, and `tools`.
  Read access does not grant permission to message or change the target.

The `react` tool in Serve lets the agent acknowledge a message with an emoji.
It targets the latest user message unless given a `message_id`. A reaction can
stand alone for a simple acknowledgement, not for a request that needs an answer.

## Web search

In the global [configuration](./configuration.md#features), `web_search.provider`
controls where queries go:

- `auto` (default) tries the session provider's connected plan first, then
  other connected plans (ChatGPT, Claude, SuperGrok). If none is connected or
  all fail, Moa tries the API named in `web_search.api`, or the legacy
  `brave_api_key` if no API is named.
- `plan` uses only connected OAuth plans. Each attempt runs separately from
  the conversation using the plan's own search, without a separate API key.
  Plan limits apply. The session gets titles, URLs and snippets.
- `exa`, `brave`, `tavily` or `searxng` uses only that search API.
- `off` disables the tool. Moa also leaves it out if no selected backend is
  available. Setting an API key in the environment alone does not select an API.

## Asynchronous questions

In `moa serve`, `ask_user` defaults to `action: "post"`. Each question has
`question`, optional `context` (what is happening, why the agent asks and what
changes with each option), `options`, and `multiple`. Keep the question short
and put its explanation in `context`. One invocation may contain up to 32
questions, but a session can have **only one invocation open at a time**.
Each question is limited to 4 KiB of text, 2,000 bytes of context and up to
32 predefined options of 1 KiB each.

A question that is a real decision can carry a `case`, posted as the only
question of its call and with a single choice. Everything in it is optional:

| Field | Holds |
| --- | --- |
| `facts` | What was checked: up to 12 `text`, each with its `source` |
| `consequences` | What follows from each option: one entry per option, in order |
| `recommended`, `why` | The exact text of one option, and the reason |
| `if_no_answer` | What happens if nobody answers |
| `material` | Up to 6 items to look at, each with a `title` and a `kind` |

`kind: "images"` takes `images` (`path`, `name`, `caption`), `"page"` the
`path` of one self-contained HTML file, and `"comparison"` 2-3 `columns` and
up to 16 `rows` (`label`, one of `values` per column, `better`). Files are
**copied when the question is posted**, under the same workspace and deny
rules as `read`: up to 12 images (PNG, JPEG, WebP or GIF, 8 MB each) and 4
pages (2 MB each), 32 MB in all. Changing or deleting the file later changes
nothing. If one cannot be read, nothing is posted.

Options must differ from each other. A `case` that is not an object, a field
it does not have or a fact without `text` is an error that names the valid
fields, never a question without them.

An open question never changes. To correct it, post again with `replaces` set
to its ID: the old one closes and can no longer be answered, and what was said
about it moves to the new one. A decision calls the user once at most: a call
still scheduled keeps its time, and one that already rang or was refused is
not made again for the new version. The new version still needs your tap if the
old one did.

A project owner may have five questions open, and `for_question` takes a
question of one of its sessions to you
([how that works](./owners.md#questions-from-its-sessions)).

Before deciding, the user can ask about the question from
[For you](./serve.md#questions-and-decisions). It arrives as a `<question_message>` event
with the `question_id`; `action: "reply"` with `question_id` and `text` answers
beside the question. Neither message answers it or authorizes anything. A
question takes up to 20 messages from the user and 40 replies of 4 KiB; with
either spent, the user can only decide. If it
closes unanswered, a message still queued is withdrawn; one the model is
already reading is not.

The result is a durable `question_id`, not an answer. The later
`<question_answer>` event includes the original question, both timestamps and
the responder. The agent gets a bounded current inventory on each request;
`action: "list"` reads the open questions in full, with their case and the
latest of what was said about them (cut past 24 and 12 KiB), and
`action: "withdraw"` with `question_id` and `reason` retires an obsolete one
without granting approval.
Open questions survive Stop, compaction, Start fresh and restarts; rewind
invalidates questions whose origin left the active branch. **Dismiss** closes
without answering or calling the model; Stop alone leaves the question open.

While it waits, the agent is instructed to do **only already-requested,
answer-independent, local, completely reversible work** that commits nothing
important and starts no new spend, heavy load or data egress. If no work meets
all five conditions in [Questions from the agent](./serve.md#questions-from-the-agent),
it must end its turn and wait. This is model guidance, not a server-enforced
dependency lock. Permission and secret requests remain synchronous.

Set root-level `requires_tap: true` for deploy, merge, release or
permission-like confirmations. Only the human's own tap or typed answer can
resolve these: an owner agent, automation and voice relay are refused.
Non-human answers to ordinary questions retain their attribution.

Only owners' asynchronous questions accept `call_after_minutes` (5–240).
An owner's tap-only question gets the configured call delay by default
(15 minutes), subject to its call level and allowed hours. Other sessions,
blocking questions, permissions and task requests do not escalate. See
[Calls from an owner](./owners.md#calls-from-an-owner) for cancellation and
missed-call behavior. `tasks ask` is a separate request in For you › Requests,
not an `ask_user` question.

[`ask_user_async: false`](./configuration.md#features) restores the blocking
tool. Drain open questions and answers before disabling it; heed the rollback
conditions in that configuration reference before using an older binary.

## Task lists and closing notes

`tasks list` defaults to open tasks plus tasks done in the last 24 hours, with
finished tasks reduced to one line including a short closing-note summary.
Use `status: "open"`, `"done"` or `"all"` to change that window. Combine
`archived: true` with `status: "done"` or `"all"` to include archived tasks,
and use `limit` (default 50, maximum 200) to bound the result. `search`
matches titles, descriptions, subtasks and closing notes, ignoring accents
and case, and also searches finished and archived tasks. `tasks get` with an
`id` reads a task in full. These filters never widen which tasks the session
is allowed to see.

`tasks done` requires a short `note` saying what is true now and how it was
checked. `tasks withdraw` closes an obsolete task request with a required
reason, not an asynchronous question; it preserves the request in Done with
that reason. See [Tasks](./serve.md#using-tasks-in-the-web-ui) for who may
withdraw a request and where its closing note appears.

## Tool selection guidance

- Use `grep`, `find`, `ls` for exploration
- Use `read` before editing — `edit` and `multiedit` refuse a file that wasn't read first
- Use `edit` for surgical changes, `multiedit` for several changes in one file
- Use `apply_patch` for coordinated changes across multiple files
- Use `write` for new files or complete rewrites
- Use `bash` when you need actual shell behavior

## Self-documentation

`moa_docs` returns the pages of this documentation set from inside the binary.

Installing moa gets you a single static binary, with no copy of the repository
and nothing next to it on disk. Without this the agent could only answer
questions about moa from whatever it happened to remember — which is how
confident, wrong answers about flags and config files get produced. So a user
who is working on their own project can ask moa to write them a
`.moa/verify.json`, or explain how to trigger a run from a webhook, and get an
answer from the real documentation without cloning anything or opening a
browser.

Because the pages are embedded at build time, they always describe the exact
version being run: updating the binary updates its documentation with it.

The page names are listed in the tool description, which is the only cost this
carries in the system prompt — page content is read on demand, never
preloaded.

```
moa_docs(page: "configuration")   # config.json fields and precedence
moa_docs(page: "automation")      # HTTP API for triggering runs
moa_docs(page: "recipes/linear")  # worked end-to-end integration
```

## Memory

`memory` stores single-fact notes that survive across sessions. Each fact
declares its scope: `global` facts are visible in every project, `project`
facts are scoped to the current **repository** —
every git worktree of one repo reads and writes the same project facts, and
removing a worktree no longer strands what was learned in it. Files written
before 0.26 carry the older four-value `type` (`user`/`feedback` → global,
`project`/`reference` → project); they are still read, and a rewrite records
`scope` while keeping a compatible `type`.

Only an **index** — one line per fact — is injected into the prompt; full bodies
are read on demand. The index has a byte budget, and each scope gets a reserved
share of it with the leftover rolling over in both directions. Without that
reservation the more numerous project facts crowd out the global ones entirely,
which is the wrong trade: a small cross-project fact should not disappear only
because one repository has many project facts.

Memory is a last resort for a small, non-secret fact that is costly to
reconstruct and has no discoverable canonical source. A short pointer to an
external canonical source can be appropriate; copying that source into memory
is not. Memory is not a task tracker, scratchpad, instruction file, workflow
library, or secret store. Every write must declare either
`invalidate_when`, a single-line natural-language condition under which the
fact stops being true, or `durable: true` for a genuinely permanent fact. The
condition must be independently checkable now against a concrete source, not a
judgment about relevance: for example, "when issue #84 is closed", "when `git
log` shows branch X is merged", or "when port 3306 on that host responds
again". "When it is no longer relevant" is not a valid condition. Use
`durable: true` only for an otherwise eligible fact with no identifiable
invalidating event. Lifecycle is required, but it does not make rules,
preferences, procedures, task state, secrets, or copied project knowledge
eligible. If an identifiable event could make a fact false, use
`invalidate_when` instead of `durable`.
When reading a fact with an invalidation condition, delete it if you can verify
that the condition has occurred.

The write parameters are `name`, `description`, `scope`, `content`, and exactly
one of `invalidate_when` or `durable`. The description is a one-line hook of at
most 180 bytes — it is paid for on every turn, so the detail belongs in
`content`. `invalidate_when` is stored with the
fact and is shown by `memory` `read`; it is intentionally omitted from the
always-in-context `list` index. A successful write reports how much of the
index budget is in use, and how many facts overflow it and therefore never
reach the prompt.

`memory` `search` finds facts by text across names, descriptions and bodies in
both scopes, returning ids and a short snippet around each match rather than
whole bodies. It takes `query`, an optional `regex` flag (Go/RE2), `limit`
(default 10, max 25) and `offset`.

Other memory rules:

- **Anything with a discoverable canonical source does not belong here.** Read
  or reference AGENTS.md, skills, code, tests, configuration, documentation,
  scripts, tool definitions, issues, or other versioned artifacts instead of
  restating them.
- Standing rules, preferences, conventions and prohibitions belong in
  `AGENTS.md`. Reusable workflows belong in skills; executable procedures
  belong in scripts or registered tools.
- Credentials, tokens, keys, private signed URLs and other secrets belong in
  protected configuration, environment variables or a secret manager, never
  in memory.
- Prefer updating an existing fact over adding a near-duplicate, and delete
  facts that have become wrong, expired, or gained a canonical source.
- Current task state, progress notes and handoffs are not memories. Use the task
  tracker, or the session checkpoint only for active, non-reconstructible
  pre-compaction state.

Project facts written before 0.25 lived under `~/.config/moa/projects/<hash>/`,
keyed by the path of the working directory. moa copies them into the
repository-keyed store the first time it opens each project, and leaves the old
files alone so an older binary still finds them. A store whose directory no
longer exists cannot be matched to a repository — git cannot say which repo a
deleted worktree belonged to — so it is listed once in
`~/.config/moa/codebases/orphaned-memory.json` with its path and fact count
instead of being guessed at. Starting a session in that directory again, if it
comes back, migrates it.

## Bash: persistent state & background jobs

`bash` persists working directory and exported environment between calls within
a session: a `cd` or `export` in one call is visible in the next (an EXIT trap
captures `pwd` and `env -0` after each command). A few variables are never
persisted (`PWD`, `OLDPWD`, `SHLVL`, `_`, `BASH_ENV`, `ENV`, and exported bash
functions) because a real interactive shell regenerates them. Subagents get an
isolated copy seeded from their parent (subshell semantics: a child's `cd`/env
changes never propagate back).

Set `async: true` to launch long-running work in the background and get a job
ID: block on `bash_wait` when you need the result, peek with `bash_status`, or
stop it with `bash_cancel`. Background jobs do **not** persist `cwd`/env
changes. A synchronous call can't be promoted after launch — cancel and
relaunch with `async: true`.

## Sandbox

Path-based tools are sandboxed to the workspace directory by default. Escape attempts via `..` or symlinks are blocked.

Override with:
- `-yolo` flag
- `path_scope: "unrestricted"` in config
- `allowed_paths` for specific extra directories
- `/path add <dir>` at runtime in the web UI

### Dangerous-command confirmation

As a heuristic mitigation against prompt injection, `bash` commands that
download and immediately execute remote code (the `curl … | sh` shape, and its
`bash <(curl …)` / `sh -c "$(curl …)"` variants) always require explicit user
confirmation, even in permissive modes. Commands that appear to update moa or
stop or restart its service also require confirmation, even in `yolo`.

The check recognizes simple, standalone `git grep`, `git show`, `git log -S`
and print-only `sed -n` searches as reads. Options that can run helpers or
write files, shell pipelines and here-documents don't get this exception.
Use `grep` or `read` to inspect files and `write` to save literal text without
shell interpretation. This check is a heuristic, not a sandbox.
It cannot detect helper programs configured in the repository itself.

## Subagents

```
subagent(task: "...", model?: "...", thinking?: "...", tools?: [...], async?: bool)
```

Async flow: call with `async: true` → get a job ID → block on `subagent_wait` (preferred) or poll with `subagent_status` → optionally `subagent_cancel`.

### Live sub-conversations

A subagent is a full agent with its own streaming conversation, not just a
black box that returns text. While one runs, its activity (thinking, tool
calls, output) streams to the UI as it happens:

- **Web:** an *agent tray* appears above the input bar showing how many agents
  are working. Drag it up (or tap) to expand the list, then tap an agent to
  open its sub-conversation — rendered exactly like the main chat, updating
  live. A back arrow (or `Ctrl+G`) returns to the parent conversation. Async
  agents can be cancelled from the tray. The tray only lists *live* agents;
  finished ones drop off. At completion the parent timeline receives exactly one
  terminal outcome card keyed to the job: a completed child has **Result** (an
  explicitly bounded excerpt is labelled as such), a failed child has **Error**,
  and a cancelled child has no result. **Conversation** always opens the full
  child transcript. This card is independent of whether the parent model got
  the text through the normal async notification or through `subagent_wait`.
The parent agent still receives the subagent's final text as the tool result,
so its own context is unchanged — the streaming view is purely for the user.
When a child fails and its transcript can be reopened, its failure message
preserves the underlying error and any partial output, and tells the parent it
can continue the saved job with `resume: "<job-id>"` rather than starting over.

A resumed subagent keeps the model and thinking level it already ran under, so
continuing a `sol` or `fable` child does not silently switch it to the parent's
current model. Passing `model` or `thinking` explicitly always wins, both on a
fresh subagent and on a resume. Transcripts saved before those fields were
recorded — or pointing at a model that no longer exists — fall back to the
parent's model/thinking instead of failing the resume.

### Guardrails

Child agents run with their own, independent limits (they do **not** inherit
the parent's numbers, and have no `$` cap of their own: what they spend counts
against the budget of the run that launched them, see
[Cost & persistence](#cost--persistence)):

| Limit | Default | Config key (`config.json`) |
| --- | --- | --- |
| Max turns | 100 | `subagent_max_turns` |
| Max run duration | 10m | `subagent_max_run_duration` (Go duration, e.g. `"15m"`) |
| Max concurrent async jobs | 5 | `subagent_max_concurrent_async` |

Context compaction is enabled for children, with the same threshold as the main
session, so a long-running child won't fail by exhausting its turn budget.
Tool-result trimming is not: a child goes straight to compaction. What
a child never gets is the pre-compaction step (`compact_strategy`): it has
neither `memory` nor the ephemeral checkpoint to write to, so a warning could
only produce stray files, and its findings already travel back in its report.

Children cannot spawn their own subagents, use `memory`, call `ask_user`, use
`checkpoint`, search `history`, or direct other sessions with `sessions`; a child of the project
owner reads the `book` but cannot write it. A child started by a forked skill
has that same denylist.

### Cost & persistence

`subagent_status` reports a running/finished job's token usage and cost
(computed with the *child* model's pricing, which may differ from the parent).
In `moa serve` it also answers for a job that has already left memory, reading
its outcome from the saved transcript; a transcript left unfinished by a
restart is reported as interrupted and can be continued with `resume`.
The web UI shows each agent's cost separately from the session total.

**Budget.** A run limited by `max_budget` (or by a goal's remaining budget)
shares that limit with every subagent it launches or resumes, and with theirs:
the run stops once what the whole family has spent exceeds it, even when the
child runs in the background. A child on a model without known pricing adds
nothing to the total but still stops when the limit is exhausted. The cost is
charged when each response arrives, before its tools run, so a child started by
that response already sees it. The session total is saved with the session, so
closing and reopening a conversation keeps it instead of starting again at $0.

Finished subagent transcripts are persisted to a side directory next to the
parent session (`<session-id>.subagents/<job-id>.json`), so they survive
restarts and can be reopened. They are removed when the parent session is
deleted.

For Anthropic subagents, `moa serve` also keeps a prompt-cache audit per job in
`<session-id>.subagents/<job-id>.cache.json`, removed together with the
session. It holds only SHA-256 digests of the final request (whole body,
tools, system, options, a rolling hash per block) and the position and TTL of
each cache marker — never prompt text, signatures, images or credentials. It
records the first and the latest request plus `count`: the number of final
request bodies built for that job. The file is written when the first request
is built and again when the job ends, so if moa crashes mid-job only the first
request (`count` 1, no `last`) is kept; `last` is also absent if it could not be
computed. Each resume is a new job with its own file,
so counts are per job, not summed across resumes. An HTTP retry resends the
same body and counts once; a fast-mode fallback rebuilds the body and counts
again. A resumed job's `resumed_from` names the job it continued: compare the
original job's `last` with the resumed job's `first` to see where the prefix
diverged. Treat this file as private: hashes can confirm guessed content; do not share it publicly.
The terminal UI does not persist subagents and keeps no audit.

## History

`history` lets the agent check what was actually said instead of trusting a
summary. It searches the original messages of the current session, including
those a compaction has summarized, a [Start fresh](./serve.md#prompt-cache-expiry-and-start-fresh)
has cut off or a trim has elided, and only on the branch you are on.

- `search` finds the messages that contain every word of `query`
  (case- and accent-insensitive; a phrase in double quotes), oldest first, each
  with its ID, author and a snippet. `role` narrows it to `user`, `assistant`,
  `tool` or `ask_user`; that last one finds your answers to the agent's
  questions, with who gave each one. Up to 50 results per call, and `after`
  continues a long list.
- `read` returns one message by ID, in pages for a long one.
- `around` shows the messages just before and after one (up to 20 each way).

It never changes the conversation, the compaction or what the model is sent.
Every result is capped at 16 KiB. Main sessions, owners and the headless CLI
have it; subagents do not. In the web UI its card shows what was found in
readable form.

## MCP tool search

On supported Anthropic models and the ChatGPT plan, MCP tool definitions load into the model's
context on demand. The agent first calls `tool_search` with keywords, a server
name or an exact tool name; `select:<name>,<name>` loads exactly the named
tools. A search loads up to eight tools. They remain loaded for the rest of
the conversation's current context; after compaction the agent searches again
as needed. Calling an unloaded tool returns instructions to load it first.
Other providers receive all tool definitions as before. This does not change
tool permissions or when the MCP server itself starts.

Older Anthropic models that do not support deferred tools, and endpoints that
reject the feature, also receive the full definitions.

## Repeated tool calls

A run that repeats an identical batch of tool calls **and results** gets a
warning after the third repetition and stops after the sixth, so a stuck model
cannot burn tokens indefinitely. Both successful and failing results count;
a changed call or result starts a new streak. The status tools
(`bash_status`, `bash_wait`, `subagent_status`, `subagent_wait`) are exempt,
since waiting on background work is normal; turns made only of these tools
neither count nor reset the streak. A batch that **you** fully refused (denied
permissions or declined password cards) does not count and gets no warning.

## Custom script tools

Define tools as JSON files in `.moa/tools/`:

```json
// .moa/tools/deploy.json
{
  "name": "deploy",
  "description": "Deploy to staging",
  "command": "bash scripts/deploy.sh staging"
}
```

Each file defines one tool that runs a shell command. The tool is registered
automatically when Moa starts in that project — but only for directories the
user has explicitly *trusted* (like `.mcp.json` and repo-local config), so an
untrusted repo can't register shell-executing tools that auto-run at the first
prompt.

Optional fields and parameters:

- `timeout` — max seconds the command may run before it's killed (default `60`).
- `args` — a runtime tool parameter (string). When supplied, it's passed
  positionally to the command, which can reference it as `"$1"`, `"$@"`, etc.
  Passing it positionally (not interpolated into the command) avoids shell
  injection.

## Verify

Define project checks in `.moa/verify.json`:

```json
{
  "checks": [
    { "name": "build", "command": "make build" },
    { "name": "test", "command": "make test" },
    { "name": "lint", "command": "make lint" }
  ]
}
```

Run with `/verify`, or automatically after changes if `auto_verify` is enabled in config.

### Verifying another repository or worktree

Checks run in the session's working directory by default. When a session's work
spans several checkouts — the conversation starts in one repository and the code
being changed lives in another worktree — point verify at the other directory
instead of editing `.moa/verify.json` to reach across:

```
/verify ../other-worktree
```

The agent can do the same through the tool's `cwd` parameter. Relative paths
resolve against the session directory, and the target's own `.moa/verify.json`
is the one that runs.

The directory must be one the session is allowed to touch: running a
`.moa/verify.json` means running the shell commands inside it, so the sandbox
applies here as it does everywhere else. If it is refused, allow it with
`/path add <dir>`. Sessions running unrestricted (YOLO) can target any
directory.

The `verify` tool is available even when the session's own directory has no
`.moa/verify.json` — otherwise it would be missing from exactly the multi-repo
sessions that need it. Called with nothing to run, it says so.

## Passwords for one action

`run_with_secret` and `browser_fill_secret` let the agent use a password the
owner types on a card, for one action the card shows. Every request shows a
card, whatever the permission mode. Only someone using the web UI or the paired
app can answer it: an owner session cannot. A card waits until it is answered,
and Stop cancels it.

### Commands (`run_with_secret`)

- The card shows the exact command, its working directory and, for `ssh`, the
  host. That command runs in a terminal (a PTY), so programs that read the
  password from the terminal (`sudo`, `ssh`, `security unlock-keychain`) work.
  For a remote command use `ssh -tt host …` so the remote program gets a
  terminal too.
- The value is typed at every password prompt of that one run, with no limit.
  The run stops without resending it when a prompt comes back after a
  recognisable authentication failure (`Sorry, try again`, `incorrect`,
  `denied`…). It is never typed after Stop or after the command has ended.
  Nothing is kept for the next command.
- The command runs with moa's own environment, not with variables exported by
  earlier `bash` calls.
- Values with line breaks or other control characters are refused. A terminal
  line holds at most 4,095 bytes, so a longer value reaches the program cut
  short.
- The value does not go to the chat, the transcript, the model or any event.
  Where the command's output contains it (for example an echo), it shows as
  `[secret]`.
- **Limit:** the command receives the password and can do anything with it,
  such as save it or send it elsewhere. Redaction only catches the exact value
  in the output, not a transformed copy. Read the command on the card before
  allowing it.

### Web pages (`browser_fill_secret`)

The page's origin and the fields' real labels shown on the card come from the
browser. The fill response is redacted. This tool does **not** keep the password
out of every place, and these limits are known and accepted:

- **Which server receives it.** The tool uses the first MCP server that offers
  `browser_type` and `browser_evaluate`. Any such server can therefore receive
  the password and report any origin, including one added for a single
  Automation API run. Its answers are what the card shows.
- **Frames.** The origin is checked again just before typing, but against the
  top-level page, not the frame the field is in, and only once before the
  first field. A field inside an iframe that navigated to another site after
  the card appeared would still be filled, and so would a page that navigates
  between that check and the typing, or between two fields.
- **Files on disk.** Playwright can write a snapshot file for the fill itself
  (for example under its `--output-dir`), and that file contains the field's
  value. moa does not delete or redact it. Images returned by the server are
  stored before the redaction runs, and audio or other content converted to
  text can reach the chat and the model in an encoded form.
- **Escaping.** A password that mixes characters Playwright escapes in its own
  way (for example a backspace together with an apostrophe) can appear escaped
  in the fill response, where the redaction does not recognise it.
- **Later snapshots.** Any later look at the page with the field still filled
  (`browser_snapshot`, `browser_evaluate`, a screenshot) can show the value in
  the chat and send it to the model.

### Saving on the iPhone

In the iOS app the card offers **Save on this iPhone** for fields the agent
gave an `alias`. The value is kept in this
iPhone's Keychain behind Face ID, only for the paired server, and is not synced.
The next time the same exact action is requested, **Allow with Face ID** uses it
in one tap. If the action is different, the card says so and the saved value has
to be filled with Face ID before allowing. For a command, the same action means
the same command, directory and host. For a page, it means the same origin,
the same fields in the same order (label, type and kind), and the same submit. Settings › Saved passwords lists
the saved values and forgets them. Unpairing forgets them all; if the Keychain cannot delete them, the app says
so and asks to unpair again. Each use sends
the value to the server, just like typing it.
