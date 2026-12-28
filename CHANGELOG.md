# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **[No connection](docs/serve.md#without-a-connection)** is said above the
  message box before you write, and tells a device without a network from a moa
  that cannot be reached. A message that could not be sent stays in the
  conversation, attachments included, to try again or edit.

### Changed

- **[Questions from an owner's sessions](docs/owners.md#questions-from-its-sessions)**
  go to the owner first. It answers them or asks you in its own words, and your
  answer reaches both. What it has not handled in 15 minutes comes to you,
  saying which session asks and what it is working on.
- **An owner can have five questions open** for you at once, on different
  matters. Its live bar and its row show the same number as For you, including
  the permissions its sessions wait for.
- **Permissions and tap-only questions of an owner's sessions** now send a
  notification.
- **Sessions with an error and late runs** are said beside that number, by name,
  instead of being added to it.
- **[Ask](docs/serve.md#questions-and-decisions)** no longer opens a second
  sheet: what you ask about a question slides over it, or stands beside it on a
  computer. The question says when you have talked about it and when there is an
  answer to read, and the conversation keeps one line that opens it, also once
  the question is closed. Answers show their formatting.
- **An answer to what you asked** sends a
  [notification](docs/serve.md#push-notifications) when moa is not on screen on
  any device. It says only who answers; tapping it opens the answer.

### Fixed

- **Errors without a connection** say that moa could not be reached instead of
  “Failed to fetch”.
- **Reconnecting while the agent works** no longer takes up to 16 seconds to
  bring the conversation up to date.
- **Sheets you type in** move with the phone's keyboard instead of jumping.
- **[Ask](docs/serve.md#questions-and-decisions):** what you ask about a question
  stays on screen from the moment you send it. On a slow connection it could
  disappear until the next refresh. One that could not be sent now stays where
  it was, to try again or edit. Neither it nor what you were writing is lost when
  the app reloads.
- **After moa restarts,** the conversations on screen come back on their own,
  with what you were writing. Sending to a conversation that is not loaded
  reopens it and delivers the message, instead of failing with “not found”.

## [0.54.0] - 2026-12-23

### Added

- **[Decisions](docs/serve.md#questions-and-decisions).** When a question is more than a
  formality, an agent can lay it out in For you: what is happening, what it
  checked, what follows from each option, which one it recommends and what
  happens if you don't answer, with images, pages or a comparison to look at.
- **[Event hooks in the web UI](docs/automation.md#event-hooks).** Add, edit and
  delete hooks, copy or replace their URL, and choose which owner, folder or
  session gets their events, without editing `config.json`. When you place a
  waiting event with an owner, you can send the next ones there too.

### Changed

- **Every [question in For you](docs/serve.md#questions-and-decisions)** is now
  laid out like a decision, with or without that extra context. **Ask** about it
  before answering, or go through them **One by one**.
- **Answering from a conversation** opens the question over it and brings you
  back to the same line, with your draft as it was. If more are waiting, the
  live bar shows for a few seconds how many and the next one, with **Next**.
- **Questions, requests and scheduled runs** of a conversation now wait in the
  [live bar](docs/serve.md#questions-from-the-agent) instead of stacking over
  the message box. A new question shows its text there for a few seconds, then
  folds into a count until you open it.
- **[Sidebar](docs/serve.md#session-list).** Closed and dormant owners and saved
  sessions each open a screen of their own, with a filter. **By project** only
  lists projects with something open.
- **New [owner faces](docs/owners.md#the-interface).** A closed owner folds
  asleep, and an error no longer looks like a question.
- For you marks the questions whose agent is **Still working**, instead of
  marking the ones that stopped to wait.

### Fixed

- On a phone, the button that sends your answer stays above the keyboard when
  you write it in your own words.
- On a computer, clicking a notification opens its session once, instead of
  over and over until it fails.
- A request you complete with a note stays open, note included, if it can't be
  sent.
- A session keeps its owner after its directory, such as a merged worktree, is
  removed.
- Renaming an owner no longer breaks the event hooks that name it, and saving
  settings keeps the `config.json` fields this version doesn't know.
- Stopping Moa or closing a session no longer waits for an MCP server that is
  still starting, and a restart keeps the session's tools.
- An answer given just before **Stop** no longer makes Moa retry it nonstop
  while the session is busy.

## [0.53.0] - 2026-12-22

### Added

- **[Claude Opus 5.6 and Sonnet 5.6](docs/cli.md#model-aliases).** `opus` and
  `sonnet` now select them, and the API key backup accepts both. Thinking is
  always on, at `medium` effort by default. Opus 5.6 has no
  [fast mode](docs/cli.md#fast-mode) in Moa.

### Changed

- Opus 5.5 and Sonnet 5.5 leave the model selector. Sessions that already use
  them keep working.

### Fixed

- Compaction and `/handoff` give Claude models that always think room for
  both thinking and the summary. A summary that still hits the output limit starts
  with a note saying its last part is missing, instead of passing as complete.

## [0.52.0] - 2026-12-19

### Added

- **[Quick terminal](docs/serve.md#quick-terminal).** Type or dictate a shell
  task without starting a session. See each command as it starts and its
  result as it finishes. The model can run local reads and explicitly requested,
  easily reversible local changes automatically. Review other commands before
  choosing **Run**. A typed `!` bypasses the planner.
- **[Web search](docs/tools.md#web-search).** `web_search` can use connected
  ChatGPT, Claude and SuperGrok plans or a search API (`exa`, `brave`, `tavily`,
  `searxng`). By default it tries the session provider's plan first, then other
  connected plans, then a configured API. Choose plans only, one API or `off`
  to control where queries go.
- **[Custom models and providers](docs/configuration.md#custom-models-and-openai-compatible-providers).**
  Add models, override catalog entries or connect OpenAI-compatible Chat
  Completions and Responses endpoints without rebuilding Moa.
- **Replies and reactions.** Swipe right to reply, select text anywhere in a
  message to quote it, or react with an emoji. Reactions work both ways and
  stay on the message. An agent can acknowledge a notice without a text reply.
- **Paste as file.** Long pastes become named documents. Rename one or switch
  back to **Paste as text**. Use **+ → Paste as file** for shorter snippets.
- **Searchable Rewind.** Find a message, edit a prompt, jump to a reply or
  resume an earlier branch, including one that never received a reply.
- **Books and events.** List a book's headings and read a range of lines,
  including over Remote MCP. Open a full event, route it to any owner or
  jump to the message it delivered.

### Changed

- **Model selection.** Browse by family. Owners can list exact specs and
  thinking levels with `sessions action="models"`. Unique whole words also
  resolve a model; ambiguous matches list the choices. The picker hides 19
  older models, but their IDs still resolve. `haiku` now selects Claude Haiku
  5.5. GPT-6 Sol remains selectable for Daybreak.
- **Dictation.** Use ✓ to edit or ↑ to send. Once the audio is uploaded, the
  server transcribes and sends even if the phone disconnects.
- **ACP sessions** can now compact automatically at `compact_at` using the
  agent's own compaction command.
- **Usage** shows when OpenAI and Grok plan windows reset.
- **Owner reports** are saved before delivery. The last working child's
  completion releases the batch without waiting out the timer.
- **Stop hooks** receive verification results by edited file extension. This
  repository's `stop-verify` hook checks for a passing `verify` after the last
  tracked code edit, not just a call to the tool.

### Fixed

- Permission cards reveal hidden Unicode characters before approval.
- Recalling queued messages or stopping a run no longer puts incoming notices
  and reports in your draft or loses them.
- Oversized messages no longer block access to older history. Parallel tool
  calls keep their individual results across partial history loads.
- Fixed repeated compactions, stale Antigravity model keys and a Grok
  client version mismatch that caused HTTP 426 responses.
- Explicit Responses refusals no longer let pending tools run.

## [0.51.0] - 2026-12-12

### Added

- **Pick up where you left off.** Conversations remember how far you read
  across devices and mark the first unread reply. Choose **Summarize** for
  an on-demand summary of what you missed. Each line takes you to the
  message it cites.
- **Search messages.** Use `Cmd/Ctrl+F` in a conversation to search the
  full transcript, including messages from before compaction, or look under
  **Messages** in the command palette to search across projects. A match
  opens right in the conversation. Scroll in either direction without losing
  your place as new replies arrive, or choose **Latest** to catch up.
- **Remote MCP control.** Connect an MCP client to act as you: read and
  steer sessions, manage tasks and books, answer questions (including those
  that require a tap) and grant or deny permissions. A client can decline a
  password request but cannot fill it. The opt-in server runs on a separate
  listener and supports OAuth 2.1 and personal tokens. Messages name the
  client that sent them, and you can review calls and revoke connections in
  **Settings**. See [Remote MCP control](docs/automation.md#remote-mcp-control).
- **Watches and webhooks.** A remote client can ask moa to send an HTTPS
  alert when a session finishes, fails or needs input, when something shows
  up in **For you**, or when a task gets a comment or is completed. Webhooks
  support moa, GitHub and Standard Webhooks signatures or a bearer token.
- **ACP agents as providers.** Add a coding agent that speaks the Agent
  Client Protocol over stdio to `acp_agents` in the global configuration.
  Its models appear in the picker for sessions and owners. The agent keeps
  its own tools and history and gets access to moa's session tools over MCP.
  See [ACP agents](docs/configuration.md#acp-agents).
- **GPT-6.3 Astra** with Fast mode. The `astra` alias now selects it;
  `gpt-6.2-astra` stays available by ID.
- **Separate conversations between the same two owners.** Give a topic a
  subject to start a new thread with its own turn limit. Owners can reply
  in a specific thread, and you can follow or stop each one separately.
- **Context and quota reporting.** Owners and parent sessions can see how
  large a session or subagent's context is and whether its cache is warm
  before deciding to resume it. The owner's `sessions` tool also shows
  cached provider quotas and can request a breakdown with `quotas`.

### Changed

- **Calls with an owner** start with more of the project's decisions and
  recent reports. The owner can look up open sessions and past conversations
  during the call. You can answer any of the owner's open ordinary questions
  by voice, not just the oldest. The minutes now include the reasons behind
  decisions and flag unanswered requests for information.
- **Desktop and phone** share a graphite palette and locally hosted fonts,
  with clearer distinctions between speakers, tool output and code. Filter
  **Events** by source and the view remembers your selection when you return.
- **Settings** groups accounts, quotas and reset times by provider. On the
  phone, swiping back from a settings page returns you to the list without
  revealing the conversation underneath.
- The iOS microphone prompt now mentions voice calls as well as voice
  messages. The [mobile guide](docs/mobile.md) links to the App Store.

### Fixed

- A final message between owners now wakes the recipient without counting
  against the thread's turn limit. Task notices, handoffs and scheduled runs
  can wake closed sessions even when the external automation limit is full.
- **ACP sessions** reopen with the saved model and keep replies to queued
  messages separate. **Compact** and **Start fresh** now handle a context
  that begins with a folded group of messages.
- **Pruning** preserves your answers to `ask_user`, and history search
  recognizes answers to asynchronous questions.
- Stopping while moa waits to repair a stream keeps the partial reply just
  once. The OpenAI provider no longer retries `insufficient_quota` responses.
- Sidebar menus stay above neighboring rows, and system reminders appear as
  **System** messages without the XML tags.

### Security

- Remote MCP sign-in asks you to check the app and its return address after
  entering the code, before you approve the connection. Revoking a client
  cancels its calls in progress and removes its watches and webhooks.
- Updated Go to 1.26.12, `golang.org/x/net` to 0.64.0 and `pion/dtls` to
  3.1.14 to address security advisories.

## [0.50.0] - 2026-12-09

### Added

- **Gemini through Antigravity.** Sessions can run Gemini models through the
  Antigravity CLI (`agy acp`) signed in with your Google plan. Switch between
  Gemini and the other providers in both directions mid-session; the session
  follows its permission mode, shows the plan quota on **Usage**, and offers
  Compact and **Start fresh** from Antigravity's own context. moa's tools
  reach Antigravity over a loopback MCP server and render as the native tool
  cards. Short aliases `neon`, `carbon` and `hydrogen` select the Gemini 4
  models. See [Models](docs/cli.md#model-aliases).
- **Owners can talk to each other.** An owner with **Can write to** set for
  another owner can send it a direct message with the new `converse` tool,
  for quick questions that are not a task. You read every exchange as a
  read-only thread between the two, with **Stop** and **Let them continue**;
  an exchange pauses after 12 turns until you let it go on.
- **A redesigned 1-on-1 call with an owner.** The call starts with a context
  pack built before any audio opens (the owner's book, recent messages with
  the latest report whole, recently sent files and pending questions), so it
  no longer starts cold. The backend reasons with you instead of answering in
  three sentences, can search the book and read attachments and other
  sessions, and `ask_session` waits for a free session's answer within the
  same turn. On the ChatGPT plan you can talk over the reply, and the voice
  is selectable (`cove` or `sol`).
- **Live Preview v2.** One stable port serves every device you use: each
  browser has its own preview target, tied to the device that opened it and
  dropped when that device is revoked. Dev servers work as they do in a normal
  browser (HMR WebSockets, streamed and server-sent responses, your app's own
  cookies), and a failing preview explains why instead of showing a bare
  error. On the phone the preview opens in a native frame without the zoom
  overlay; on the desktop it splits the screen when the pane is wide enough,
  follows the page's real route and reloads for real. A one-tap chip in the
  chat opens it. See
  [The Live Preview proxy](docs/serve.md#the-live-preview-proxy).
- **Project hooks.** `.moa/hooks.json` declares `PreToolUse`, `PostToolUse`
  and `Stop` hooks per repository. A repository's hooks run only once you
  trust it, trust follows its worktrees, hook payloads carry more context,
  and a `Stop` hook can block the agent from finishing and say why, up to a
  fixed number of retries per run. See
  [Configuration](docs/configuration.md).
- **Places.** **Settings** and **Events** are places like the others: one
  movement from the drawer on the phone, one head for every place. Settings
  is reorganized into four groups and uses a column on the desktop.
- **For you triage.** Filter by owner, move with `j`/`k`/Enter/`e` on the
  desktop, swipe to mark read on the phone. A running session that asks
  nothing and shows no progress for 30 minutes is flagged as quiet, with
  **Open** and **Stop**, and owners untouched for over a week fold into a
  **Dormant** row that reopens when anything needs them. News renders as
  Markdown when open.
- **Quote in the chat.** Quote a message or a selection into your next
  message.
- **Sessions the restart cut are woken.** After `moa serve` restarts, each
  session cut mid-turn receives a note of what was cut and continues; a
  session working for an owner is reported to its owner instead. A woken turn
  is never paid with the backup API key. See `resume_after_restart` in
  [Configuration](docs/configuration.md).
- **Agents can search past conversations** of the project with the `recall`
  tool, and can prune their own context before it fills up.
- **The agent knows its limits.** Runs get a reminder as active time nears
  its cap (75 % and 90 %) and as turns and spend near theirs (80 %), and a
  subagent is told its budget up front. The reminders appear as a thin system
  line and never touch the cached prompt. `/goal`'s default verifier is now
  Claude Sonnet 5.5.
- **`report_friction`** lets an unattended agent leave a redacted note about
  what blocked it in `friction.jsonl` in the config directory.

### Changed

- **Mobile sheets all behave the same:** every modal surface drags down to
  dismiss, and headed sheets carry a ✕ with a 44 px target.
- **Mobile and desktop navigation.** The composer's **+** opens a sheet,
  Artifacts has one icon, the drawer groups its doors with inline counts, the
  owner chip reads *‹ Name* on a child session, and the desktop right panel
  keeps Artifacts and Live Preview mounted when you switch tabs.
- **Owner sheet, overview and command palette** are redesigned; the palette
  adapts to where you are and orders **Recent** by real recency.
- **Image and artifact previews are lighter:** images open straight from their
  URL and are cached by version, and JPEG orientation is applied.
- **Leaner prompts.** Six rarely used tools (`run_with_secret`, `moa_docs`,
  `send_file`, `dreaming_undo`, `fetch_content`, `apply_patch`) load on demand
  through `tool_search` on providers that support it, and system prompts and
  tool schemas are shorter, saving tokens on every request.
- **Faster and lighter.** Streaming messages render incrementally, live
  WebSocket updates are coalesced, session listing and saving are
  incremental, and polled endpoints answer `304` when nothing changed. Your
  message is written to disk before the provider reads it, so a crash cannot
  lose it.
- **Book:** the title falls back to the first heading, and a Git freshness
  check puts a notice on a book page that Git shows is out of date.

### Fixed

- **Remote MCP tools** no longer fail after 15 seconds while the server is
  still working on a slow call.
- **Book editor:** Save sent no content and could truncate `PROJECT.md`; it
  now asks before discarding edits and no longer reopens stale files.
- Large images open instead of failing on the 2 MB text-read limit, and a
  republished file is decoded again.
- `apply_patch` handles anchors and blank lines correctly, and `find` accepts
  patterns with a slash.
- Transient provider errors in a stream are repaired instead of ending the
  run, and ambiguous permission verdicts fail closed.
- The native apps no longer leak lifecycle resources or race on audio, late
  WebView messages and cookies.

### Security

- Live Preview: a paired device's preview targets are dropped and its open
  sockets severed when the device is revoked or expires; the app's own
  cookies keep their names and only moa's reserved ones are protected.
- Transcript search redacts tool-call arguments, including escaped quotes,
  so passwords never appear in results.
- `dompurify` updated to 3.5.1 (GHSA-qm7q-q8h9-jg8q, GHSA-hrxw-jjj6-2g2j).

## [0.49.0] - 2026-11-24

### Added

- **GPT-6.2 Astra and GPT-6.2 Sol**, with Fast mode. The `astra` and `sol`
  aliases now point at them; the earlier GPT-6 and GPT-6.1 models stay
  selectable by ID. See [Models](docs/cli.md#model-aliases).
- **Several Anthropic plan accounts.** **Settings → Providers** lists your
  plan sign-ins in priority order, with each account's state and 5-hour and
  weekly usage; add, reorder, reconnect or remove them. When the account in
  use reaches a confirmed limit, the request moves to the next one, and your
  API key, if you saved one, is used only when every account is exhausted. The
  status line and usage widget name the account serving you when it is not
  the first. See [Provider sign-ins](docs/serve.md#provider-sign-ins).
- **Owners can stop and close sessions.** The `sessions` tool gains `stop`
  (the UI's Stop, for sessions the owner started) and `close`, and can start a
  session on Daybreak with `model: "daybreak"`. Sessions you started stay out
  of reach. See [Owners](docs/owners.md).
- **Nightly dreaming** (off by default): an owner consolidates its book and
  project memory while you sleep, keeping every line verbatim in an archive,
  marking superseded decisions rather than rewriting them, and undoable per
  night. Settings lets you choose the reader and organizer models, offering
  only those that fit the night's budget (`dreaming_reader_model`,
  `dreaming_organizer_model`). See
  [Dreaming](docs/owners.md#dreaming-nightly-consolidation-of-the-book-and-the-memory).
- **Live tasks.** An owner's task can be linked to the session executing it;
  **Tasks** shows owners' checklists by default with each executor's state
  (*Working*, *Stopped*, *Not started*) and the latest comment. The backlog now
  holds ideas nobody has decided yet. Owner reports say what will run next and
  name stalled tasks.
- **Remember a secret for a few hours.** When answering a password request you
  can let moa reuse that secret for the same alias in any session; a key on
  the For you tray lists what is remembered and lets you forget it.
- **Redirect now.** A message sent while the agent works now waits for its
  current tool batch instead of cutting pending calls. To interrupt, press
  **Redirect now** on the queued line or send with ⌘/Ctrl+Enter; the same works
  in a subagent's view. Owner and parent messages queue the same way, and the
  `sessions` and `subagent_steer` tools, the subagent steer endpoint and the
  Automation API reply take an optional `redirect`. See
  [Queued commands and mid-run messages](docs/serve.md#queued-commands-and-mid-run-messages).

### Changed

- **A session keeps its system prompt across restarts and deploys.** The
  prompt and the inputs it was built from are saved with the session, so a
  restart no longer drops Anthropic thinking blocks or the prompt cache.
  Compaction, **Start fresh** and `/reload` (when files changed) rebuild it.
- **Idle sessions with live background jobs count as working** in the owner's
  rows, the drawer and the live bar tally.
- **Faster to open.** Large sessions open much faster (branch targets are
  computed in one pass), static assets are compressed and cached, fonts come
  from the app, and the session list no longer recomputes on every streamed
  token. Saving skips transcript rewrites that would change nothing.
- **Owner reports say when a question was already answered**, so owners stop
  relaying an answer the session already has; a stopped, unread answer is not
  reported as delivered. Owners also learn what you say in a session they
  launched.
- **Voice calls reason more like a partner.** The Live voice debates from the
  conversation's context and brief, keeps that context through compaction and
  delegated questions, and bounds startup recovery.

### Fixed

- **Comments on HTML documents** work on callout `div`s and other text
  containers, not only on paragraphs.
- **Live Preview** opens the path you typed as its first page instead of
  appending it to every request, so file URLs no longer 404.
- A session whose saved prompt cannot be read opens with a fresh prompt.

### Security

- Go toolchain updated to 1.26.11 (GO-2026-6859).

## [0.48.0] - 2026-11-10

### Added

- **Comment on documents as you read.** In a Markdown or HTML artifact, tap a
  paragraph or select words to write or dictate a note. In a PDF or image,
  **Mark an area to comment** lets you drag a box; the note sends a crop and,
  for PDFs, any text found inside it. Keep drafts on your device, review them in the note
  tray, then send them together to the conversation that delivered the file,
  or use **Send now** for one note without leaving the reader. Numbered
  questions in Markdown and HTML offer **Yes**, **No** and **Your call** quick
  replies. See [Commenting while you read](docs/serve.md#commenting-while-you-read).
- **GPT-6.1 Terra**, available as `terra` or `gpt-6.1-terra`, with Fast mode.
  GPT-5.6 Terra remains selectable by its ID.
- **Claude Fable 5.2**, available as `fable` or `claude-fable-5-2`, with Fast
  mode. Fable 5.1 remains selectable by its ID.
- **Meta Muse Ember 1.0**, available by ID as `muse-ember-1.0`;
  `muse` still selects Muse Spark.
- **MCP tools load on demand** on supported Anthropic models and the ChatGPT plan. The agent
  uses `tool_search` to find tools by keywords, server or exact name, instead
  of putting every tool definition into its context up front. Other providers
  keep the full tool list. See [MCP tool search](docs/tools.md#mcp-tool-search).
- **More detail in CLI JSON-lines output:** subagents' tool calls carry their
  child ID, and compaction reports the summarizer and its token usage, with
  job IDs to link background summaries to their usage events.

### Changed

- **Repeated tool calls are checked with their results.** The agent gets a
  warning after the third identical call-and-result batch and stops after the
  sixth, whether the result is a success or an error. Changing results do not
  count as a stuck loop; status/wait tools and batches you fully refused are
  exempt. See [Repeated tool calls](docs/tools.md#repeated-tool-calls).
- **For you context is saved as snapshots.** Changes to a session's open
  questions and recent News are appended to its history rather than rewriting
  an earlier request. These internal snapshots stay out of the visible chat
  and are refreshed after compaction.
- Agent instructions are aligned across owners, sessions and subagents:
  human-only approvals still require your own answer, an open question does
  not authorize consequential work, and memory is not a substitute for
  canonical project sources. Redundant tool and style guidance is removed.
- **Mirada returns** in place of Serena as an owner's animated face.

### Security

- Updated DOMPurify to 3.4.17 and `golang.org/x/net` to v0.62.0.

### Fixed

- **More stable prompt-cache prefixes.** Unchanged context inventories stay
  anchored across requests and runs. Restored sessions reuse their own saved
  MCP tool definitions while servers reconnect, withdraw them if a server
  fails, and bound the wait for a connection rather than waiting indefinitely.
- **Anthropic API-backup keep-alive** can keep the paid cache warm when
  keep-alive is enabled and the backup is admitted; it stops pinging a key
  observed to be out of credit. Results from an older sign-in/key pair no
  longer overwrite the current pair's status.
- Anthropic response messages retain the plan-quota utilization and reset
  times reported with that response. Detailed cache diagnostics are off by
  default and can be enabled with `MOA_DEBUG_CACHE=1`.
- **Subagent model choices survive switching** between **All models** and
  **Selected only** on the same device.
- An owner's session tally includes idle conversations with background jobs
  still running, without counting those jobs twice as live updates arrive.
- Restored provider continuations resume without inserting fresh For you
  context into a request that must be resubmitted unchanged.

## [0.47.0] - 2026-10-21

### Added

- **Voice calls.** Call a conversation from the phone button in its composer,
  or an owner from **Call** in its ⋯ menu. The call runs over your ChatGPT or Grok
  plan (a paid API is offered only if the plan cannot take the call, and only
  starts when you tap it); ending it leaves minutes in the conversation
  (Decided, Passed to…). Settings → Calls chooses the plan and shows
  recent usage. The Android app places and receives calls natively (moa's
  call screen with Telecom integration, lock-screen call notification, ringing
  through Firebase push with the app closed), and the iOS app rings through
  CallKit. A browser rings
  as a web notification. See [Calls](docs/serve.md#calls) and
  [Native app](docs/mobile.md#calls).
- **Owners can call you.** An owner may ask to talk (`request_call`); each
  owner has a call level, and Settings sets the hours it may call and a pause.
- **For you.** One place for what waits on you: the questions agents asked,
  a **News** section with what sessions chose to tell you, and task requests.
  Each conversation shows its own For you in its header. On the phone the
  question is pinned above the composer and answered in a sheet. Blocking
  items come first, newest first. Requests can be marked **Done** or
  **Dismissed** without leaving For you, are grouped by project, and fold
  requests older than a week separately; you can dismiss those older requests
  together after confirming.
- **`ask_user` in `moa serve` no longer blocks the agent (on by default).** It
  posts a durable question and returns at once. While your answer is pending, the
  agent may only do already-scoped, local, reversible work that does not
  depend on the answer or commit anything important; otherwise it waits.
  Your answer reaches it later as a `question_answer` event, also after a
  restart. Questions show context and have no Skip. Set
  `"ask_user_async": false` to go back to the blocking question; see
  [Configuration](docs/configuration.md) for the exact condition to roll
  back to an older binary.
- **An owner calls you about its own question that needs your tap** (such as
  an approval) if it stays unanswered for 15 minutes by default, within the
  owner's call level and hours; **Settings → Calls** sets the wait. The pin and
  For you say that it is calling, or that the call was missed. The call never
  substitutes for your tap.
- **Cache keep-alive (Anthropic plan, off by default).** While an agent waits, moa
  can resend the last request with no output so the next message finds the
  prompt cache warm. Switch it on per role (owner, session, subagent) in
  **Settings → Cache keep-alive** or with `cache_keepalive`. Settings shows today's
  ping cost and estimated saving; Usage lists each conversation's keep-alive
  separately.
- **Requests in Tasks.** What agents ask of you is now called *Requests*.
  The task list is compact, has project filters and an Agents toggle, can be
  opened for one session, and shows *Done since you last looked*. An agent closes
  its own task with a note of one to four lines (what is true now, then how it
  was checked).
- **Scheduled tasks stay visible.** Tasks groups them by project and shows
  the next run, recurrence, creator and recent runs, with Pause/Resume for
  recurring tasks and Delete on the row. For you asks whether to keep an
  agent-created recurring task after it has run at least three times.
  Agents can pause, resume or delete schedules created by their own
  conversation and withdraw their own requests when you no longer need to act.
- **Events.** The wake-on-event Inbox is renamed **Events** and has its own icon.
- **A password request is signalled.** A session waiting on a password shows a
  lock and *Needs password*, and a toast takes you to the card from any other
  session; the push also reaches sessions an owner launched.
- **`@owner` and `@session` mentions** in the composer, and a `read_session`
  tool for reading a conversation you referred to.
- Invoking a skill with `/<name>` starts a run and shows a compact skill row.
- **Dictation through your ChatGPT plan**, with fallback to a configured API key.
- **`book-tidy` skill** for cleaning the project book (it asks before
  applying), and the `book` tool warns when a file is getting large.

### Changed

- **Daybreak is a switch, not a model.** It sits under Fast in the model
  picker of each session, applies from the next request (also mid-run), is
  saved with the session and passes to compatible subagents it launches. It is
  offered only when your plan's model catalog lists a model that takes it, and
  only over the ChatGPT plan login. With it on, incompatible OpenAI models are
  shown as *No Daybreak* and cannot be selected. The `daybreak` model
  spec now means GPT-6 Sol with Daybreak; sessions saved on the retired
  `gpt-daybreak-blue-latest` alias move to it on their next request, with their
  history kept as it was.
- The browser's earlier live call is retired together with its
  `/api/voice/live/*` endpoints; calls replace it, and old transcripts still
  render.
- Push notification titles are in English.
- Android calls show the owner's name on the lock screen, or **moa** for an
  ordinary conversation, rather than its title.

### Security

- Built with Go 1.26.10 (fixes GO-2026-6809 in crypto/x509).

### Fixed

- **Anthropic API backup works with the weekly quota response's newer
  metadata.** A confirmed plan limit can fall back to the API key configured
  beside the plan instead of retrying the exhausted plan.
- **A confirmed Anthropic plan limit is remembered until its reliable reset.**
  Supported requests go straight to the API backup until then, rather than
  asking the exhausted plan first each time. After a restart, one plan request
  rediscovers the limit; replacing the sign-in or key invalidates the remembered
  limit. A backoff without a reliable reset is not remembered.
- **No API-backup notice in the chat.** The status line still shows `api`;
  saving the turn before a paid request no longer adds a conversation message.
- **Anthropic API backup uses API identity**, without the adapter's OAuth-only
  CLI identity, while preserving the history and tool encoding needed to
  continue the conversation.
- Failed saves of a Stop's question-answer fence are journalled for startup
  recovery, with a visible error.
- A run's history is read under the agent's lock, so a message appended while
  a run finishes cannot race the reads.
- Priced subagent replies and their tools are kept in the child view.
- Owners are told not to re-ask a session's question with `ask_user`.
- The mobile attention badge counts owners and their sessions.
- The phone's pinned question is clamped to two lines in WebKit, and the For you
  sheet closes when an action opens the conversation already on screen.
- Closing an own task with the default outcome is accepted.
- OpenAI Responses errors nested in a streamed response are read with their
  code and message.
- Android: calls tie their Telecom requests and hangups to the call, stale
  pushes are fenced after unpairing, and a failed call registration is redone
  without reopening the app.

## [0.46.0] - 2026-10-15

### Added

- **Passwords for one action.** `run_with_secret` runs a command in a terminal
  and types the password you enter on a card at its prompts (`sudo`, `ssh`…);
  `browser_fill_secret` fills fields of a page the agent opened. The value does
  not go to the chat, the transcript or the model, and the fill's own output is
  redacted; on the web this is best effort, since a later page snapshot taken
  while the field is still filled can show it. Every request shows the exact
  action. In the iOS app a value can be saved behind Face ID for the
  same exact action (**Settings → Saved passwords** manages them). See
  [Passwords for one action](docs/tools.md#passwords-for-one-action).
- **Android app**, with the same pairing, web UI and encrypted push as iOS,
  Back-button support and a share sheet. It is not on Google Play: install the
  signed APK attached to this release, or build it from source. See
  [Native app](docs/mobile.md).
- **Share into moa from iOS and Android.** The share sheet lists your owners and
  recent conversations, takes a note and sends only when you tap **Send**; if
  moa cannot be reached it offers **Save for later**, and on iOS a send whose
  outcome is unknown is never retried automatically. The iOS app also scans pairing
  codes with the system camera and accepts a list of allowed push relays.
- **Native push for iOS and Android** through the end-to-end encrypted relay;
  Android receives it through Firebase Cloud Messaging. The official relay
  supports both. A relay you run yourself needs its Firebase service account
  for Android (see [relay/README.md](relay/README.md)).
- **Provider sign-ins in Settings.** Sign in to Anthropic, OpenAI or Grok,
  replace an API key or switch between a subscription and a key from
  **Settings → Providers**, in the browser or from a paired phone. See
  [Provider sign-ins](docs/serve.md#provider-sign-ins).
- **One Anthropic API key beside the plan.** With both, moa uses the plan and
  falls back to the key when the plan's 5-hour or weekly limit is reached,
  flagged by `api` in the status line, and returns to the plan on its own.
  Without a key, a confirmed plan limit is a visible, cancellable wait
  (*Waiting for 5h quota* / *Waiting for weekly quota*); changing the model
  usually continues right away, except for a continuation already bound to its
  model, which needs Stop and continue.
- **`history` tool.** The agent can search, read and look around the original
  messages of its own session, including those a compaction or a trim hid from
  it. It is read-only and does not change what the model is sent. A
  `ask_user` answer now records who gave it, and the card says *Answered by
  ‹name›* when it was not you. See [History](docs/tools.md#history).
- **Rewind on your own message** goes back to just before it, keeps the reply
  that came before and returns the message, with its attachments, to the
  composer for editing. See [Rewind](docs/serve.md#rewind).
- **Tasks between owners.** An owner can give a task to another owner (with
  your permission per pair, **Can send tasks to** in Edit owner); tasks and
  requests have a thread, and the recipient closes it with Done or Can't do and
  a note. See [Tasks between owners](docs/serve.md#tasks-between-owners).
- **You can detach a session an owner launched**; it then notifies you directly.
- **Claude Haiku 5.5** (`claude-haiku-5-5`, 1M-token context), priced $0.10 /
  $0.50 per million tokens up to 100K prompt tokens and $0.50 / $2.50 above.
  The `haiku` alias still points to Haiku 4.5.
- **Multiple-choice questions** from `ask_user`: toggle several options and add
  free text.
- **A warning before a repeated error stops the run.** After the second
  identical failing batch the error says to change approach; the third stops
  the run. A batch you refused never counts. See
  [Repeated tool calls](docs/tools.md#repeated-tool-calls).
- **In-app viewer for video, audio and PDF.**
- **Tool cards show more.** `apply_patch` lists its files with `+N −M` and a
  diff each; the messages sent through `subagent`, `subagent_steer`, `sessions`
  and `tasks` are readable in full; an image returned by `read` shows as a
  thumbnail.
- **Markdown in your own messages**: code, `**bold**` and links render; the rest
  stays as typed.
- **Prompt-cache misses explained.** The Usage page counts them, adds what
  re-caching cost and names the probable cause of the latest one.
- **Tasks chip on the phone's status line** while a session has unfinished
  tasks.
- `find` also looks for `fdfind`, the name of `fd` on Debian and Ubuntu.

### Changed

- `max_budget` and a goal's budget now include the subagents a run launches or
  resumes, background ones too. The session cost total is saved and survives
  closing and reopening a conversation. A resumed subagent is priced from what
  it produced in that run, and the `-output json` `subagent_end` line can carry
  `run_cost_usd`.
- Compaction no longer blocks the run in main sessions: the summary is computed
  in the background and adopted at the next request boundary (subagents still
  compact in the foreground). If the configured `compact_model`
  fails, the summary is retried once with the session's model; your setting is
  untouched.
- Sonnet 5.5's cache-read price is $0.10 per million tokens; Opus 5.5, Sonnet
  5.5 and Haiku 5.5 cap output at 128,000 tokens.
- The device session cookie is `SameSite=Lax`.
- Built with Go 1.26.9 and `golang.org/x/net` v0.60.0.

### Fixed

- Stop and early messages: no tool starts after Stop, and a message you send
  while a tool runs is committed in order with the run's events.
- A tool call cut off by a refusal or a budget stop no longer leaves a session
  that every later request rejects; existing sessions recover.
- The permission card scrolls on short screens and keeps **Allow**, **Always**
  and **Deny** reachable under a long command.
- The password card scrolls with the conversation and confirms what was saved.
- Sol and Astra thinking levels are mapped once, so subagents, resumed sessions
  and `/handoff` no longer climb one level each time.
- Opening `@` folders in the composer no longer raises the iOS keyboard.
- Paid usage of failed partial responses and refusals now counts in the run's
  cost and budget.
- `HEAD /api/preview/target` no longer changes the preview.
- An image that failed to load in the lightbox is retried each time you open it.
- The server no longer crashes with `concurrent map iteration and map write`
  when a tool call's arguments are adjusted while the conversation is being
  read; the transcript keeps the arguments the model sent.

## [0.45.0] - 2026-10-01

### Added

- **Global tasks.** Tasks now live in a shared SQLite database instead of
  inside each session. The web UI has a Tasks view with **You**, **Backlog**
  and **Agents** groups, task dependencies ("Waits for"), a Move picker, and a
  task count in the status line. Agents use the `tasks` tool, scoped to their
  own work, and are notified of the gestures you make on their tasks. Checklists
  that older versions kept inside the session file are not imported. See
  [Tasks](docs/serve.md).
- **Scheduled and recurring tasks.** A task can run later or repeat, set from
  Tasks or from the clock next to Send. Write *When* in plain English or
  Spanish; each run is delivered to a session, to an owner, or to a new session
  created for the run. Agents can schedule too, in the timezone of the session's
  creator. If a delivery is uncertain you decide whether to run it again.
  `/schedule` is retired and its pending prompts are imported automatically.
  The task database migrates to a new schema on first start: once it has,
  an older moa binary opens Tasks read-only.
- **Close owner.** Send an owner away without deleting it: a closed owner is a
  closed session and folds into a single "N closed" row in the sidebar.
- Owners appear in the Cmd+K palette, and the sidebar search shows a ⌘K /
  Ctrl K chip.
- The **Serena** owner face.
- **Native push, server side.** A notification policy that uses real presence
  (no push while you are looking at the session, a daily cap, summaries), and
  a stateless, end-to-end encrypted relay in `relay/` for the iOS app. The
  relay is **not deployed yet**, so native push does not work end to end in
  this release.

### Changed

- Opening a session or reconnecting on a slow network is more robust: the
  initial state arrives in pieces and a slow init is kept alive while data is
  still arriving. A first open now carries the newest 50 messages instead of
  150 (about 107 KB of JSON instead of about 260 KB on the measured session);
  older ones load on scroll.
- Polling the session list uses conditional requests (ETag) and gets a
  bodyless `304` when nothing changed.
- Tapping a notification in the native app opens that session in place.

### Fixed

- **Stop.** No tool starts after Stop, and queued messages that Stop discards
  are restored to the composer, each once, instead of being lost. Stop no
  longer races with queued steers, and a stopped manual compaction settles
  idle.
- Compactions: a compaction summary rebuilt on reopen is no longer appended as
  a new message each time, and sessions already affected drop the repeated
  summaries. A session whose compaction cut was left dangling is recovered.
- A session header cut short is refused instead of loading as damaged data.
- Closing an owner holds up against automatic resumes, races and invalid
  requests, and the UI never lands on a closed owner.
- The Tasks header on the phone clears the status bar in the native app.
- Tasks on the phone: the Where picker is a page, and move drafts and
  session-scoped creation are preserved.
- Deleting a session settles its scheduled work first, and the delete survives
  a lost settlement.

### Security

- Rendered Markdown no longer applies CSS or loads remote images (they show as
  alt text), and the attributes it keeps are restricted per element.
- A Pulse browser session can only be minted with the durable device
  credential; the cookie is not renewed without it.
- The auth cookie is marked `Secure` when the browser arrived over TLS or
  through a loopback proxy.

## [0.44.2] - 2026-09-29

### Added

- GPT-6.1 Sol (`gpt-6.1-sol`): $2/$10 per million tokens up to 272K of input,
  $4/$15 above, with fast mode at 2x. It takes the same five thinking levels
  as Astra (`off` maps to `low`, never to `none`).

### Changed

- The `sol` alias now points to `gpt-6.1-sol`. `gpt-6-sol` stays available by
  its ID. If you use `subagent_allowed_models`, add `gpt-6.1-sol` or subagents
  asked for `sol` are refused.

## [0.44.1] - 2026-09-29

### Fixed

- Opening a large session in the web UI no longer copies its whole history to
  send the latest messages: on a 42 MB session the projection drops from about
  111 MB and 40 ms to about 4 MB and 4 ms per open or reconnect.

## [0.44.0] - 2026-09-29

### Changed

- A session re-reads `AGENTS.md`, the skills index, the memory index and, for
  an owner, its book and role whenever it compacts (manually or automatically)
  or you use **Start fresh**, and rebuilds its own prompt. The cached prompt
  prefix is lost at that point anyway, so the refresh costs nothing; nothing
  changes when the files did not, and subagents it launches afterwards see the
  new files. `/reload` still refreshes every live session at once. See
  [Skills and `/reload`](docs/serve.md#skills-and-reload).

## [0.43.0] - 2026-09-29

### Added

- **MCP servers on demand.** A local MCP server (one with `command`) can set
  `lazy: true` to start only when the model first calls one of its tools, and
  `idle_timeout` (a Go duration such as `"15m"`) to close after that long
  without tool calls and reconnect on the next one. Moa caches each server's
  tool list so a lazy server's tools are advertised without starting it; use
  **Restart** in the MCP panel if a server changes its tools without a config
  change. After an idle close, the first result notes that state held by the
  old process (open browser pages, logins) is gone. Both keys are rejected on
  remote `url` servers. Servers without them behave as before. See
  [MCP servers](docs/configuration.md#mcp-servers).
- **Claude Sonnet 5.5** (`claude-sonnet-5-5`). It cannot turn thinking fully
  off: `off` sends its lowest setting, with no up-front thinking and only short
  notes between tool calls. See [Model aliases](docs/cli.md#model-aliases) and
  [Thinking levels](docs/cli.md#thinking-levels).
- **Choose the owner in the Inbox.** An event pending for a project with an
  owner offers that owner as a destination alongside its open sessions.
- **Send a subagent to the background from its card.** A running blocking
  subagent's card in the conversation offers the same action as its own view,
  without opening it.
- **More owner faces.** Six more avatar shapes and a tone (deep, dark or pale)
  bring the choices to 336, and New owner proposes a face no existing owner
  wears. Owners that never chose a face keep the one they have. See
  [The interface](docs/owners.md#the-interface).
- **Composer aurora.** While dictating or on a call, the lower half of the
  composer glows with the page's aurora colours and rises with your voice. With
  reduced motion it is a still picture.

### Changed

- The `sonnet` alias, and with it the default model of `moa` and `moa serve`,
  now points at Claude Sonnet 5.5. Claude Sonnet 5 is still available as
  `claude-sonnet-5`.
- Events sent to an owner follow the same rules as any session: with
  `autorun: true` a busy owner is steered; with `autorun: false` (the default)
  the event waits in the Inbox. Reports to an owner are still delivered only
  when it is idle. See [Event hooks](docs/automation.md#event-hooks).
- **The heartbeat is off by default.** An owner only runs it when `owner.json`
  sets `"heartbeat": { "enabled": true }`. See [Heartbeat](docs/owners.md#heartbeat).
- A toast is one line: a state word (Note, Finished, Failed, Needs you) before
  the title. **Needs you** is used only when a session asks you something; a
  failed run raises one Failed toast instead of two, and toasts that answer your
  own action never vibrate or notify.
- Sessions an owner launched no longer notify you (toast, sound, system
  notification or push); the owner hears about them through its reports. Your
  own sessions in an owner's project, and the owner's conversation, still do.
- **Stop** works while a run waits on a question or a permission approval: the
  run ends without another model call, and your next message carries the
  answer.
- Opening a conversation keeps the live panel folded, even when it has
  background work; it opens when you tap it.
- The Claude Code identity sent to Anthropic is updated to 2.1.284.

### Fixed

- Scrolling up in a conversation always leaves the live tail, with a normal
  gesture, and only reaching the bottom rejoins it; content that shrinks no
  longer shows **Latest** while you are at the bottom.
- An owner receives its reports while it waits on a subagent, a background job
  or a wait, including behind completions already queued, instead of only once
  its whole run ends.
- A subagent call that finished before the rest of its batch keeps its result
  when you open or reconnect to the session mid-batch, instead of showing as
  running forever.
- Long Anthropic conversations with many large images no longer fail for
  exceeding the request size limit: the oldest images are left out as needed.

## [0.42.0] - 2026-09-25

### Added

- **Start fresh.** When a conversation's prompt cache has expired, the composer
  says so and offers **Start fresh**: the older part of the conversation stops
  being sent to the model, without a summary and without calling a model, so
  the next message does not pay to re-cache all of it. The model keeps the same
  recent messages a compaction would keep; the transcript keeps everything and
  marks where the cut happened. It is offered only when a cut would drop
  something, once per expiry. See
  [Prompt cache expiry and Start fresh](docs/serve.md#prompt-cache-expiry-and-start-fresh).

### Changed

- The prompt-cache expiry warning is shorter and now also appears on OpenAI,
  30 minutes after the last request; on Anthropic it still follows `cache_ttl`,
  and other providers show none. It survives a reload or a restart.
- An owner's `send` to a session waiting on a question: in a session the owner
  started, it skips the question the way **Skip** does and delivers the
  message; in a session you started, it is refused and the owner is told the
  question is yours. Previously the message was queued and sat unread.

### Fixed

- A quick tool call running alongside a long wait (such as a subagent or a
  background job) shows as finished when it finishes, instead of running until
  the slowest call of its batch returns; a denied tool call ends at once.
- A tool call that finished before the rest of its batch keeps its result
  after a reconnect, so a file download card or a queued-message notice is no
  longer lost.
- The live bar no longer freezes halfway through changing its phrase, which
  could leave it saying "Reading files…" during a whole wait.
- An owner is told every time a long run stops to ask again, not only the
  first time.
- An owner's `N working` counts running sessions that have an unread result.

## [0.41.0] - 2026-09-24

### Added

- **Project owners.** An owner is a standing agent for one codebase. It keeps
  the project's book (what the project is, what was decided and why, who asks
  for what), starts and directs the sessions working on that codebase, receives
  their reports, and answers what the book already answers. Every session in the
  codebase starts with the book's index and a read-only `book` tool, and reports
  to its owner when its run ends, fails or stops to ask; a session you opened
  yourself can be detached. Owners live in the new **Owners** mode of the
  sidebar, each drawn with its own animated face, and event hooks can wake an
  owner (`owner` target). The owner and its book are
  stored under `~/.config/moa/codebases/<key>/`. See
  [Project owners](docs/owners.md).
- **Talk live.** With a plain OpenAI API key, the composer shows a phone button
  that hands the conversation in front of you to a voice delegate. The delegate
  gets the conversation as its brief, can read the owner's book and can ask the
  session up to five questions during the call. When you hang up, the minutes
  land in the composer as an unsent draft, and the call stays in the transcript
  as one block. The cost shown counts voice time only; the delegate's model is
  billed separately.
- **Sign in to remote MCP servers with OAuth.** A remote server that answers
  `401` shows **Connect** in the MCP panel. Moa follows the MCP authorization
  spec (discovery, dynamic registration, PKCE), keeps tokens in
  `mcp-oauth.json` (mode `0600`) shared by every session, renews them
  automatically, and offers **Sign out** per server. Servers that require a
  pre-registered OAuth client are not supported. The first turn of a session now
  waits for its MCP servers to be ready.
- **Change model, thinking and permissions while the agent is running.** The
  new setting applies from the next request of the run instead of waiting for
  the turn to end.
- **Context trim before compaction.** When the context crosses the compaction
  threshold, older tool outputs are first replaced by short placeholders that
  name what was elided; the summarizer runs only when that does not free enough
  room. The transcript keeps the originals and shows a line where a trim
  happened. See the change of behavior below.
- Share files into Moa from other apps when it is installed as a web app or on
  iOS; Moa asks which conversation they belong to and leaves them unsent in its
  composer.
- The artifact reader moves between the files of a conversation with arrows,
  the `←`/`→` keys or a swipe on a phone.
- Session IDs written by the agent become chips with that session's name and
  state.
- Dictation also works in agent questions and when steering a subagent.

### Changed

- **Behavior change: context trim is on by default.** Sessions that reach the
  compaction threshold now trim old tool outputs before summarizing. Set
  `"trim_disabled": true` to go straight to compaction as before.
- **Redesigned web interface.** New layout for sessions, the transcript and
  its tool ledger, permission and question cards, pickers, settings, the grid
  and the mobile app, with a live bar for delegated and background work.
- **Live Preview** opens from the conversation (the preview button on desktop,
  **+ → Live preview** on a phone), works from a paired phone without setting
  up a public proxy address, and lets you tap an element to reference it in the
  composer. `--preview-public-url` is now optional, including with
  `--preview-port`: the web UI derives the address from each browser's host,
  and the flag remains as a fallback for API clients.
- **Thinking levels per model.** Anthropic models receive the levels their
  documentation lists: `xhigh` is sent as `xhigh` effort on Opus instead of
  `max`; Fable 5.1 and Sonnet 5 gain `xhigh`, Haiku 4.5 loses it; Fable 5
  uses adaptive thinking; on models that always think (Opus 5.5, Fable 5.1)
  `off` maps to the documented default effort.
- **OpenAI fast mode** is offered and priced per model from OpenAI's table:
  2× on `gpt-6-astra`, `gpt-6-sol`, `gpt-6-luna`, `gpt-5.6-sol`,
  `gpt-5.6-terra`, `gpt-5.6-luna`, `gpt-5.4-mini` and `gpt-5.3-codex`, and
  2.5× on `gpt-5.5`. It is no longer offered on `gpt-5.4-nano` or the `-pro`
  models, and GPT-6 Sol and Luna now support it.

### Fixed

- Anthropic thinking blocks that carry only a signature are replayed in later
  requests instead of being dropped, so a turn keeps its reasoning across tool
  calls.
- OpenAI fast mode no longer charges 2.5× on models whose premium is 2×.

## [0.40.0] - 2026-09-22

### Added

- OpenAI **GPT-6 Sol** (`sol`) and **GPT-6 Luna** (`luna`), each with a
  1.05M-token context window, a 128K-token output limit, documented
  short/long-context input, output, and prompt-cache pricing, and support for
  ChatGPT/Codex OAuth.

### Changed

- OpenAI's long-context pricing threshold now includes prompt-cache writes.
  Responses reports those writes inside its input context; excluding them could
  apply short-context rates to the whole request and understate calculated cost
  for OpenAI models.

## [0.39.0] - 2026-09-22

### Added

- Anthropic **Claude Opus 5.5** is available as `opus`, with its 1M-token
  context window, 128K-token output limit, documented input/output/cache
  pricing, and compatibility with Claude Max OAuth.

## [0.38.0] - 2026-09-21

### Added

- xAI **Grok 4.7** is available as `grok`, with its 500K-token context window,
  documented input/output/cache pricing, long-context billing tiers, and
  compatibility with the SuperGrok subscription backend.

## [0.37.4] - 2026-09-10

### Fixed

- OpenAI models on a ChatGPT subscription now read their prompt cache back
  instead of rewriting it every turn. The backend groups a conversation's cache
  by a session header Moa was not sending, so each request looked like a new
  session: the whole prefix was billed as a cache write every turn, which costs
  more than not caching at all. It affects every OpenAI model over ChatGPT
  OAuth, and Daybreak Blue worst of all — it was reading nothing whatsoever.
- A model alias no longer loses its own reasoning between turns. An alias is
  answered under its target's model id — Daybreak Blue replies as GPT-5.6 Sol —
  which Moa read as a mid-session model switch: on every request it discarded
  the encrypted reasoning and the real item ids of all previous turns, a
  documented cause of stalled or empty turns.

## [0.37.3] - 2026-09-09

### Fixed

- Images returned by `read` and MCP tools now reach OpenAI, xAI, and Meta
  models instead of being silently discarded from tool results. Mixed text
  and image results preserve their order; text-only results retain their
  existing wire format and cache breakpoints. Attachment storage is unchanged.

## [0.37.2] - 2026-09-07

### Fixed

- A background `bash` job finishing or timing out while `ask_user` waits for an
  answer no longer starts a second agent run. Its completion stays with the
  existing run, avoiding the spurious `agent is already running` error and the
  session-state mismatch that could hide an active run and strand follow-up
  messages after answering or reconnecting.

## [0.37.1] - 2026-09-06

### Fixed

- Predefined `ask_user` answers stay visibly selected before submission, with a
  checkmark and accessible pressed state across mobile, desktop, and grid views.
- **Live Preview scrolling** no longer loses repeated touch movement on pages
  using smooth scrolling. Fractional movement is accumulated instead of being
  mistaken for a page boundary, and zoomed previews can reach their edges with
  ordinary scrolling.
- **Live Preview zoom and pan** keep the pinch anchor under the fingers and
  support Ctrl+wheel, trackpad pinch, Shift+wheel, and Space+drag on desktop.
  Redundant floating zoom controls and the gesture hint have been removed.
- **Live Preview navigation** has a Back action. Where the browser blocks native
  history traversal, that same click reloads the configured starting URL without
  weakening iframe protections. Disconnected pages offer **Return to app** to
  reload the configured URL after an external navigation.

## [0.37.0] - 2026-09-06

### Added

- **Mobile session actions, rearranged.** The overflow menu (`⋮`) is gone from
  the top of the conversation: **Live preview** now hangs off the composer's
  **+**, next to **Attach files**, and the **Inbox** sits in the session
  drawer's header. The count of waiting events rides on the title chip, so it
  stays visible without opening the drawer. The desktop is unchanged — **+**
  still opens the file picker directly.
- **Artifacts** keep files the agent delivers with `send_file` available from
  the conversation after a reconnect or restart. They refer to the original
  file, so opening one reads its current contents; see
  [Artifacts](docs/serve.md#files-sent-by-the-agent).
- OpenAI **GPT-6 Astra** (`astra` / `gpt-6`), with long-context pricing,
  Fast-mode billing, and its required reasoning settings.
- OpenAI **Daybreak Blue** through Moa's `daybreak` alias
  (`gpt-daybreak-blue-latest`); see [Model aliases](docs/cli.md#model-aliases).
- **Live Preview**: the web app the agent is building, inside the conversation.
  The panel renders your development server at a chosen viewport width (390,
  768, 1280 or fit to the panel), zooms and pans by pinch on touch or by
  buttons with a mouse, and shows the run as activity that floats over the app
  and dissolves, instead of a second chat permanently spending the app's pixels.
  It opens from the composer's **+** menu on mobile — full screen, because on a
  phone the app is what you came to see — from the conversation head on desktop, and
  per pane in a grid, each with its own address. In **Inspect** mode you tap an
  element and write or dictate what should change about it: the agent receives
  your sentence plus an unambiguous handle on that element (page, tag, id and
  classes, containing elements, CSS path), so "this button" stops being
  ambiguous. See [Live Preview](docs/serve.md#live-preview).
- A **Live Preview proxy** serves your own development server with the inspector
  script already injected, so Inspect works on a project you did not modify and
  on a dev server your browser cannot reach directly. It is turned on **while
  Moa is running**: the listener binds the first time you load a URL in the
  preview panel and closes when you leave it, so no restart is needed to use it
  and no extra port is open when it is not — which matters, since restarting
  `moa serve` would cut every session running under it. The one thing Moa cannot
  derive is the address your browser reaches that listener at, so the first time
  it proposes one built from the address you are already on (Moa's port plus
  one), editable and confirmed, and then remembers it in the global config;
  whether the proxy is running is never persisted. `--preview-port` /
  `--preview-public-url` still work as initial configuration. Moa manages no
  tunnels: expose that local port however you already expose Moa. Because the
  previewed app runs at the proxy's origin, it is for **your own dev servers**:
  only loopback, private and tailnet addresses are accepted, Moa itself is not a
  valid target, validated addresses are pinned at dial time, and every request
  through the listener needs a capability that only the owner-authenticated API
  issues — one that stops working as soon as the preview is turned off.
- **Wake-on-event v2**: an external system — an error tracker, a CI pipeline, a
  mail watcher — gets its own hook URL, `POST /hooks/<source>/<secret>`, and
  sends whatever body it already sends. Each source declares in config where its
  events land (a project, a specific session, or the inbox), what to do when the
  project has no open session or several, whether delivery starts a turn, and
  how many events an hour it may act on. `moa hooks add|list|rm` manages sources
  and prints the URL path once. The routing policy is snapshotted into each
  event on arrival, so reconfiguring a source cannot change what an event
  already waiting will do. See [Event hooks](docs/automation.md#event-hooks).
- An event that could not be routed automatically waits in its own **Inbox**
  surface, which now says why it is waiting (no open session, several, the
  session is busy, the source is rate-limited, or the source targets the inbox)
  and lets you read its payload before deciding. Choosing a destination is
  itself the instruction to act: a hand-routed event starts a turn regardless of
  the source's `autorun`, which governs unattended delivery only.
- **A configurable summarizer model.** The global `compact_model` setting,
  editable from the web Settings sheet, chooses the model that writes
  compaction summaries; the summarizer request shares no cached conversation
  prefix. Subagents inherit the setting. An unusable choice never breaks
  compaction: the session's model summarizes instead and the transcript records
  why.
- **Meta Model API (Muse Spark)** as a provider, through `META_API_KEY` or a
  Muse subscription login (`moa --login meta`), with the `muse` alias.
- Headless JSONL output (`-output json`) now carries usage and cost: a
  `message_usage` line per completed assistant message, `subagent_end` with the
  child's cost, and a `summary` whose `by_model` breaks the total down by
  provider, model and main/subagent role — so a benchmark or a cost ledger no
  longer has to reconstruct spending from session files.

### Changed

- Inbox events that are ignored, delivering, or routed to an unavailable
  session now open a read-only detail instead of appearing tappable without a
  response; delivering rows now show their actual state.
- A message sent from the Live Preview no longer prints its technical element
  block as text. The transcript reads that block back and paints a compact
  reference on the message's own spine — the element's visible text (or its
  accessible name, for an image or icon button), the containing card, and the
  page — with the full selector one tap away. What the agent receives is
  unchanged, and messages already in your history paint the same way.
- Attachments on your messages are grouped into a single block at the foot of
  the message, with the file count and total weight in its header. Past four
  files, three rows are shown and the rest fold behind "N more", so a message
  keeps a predictable height however much was sent.
- The open sessions in the mobile drawer and the desktop spine are now named
  **Active**, like the New results and Saved groups around them.
- A session started by an event carries the same Import mark the event block
  uses in the transcript, instead of a truncated `event:…` text badge that named
  nothing and took the title's room.
- The hook response says whether the delivery created a new event or matched one
  already stored under the same key, so a provider that retries can tell a retry
  from a new event.
- Creating a session from a pending event no longer asks which model to use: it
  takes the source's configured model and thinking, or Moa's defaults, with an
  explicit override for the rare case.

### Fixed

- The pre-compaction notice stays in the transcript. It is addressed to the
  model, but it is also the reason the model interrupts its task to write things
  down; without it, a session reopened hours later kept those actions and lost
  their cause. The compaction card also shows the time of day.
- A skill launched with `/<name>` as an isolated fork is anchored in the
  conversation, so its card survives a reload, and `background: true` now means
  only "does not block the parent" — the child's result always reaches the agent
  that has to act on it.
- Touching a control on a phone no longer leaves it looking hovered afterwards.
- A back swipe that was already settling is no longer picked up as a new
  gesture.
- The viewport width presets stay available in a narrow pane instead of being
  dropped when the preview has little room.
- A new conversation gets its automatic title from the first prompt Moa
  accepts, without waiting for the run to finish. A manual title remains
  authoritative, including when a conversation is closed and reopened.
- Deleting a conversation is no longer undone by an older session-roster
  refresh that finishes afterwards.
- A live subagent conversation shows its opening task immediately and restores
  it in the right order after reconnecting; a missed completion is reconciled
  from the saved child transcript, which retains the child's generated title.
- Astra's thinking setting is applied once when saved, and its selector and
  badges agree on the effective level, including `low` as the minimum.
  Model listings consistently advertise `astra`; `gpt-6` remains a valid alias.

## [0.36.0] - 2026-09-02

### Added

- Goals can evaluate work in another worktree when their state declares a valid,
  permitted `WORKDIR`; verification reports the directory it actually checked.

### Changed

- Goal verification uses Luna by default with a bounded multi-turn run and one
  larger retry when the first verifier exhausts its turn or time allowance. An
  exhausted verifier now pauses the goal instead of sending the maker a false
  “not satisfied” verdict.
- Goal progress recognizes commits made in any worktree of the repository, not
  only the session's initial directory.
- Fast-mode costs and goal budgets now apply the premium only when the provider
  confirms that it served the request in its fast tier; standard-speed
  fallbacks retain standard billing.
- Memory guidance now reserves memory for small, non-secret facts that are hard
  to reconstruct and have no discoverable canonical source. Rules, reusable
  workflows, executable procedures, task state, secrets and versioned project
  knowledge are directed to their appropriate artifacts instead.
- Long slash-command menus fit the viewport and scroll by touch, wheel and
  keyboard. `/goal` flag suggestions also recognize the en/em dashes produced
  by mobile keyboards and insert ordinary `--` flags.
- Bash output strips terminal control sequences and commands request plain
  output, keeping logs readable in the interface and model context.

### Fixed

- Live tool output updates render again after the WebSocket handlers were split.
- A failed automatic title generation can retry instead of leaving the session
  permanently stuck with a provisional title.
- Switching conversations on mobile remounts the transcript scroller instead
  of inheriting the previous conversation's native scroll state.

## [0.35.0] - 2026-09-01

### Added

- Fable 5.1, now the top Anthropic model, with the `fable` alias pointing at
  it. Its thinking cannot be switched off, so the selector no longer offers Off
  for it and a session that had Off selected runs at high instead of silently
  asking for something the model will not do.
- Fast mode, a per-session switch that buys a faster answer at a higher price.
  It sits under the thinking stepper — the other knob that changes what a turn
  costs, one buying depth and the other time — with the premium written under
  it, so the bill is visible at the moment of choosing. Unlike the model and
  the thinking level it can be flipped while the agent is running, which is
  exactly when the speed is worth paying for. Support is per model rather than
  per provider: on a model that cannot serve it the row stays visible but
  disabled, so the option does not seem to come and go, and switching to such a
  model turns fast off rather than re-arming a paid premium later on your
  behalf. When the account has no usage credits the provider refuses fast mode
  while ordinary quota still works, and the turn is re-sent at standard speed
  instead of failing. The status line shows the word `fast` in the same place
  and colour on phone and desktop.
- Skills can now run as an isolated subagent instead of dropping their text
  into the conversation. `context: fork` in the frontmatter starts a child
  whose task is the rendered `SKILL.md`, so a long procedure no longer costs
  the parent its context; `background: true` returns a job id and stays quiet
  when the child finishes, for work you do not want to be interrupted by; and
  `parent-transcript: snapshot` hands the child a frozen copy of the current
  conversation branch to read as evidence.
- Global skill folders may be symbolic links, so `~/.config/moa/skills/` can
  act as an activation directory while the skills themselves live in their own
  repositories — installing one is a link, removing it is deleting the link.

### Changed

- A session opens without waiting for its MCP servers. A slow handshake used to
  hold the whole session behind it; the tools now register at the next idle
  point, so the conversation is usable immediately and a server that connects
  mid-answer cannot change the tool set under a turn already in flight.
- A stream cut by a transport error retries on its own, up to twice, instead of
  leaving a half-written answer waiting for you to type "continue".
- A subagent that compacted mid-run can be resumed again. Compaction replaces
  the child's opening task with a summary, which the resume path read as a
  corrupt transcript and refused — so the long conversations, the only ones
  that compact, were exactly the ones whose work could not be recovered. That
  summary now also reaches the child's conversation as the same compaction card
  the parent shows, instead of leaving an unexplained gap where the earlier
  work should be.
- Quieter session chrome on desktop and mobile. The conversation header is a
  title again rather than a toolbar, creating a session is a plus in that
  header instead of a full-width button competing with the active row, the jump
  control shows its ⌘K shortcut so it can be discovered, sidebar and drawer
  rows are two plain lines, and the mobile status line packs MCP and token
  counts back on the right instead of leaving a hole.
- Grok is shown by its short alias in the status line, like the other models,
  instead of its full display name.
- The documentation was checked against the code: thinking levels, shortcuts,
  tool tables and the state directory no longer describe behaviour that
  changed, fast mode and MCP background start are covered, and there is a path
  for someone opening moa for the first time — what a first `serve` needs, the
  OAuth callback step and a troubleshooting section.

### Fixed

- MCP tools no longer go missing for a whole session. A server whose handshake
  finished in the moment between starting and being wired up was never
  reconciled, so its tools simply never appeared and only a restart brought
  them back.
- A partial answer rebuilt after a stream cut keeps its timestamp, so it no
  longer sorts out of place in the transcript.
- Anthropic requests announce a current client version. The API began rejecting
  the old one outright, which surfaced as sessions failing with a complaint
  that the version was too old.

## [0.34.2] - 2026-08-30

### Fixed

- A session now opens even when its provider credentials have expired. The
  default model is Anthropic, so a dead refresh token meant no session could
  be created and no existing one reopened — the request failed before the
  conversation existed. From a phone that is a lockout, with no way to switch
  provider or sign in again. The credential was never the one actually used,
  since a fresh key is requested per message, so the failure now surfaces on
  send, where the token is really needed. One-shot CLI runs still fail up
  front: they have nowhere to recover to.
- Refreshing one provider no longer overwrites another's credentials. Saving
  writes the whole credential file, but a refresh only re-read the provider it
  was refreshing, so refreshing xAI could write back a stale copy of the
  Anthropic tokens. Anthropic rotates its refresh token on every use and
  invalidates the old one immediately, which turned that stale copy into a
  forced re-login.

### Removed

- Roughly 1,250 lines of unreachable code: functions with no caller anywhere
  (including tests), the task widget mode that was stored and normalised but
  never read, a second message queue only tests ever pushed to, and an
  in-place session restoration path that nothing reached — resuming builds a
  fresh runtime instead. Two of these were parallel implementations of
  something the live code already did, which is the shape that drifts apart
  and produces bugs.

## [0.34.1] - 2026-08-30

### Fixed

- The global auto-compaction threshold now reaches sessions that were already
  open, including one mid-answer. Saving the setting only wrote it to disk, so
  agents already in memory kept the value they were built with — on a server
  that stays up for days, that meant the conversations actually in use never
  saw the change. One subagent ran to 37% of a 1M-token window without
  compacting while its threshold said 300k. A session's own explicit threshold
  still wins and is never overwritten.
- Opening a long conversation no longer stacks every past subagent card at the
  top of the transcript. Cards were restored from their own record, which
  outlives the messages the client is sent, so a card whose launch row fell
  outside the loaded window had nothing to attach to and piled up detached.
- Loading older messages no longer jumps the scroll position. The anchor could
  latch onto a block whose ID encodes its position in the transcript, and
  prepending messages renumbers those, so the view restored to whatever block
  had inherited the ID.

### Changed

- Compaction no longer pays to write its prompt into the provider cache. The
  summarizer sends a one-off request — the whole conversation flattened into a
  single message, its own system prompt, no tools — so the prefix it writes can
  never be read back, and every compaction was paying the cache-write premium
  for nothing. Both the manual and automatic paths opt out; `/handoff` keeps
  caching, because its prefix genuinely repeats.

## [0.34.0] - 2026-08-29

### Added

- A default auto-compaction threshold in Settings, under Context. Until now the
  point at which a conversation compacts could only be set one session at a
  time; the global value applies to every session that has none of its own, and
  a session that does keeps deciding for itself. Subagents follow the same
  order: the threshold of the conversation that spawned them, then the global
  default. They previously ignored both and always compacted at the model's
  window.
- The threshold is set in tokens rather than a percentage, because the same
  percentage means a different point on a 200k model than on a 1M one. A value
  the engine cannot honour is not promised: below the floor (where compaction
  would retrigger every turn) the control states the minimum up front and
  reports the value it raised yours to. A value above the model's window
  degrades to compacting at the window, so an oversized threshold never leaves
  a session uncompacted.

## [0.33.0] - 2026-08-29

### Added

- Interactive sessions now keep their prompt cache for an hour instead of five
  minutes. A conversation routinely sits idle longer than five minutes, so the
  provider's short window kept lapsing between turns and every resume rebuilt
  the whole prefix at full input price. The longer window costs more per write
  (2x input instead of 1.25x) and is still far cheaper than those rebuilds. Set
  `cache_ttl` to `"5m"` to opt back in; subagents and one-shot calls keep the
  short window, because their runs are short anyway.
- OpenAI and xAI requests now carry a stable per-conversation cache key. Both
  vendors hold cache entries on individual machines and use that key to route
  requests sharing a prefix to the same one, so traffic that overflows to
  another machine no longer misses a cache that is still valid. On xAI's
  consumer proxy, a second turn went from 0 to 3584 cached tokens, cutting that
  request's cost by 3.2x.

### Fixed

- A single oversized image no longer makes a conversation permanently
  unsendable. The read tool measured the file on disk against the provider's
  10 MB limit, but images travel base64-encoded, which adds about a third: a
  9.9 MB screenshot passed the check and then failed on every later turn,
  because history is replayed on each request. The limit now applies to the
  encoded payload, the same check covers images returned by MCP tools, and a
  history that already recorded one is repaired on replay by replacing the
  block with a note.
- Cache writes were undercharged on every provider this project uses.
  Anthropic bills a write at 1.25x input for the five-minute window but 2x for
  the one-hour window, and both were billed at the lower rate; OpenAI's
  GPT-5.6 reports cache writes in their own field, which the Responses stream
  never read, leaving those tokens in the ordinary bucket at 25% under their
  real price. Both now bill from what the provider reports, which also
  corrects `max_budget`, the session cost counter, and subagent stats.
- The cache countdown in the UI reported a warm cache after it had gone cold.
  It started at the end of a run, but the provider refreshes the window per
  request and a long run sends its last request well before it finishes.
- Responses from xAI's subscription backend showed a spurious model switch and
  no cost. That backend spells a model `grok-4.6-build` where the API spells it
  `grok-4.6` — same model, same pricing — and only one spelling was known, so
  those responses resolved to nothing.

## [0.32.0] - 2026-08-28

### Removed

- The terminal interface is gone. Moa now has two modes: the web UI and the
  headless CLI (`-p`, piped stdin). Keeping a second full frontend alive cost
  review effort and constrained the core for something nobody ran. With it go
  `--resume` and `--continue`, which existed to reach the TUI's session
  browser: a run started from the command line now always needs a prompt. The
  interactive `.mcp.json` and `.moa` trust prompts are gone too — they could
  only be answered from the terminal — but both gates still apply, and `moa
  serve` keeps its own way to grant trust.
- Plan mode is gone, in full: the mode itself, its tool restrictions, its plan
  review, and the `plan_review_model`, `plan_review_thinking`,
  `code_review_model` and `code_review_thinking` settings, which no longer do
  anything if a configuration file still carries them.

### Changed

- Streaming into a long conversation is about eight times faster. Typing while
  the model answers, with a long history on screen, cost 959 ms per frame at
  200 turns and 1047 ms at 500; it now costs 121 ms and 134 ms (measured at
  390x844 with the CPU throttled 4x). The markdown cache was smaller than the
  transcript mounted above it, so a cache meant to make long sessions cheap
  evicted itself once per streaming frame and never scored a single hit.
- The reply no longer gets copied whole on every token. Building the streamed
  answer, the text kept for a cancellation, and the snapshot a reconnect is
  served from all grew quadratically with the length of the answer.
- Starting the server is about 2.8 times faster and reads far less: the session
  roster was decoded three times over, and two of those readings threw their
  work away. Measured against 199 real sessions, 5.21s/698MB down to
  1.89s/232MB.
- Saving a session is about three times faster. Every save rewrites the whole
  history, so indenting the file cost real work on every single turn; session
  and subagent transcripts are now written compactly. Measured by re-encoding
  a real 86MB session file: 784ms indented down to 257ms compact.
- The owner's iPhone dropped every compressed WebSocket, reopening the socket
  every ~1.4s and re-hydrating the transcript continuously, so the conversation
  flickered. The underlying library emitted a compressed message as a long run
  of tiny continuation frames, a shape iOS rejects by closing the connection.
  Moa now sends one frame, keeping compression instead of trading it away.
- Opening a conversation on a phone downloaded up to 4.4 MB before the first
  paint, almost all of it subagent cards. Every section of that first frame now
  bounds itself, terminal cards carry an excerpt with the full text one tap
  away, and both the WebSocket and the large read responses are compressed
  (the roster went from 81 KB to 14 KB).
- Reconnecting no longer refetches the whole transcript. The server now dates
  the resume point, so a client that already holds the conversation is told
  what changed rather than sent everything again.
- The session drawer no longer builds every saved session before the first row
  is readable, nor re-filters the whole roster on each keystroke. Search still
  looks at everything: a match hidden behind a cap reads as data loss.

### Fixed

- A session could get stuck refusing everything the owner typed. When the
  assistant asked a question and an asynchronous subagent expired at the same
  moment, the completion opened a run of its own while the question was still
  pending, leaving the session in an error state while the agent carried on
  working; messages sent meanwhile were rejected. The completion is now
  delivered to the waiting run, and a rejected send no longer rewrites a
  session as idle when the answer arrives after the run has already moved on.
- Every subagent drew two cards, the second offering a "Conversation" button
  that led nowhere. The link between a launch and the child it started was
  dropped by the server when a client reconnected, and lost again by the client
  on a partial resume — which is exactly what runs when the phone screen wakes.
  Both sides now carry it, and a row only offers the button when it names a
  child the server can actually open.
- The auto-verify indicator could stay lit forever when the verify finished
  while the phone screen was asleep. The reconnect snapshot now carries the
  real state, clearing a stale spinner and restoring one still running.
- A stream that failed mid-answer discarded everything already on screen.
  Partial output is kept, with a visible marker for the failure, and any tool
  calls that will never run are closed.
- Failures that used to pass in silence are now reported: a session whose
  closing snapshot cannot be written is kept in memory instead of being
  discarded, a deletion that leaves private data on disk no longer claims
  success, and an `apply_patch` whose rollback could not be completed says so
  rather than implying the files were restored.
- Session files survive power loss better: the directory entry is synced after
  the file itself, which could otherwise be lost after the rename.
- Deleting a session now revokes its attachments, so a tool still in flight
  cannot recreate the index of a conversation that no longer exists.
- Reloading MCP while a session was being torn down could leave child processes
  running.
- An auto-verify started by one turn could survive into the next, because the
  handle used to cancel it was published too late.
- Two display defects in the conversation: a tool result could be applied to
  more than one call when identifiers repeated, and a subagent event queued
  before a reconnect could resurrect a job the server no longer lists.
- Deleting or reopening a session from the phone now says so when it fails,
  instead of appearing to have worked.

## [0.31.0] - 2026-08-22

### Added

- Desktop session cards now expose the same lifecycle menu as mobile: close or
  reopen a session, copy its ID, and deliberately confirm before deleting it.
- Creating a desktop session keeps its default model visible without making
  model choice a required step. Choose a different model on demand in the
  command palette, with search, pinned models, and provider groups.

### Fixed

- A newly created session no longer waits for a full session roster reload
  before opening. The confirmed create response is shown immediately, while
  stale roster requests cannot make it disappear.

## [0.30.1] - 2026-08-18

### Fixed

- Cancelling a run no longer breaks the session for good. A provider can deliver
  a complete message while Moa is draining the cancelled stream, and its tool
  calls were kept even though they were deliberately never executed; every
  provider then rejects a history where a tool call has no result, so the
  session answered nothing but HTTP 400 and switching models did not help.
  Those calls are now closed as errors, and a session already saved in that
  state repairs itself when it is loaded — nothing recorded is rewritten, only
  what was left open is closed.
- Skipping a question now takes a deliberate gesture. A pointer released over
  Skip could dismiss a question the owner never meant to answer, when the press
  had started somewhere else entirely. Keyboard and assistive activation are
  unaffected.
- Answering a question no longer leaks across runs. Clearing the pending state
  of a finished run injected empty answers into questions belonging to a newer
  one.
- Stop works when the bus and the agent disagree about who is busy. The button
  did nothing in exactly the situation that most needed it, and a message sent
  meanwhile is delivered as a steer instead of being refused.
- An agent no longer stays busy forever when a run fails while starting up. The
  cleanup that frees the run slot is installed as soon as the slot is taken, so
  the session cannot be left reporting that an agent is already running.

## [0.30.0] - 2026-08-17

### Added

- Moa talks to xAI. Grok 4.6 joins the model registry and the `grok` alias
  points at it; 4.5 stays reachable by its full ID. It shares 4.5's input and
  output rates and only charges more for cached input, which is what a long
  session mostly pays for.
- The owner can restrict which models a subagent may run under. An empty list
  keeps everything allowed, so nothing changes until you opt in; excluded models
  are hidden from the agent rather than merely refused, because a model it can
  see is a model it will keep trying. Editing the list takes effect in sessions
  that are already open. Delegating without naming a model still inherits the
  parent's, which was never the agent's choice to make.
- Images and documents no longer live inside the session file. A tool that
  produces one writes the bytes to a content-addressed store and the transcript
  keeps a small reference, rehydrated just before the provider request.
  Identical content is stored once however many sessions or subagents read it.
  A session file is rewritten whole on every save, so an inline screenshot used
  to cost its full size again on every turn that followed it. A request carrying
  a reference nobody resolved is refused before it reaches the provider: an
  empty image would make the model answer confidently about something it cannot
  see.

### Fixed

- A model alias written in the wrong case (`Sonnet`, `GROK`) resolved to nothing
  and the run silently started on the default model. Aliases now resolve
  regardless of case, and a spec close to a real one is rejected with the name
  it probably meant.
- A provider request stayed pinned in memory for as long as its stream lasted,
  so a long answer held the whole conversation twice.
- A subagent's transcript began at the moment you opened it: everything the
  child had already written was missing until the view was refetched.
- The full value of a tool call could not be read when it was long, including a
  bash command still running.
- A bash job screen could not be dismissed by swiping in from the left edge, the
  way every other pushed screen can.

## [0.29.0] - 2026-08-14

### Added

- A parent can now correct a subagent while it works. Watching a child head the
  wrong way used to leave two options: wait for work you knew was wasted, or
  cancel and start over. The new `subagent_steer` tool sends a correction that
  reaches the child between steps, keeping everything it has already done. It
  reports that the message was queued rather than that the child read it, and a
  refusal comes back with the job's real status, so "already completed" tells
  the parent to read the result instead of steering into the void. Children
  don't inherit it: they are leaf workers, not orchestrators.
- Subagent screens can be dismissed by swiping in from the left edge, the way a
  pushed screen is dismissed on a phone. Only touches starting at the edge are
  claimed, so horizontal content keeps its scroll, and a cancelled touch springs
  back instead of navigating.

### Fixed

- A queued message could destroy itself. Sending while the agent was running
  could leave the message gone from the server's queue and from the composer at
  once, with no trace in any transcript. Two defects collided: the "N queued"
  chip renders exactly where the send button was just tapped, so the click
  completing that tap was inherited by a control that did not exist when the
  gesture began — and that click cancels the queue server-side. The chip now
  requires the whole gesture to happen on it, a property of the gesture rather
  than of the clock, so no fast tap is ever penalised, while keyboard and
  assistive activation stay unconditional. The recall then restored the
  cancelled text correctly, but an ordinary send only empties the box once the
  server answers, and that late clear wiped it; a send now clears only what it
  still owns.
- A message steered into a live subagent showed nothing on screen until the
  transcript was refetched, even though it had been accepted, delivered and
  read by the child. Steers are deduplicated by id rather than by text, since
  the same words are often sent more than once on purpose.
- Steering a job that had already finished was reported as queued. Both callers
  now go through one admission point that answers with the job's status, and the
  composer keeps your text whenever the server says the message was not queued.
- The "Subagent details" sheet was unfinished: with no stylesheet at all, it
  dumped the whole task prompt as raw text under two unstyled buttons. It is now
  a shared component on both surfaces and drops the task, which is already
  readable in full in the parent's transcript. Details open from their own
  button: hanging them off the codename made the title a door with no handle.
  Session ids read as one line, truncating instead of folding, with the whole
  row as the copy target.

### Security

- Built with Go 1.25.13, which carries standard library fixes for six
  vulnerabilities reachable from our code in `net/http`, `crypto/tls`,
  `net/url`, `encoding/xml` and `encoding/asn1`.

## [0.28.0] - 2026-08-11

### Added

- `/secret` stages credentials for the agent without pasting them into the
  chat. Handing over a token or password used to mean typing it into the
  composer, where it became a user message: sent to the provider, written to
  the session file, and carried into titles, briefs, compaction and handoffs —
  and from a phone there was no alternative. `/secret` now opens a masked
  form, in the web UI and the TUI, and writes each value to a short-lived
  private file; the agent is told only the directory and the aliases, so it
  can install each credential where its client expects it. Only names are
  accepted after `/secret`, never values, and a recognised `/secret` line is
  kept out of input history and local drafts. This is not a vault: the agent's
  shell runs as the same user and can read the staged files, so printing one
  puts it in context like any other tool output — the docs state that
  boundary plainly.
- Long conversations no longer load in full. The web transcript opens on the
  recent conversation and loads older history page by page as you scroll up,
  prepending each page without moving what you were reading — exercised
  against a real sixteen-thousand-message session. Tool calls stay together
  with their results across page boundaries, and expandable cards keep their
  state while earlier history arrives.
- Opening a session with an unread result starts you at the beginning of the
  last reply instead of dropping you at its end, so you read the answer top to
  bottom rather than scrolling back to find where it began. Live sessions keep
  following their newest output as before.
- Context compaction is visible in the conversation. It used to happen
  silently between two messages; it now appears as an expandable card — the
  moment it happens and again after a reload — showing the summary carried
  forward, how large the context was, and the files the session had read or
  modified.

### Changed

- Opening and reconnecting sessions from the phone got lighter and more
  robust. Visible sessions now share one multiplexed WebSocket instead of one
  connection each, and a client that reconnects while holding a transcript it
  already trusts receives only the messages it missed rather than a full
  snapshot — falling back to the full, bounded history whenever the shortcut
  cannot be proven safe. A reconnect snapshot also no longer drops the newest
  message of the conversation.
- The unread-result tracking introduced in 0.27.0 was reworked internally
  around a single read cursor. Behaviour is the same; a browser tab left open
  across this update needs one reload.

### Fixed

- The unread dot is cleared only once you have actually been shown what it
  pointed at. Opening a flagged session on the phone could draw the transcript
  from your last visit, silently swap in the real one seconds later, and clear
  the dot on the way in — acknowledging the alert before showing its cause.
  The cached transcript now stays readable but says it is catching up until
  the authoritative history lands, and the dot survives until then. The dot
  also no longer sticks after opening a session behind a closing drawer, and
  permission and question badges now reflect the pending request itself,
  disappearing the moment it is resolved.
- A failed subagent always offers to be resumed. Previously only timeouts and
  turn-limit hits told the parent it could continue the saved job, so any
  other failure threw the child's work away; the failure message now keeps the
  underlying error and any partial output, and points at the resume. A resumed
  subagent also keeps the model and thinking level it already ran under,
  instead of silently switching to the parent's current model — explicit
  choices still win. And the task a parent delegates is labelled as coming
  from the parent in the child's transcript instead of being duplicated, and
  stays visible in finished subagents too.
- Voice gestures work over drafts again. Holding the send button records even
  when text or attachments are already present: a short tap sends them, a hold
  appends the transcript at the cursor.
- A message typed on the phone no longer vanishes when the browser cancels the
  touch mid-send, and a send the server rejects puts your text back in the
  composer — in the web UI and the TUI — rather than losing it.
- Transcript scrolling: jumping to the newest message is instant and stays
  pinned while images and expanding cards finish sizing, and a content resize
  no longer drags the view around while you are actively scrolling.

## [0.27.0] - 2026-08-06

### Added

- Sessions now tell you when a result is waiting for you. A run that finishes
  while you are looking elsewhere left no trace: the session went back to
  looking idle, indistinguishable from one you had already read. Finished work
  you have not seen now holds a mauve dot across the session list, the desktop
  spine, the pane grid and the command palette, and the mobile drawer groups it
  under **New results**. The marker lives in `moa serve`'s memory only — it is
  never written to a session file — so it survives a browser reload or
  reopening the PWA, and a restart starts you clean.
- The mobile title chip answers a different question from the rest of the UI:
  not what a session is doing, but whether something happened that you have not
  seen. A new result ripples the dot twice and then holds still, tinted by
  whatever needs you most — red for an error, yellow for a permission, mauve
  for an unread result. Opening the session silences it, while the drawer keeps
  showing the session's true state. Reduced-motion settings get a static ring
  instead.
- Titles and Pulse briefs can run on a cheaper model than the conversation
  itself. `auto_title_model` and `session_brief_model` accept `auto`, `off`, or
  an explicit model; `auto` picks the cheapest auxiliary model you have
  credentials for and degrades to `off` rather than falling back to an
  expensive one. Note that `auto` may send a short title or brief excerpt to a
  different provider than the session's own — see the configuration docs.
- A responsive component lab in the web catalogue (`?view=catalog`) renders
  real production components at real device widths, so layout decisions are
  made against the shipping components and tokens rather than a mockup. It is
  loaded lazily and is not part of the application bundle.

### Fixed

- Voice recording no longer loses audio when the phone locks. The capture
  lifecycle was a set of loose callbacks that could fire after their attempt had
  already been replaced, so a stale one could cancel a live recording, release a
  microphone another attempt was using, or insert the transcript of a recording
  you had cancelled. Capture is now an explicit state machine with per-attempt
  identity and a generation-safe microphone lease: audio recorded before the
  lock is kept, iOS resumes on unlock, and a cancelled recording never speaks.
  Transcription also no longer fails in WebKit with `Can only call Window.fetch
  on instances of Window`.
- Resuming a session that had switched models could fail every request with
  HTTP 400 `Invalid signature in thinking block`. Thinking signatures are
  validated by the provider that minted them, and a session's history keeps the
  original blocks, so replaying one to another provider was rejected. Switching
  models already stripped them from the in-memory history, which is why the
  failure only reappeared after a restart; they are now discarded when the
  request is built, so affected sessions recover on their own.
- Subagent cards show what actually happened. A terminal card was built from the
  launch acknowledgement, so an asynchronous job could present "started" as
  though it were the result, and a job's outcome landed where it was launched
  rather than where it finished. Each job now has exactly one card carrying its
  real status, result or error, placed at its completion time and restored in
  that order after a reload — cancelled shows no result, failed shows the error,
  and empty says so.
- Tapping a push notification opens the session it came from, including when
  the PWA was closed or had a stale session list.
- Web usage figures survived reloads inconsistently for OpenAI accounts, and
  Grok pricing is now the verified published rate.
- Responses-API requests no longer send a tool choice when the turn has no tools
  available.

## [0.26.0] - 2026-08-04

### Added

- xAI Grok is now a first-class provider. Authenticate with `moa auth xai` for
  Grok's consumer OAuth flow or use `XAI_API_KEY` for the developer API; Grok
  models appear in the model pickers, retain their supported thinking levels,
  and work across the TUI and web interface. Consumer OAuth usage shows its
  reported quota and credit buckets where available, while API-key accounts
  explicitly state that consumer-plan usage is unavailable.
- The web model selector can pin frequently used models. Pins are shared across
  desktop and mobile, grouped ahead of the provider catalogue, and the TUI
  mirrors the same model choices through its provider picker.

### Fixed

- Mobile/PWA controls no longer become unreachable after iOS leaves stale
  keyboard viewport state behind, and copying subagent results/errors now falls
  back safely when the platform Clipboard API rejects the gesture.
- Stopping a run no longer duplicates a queued steering message. Steering a
  parent that is waiting on `bash_wait` or `subagent_wait` wakes it immediately
  without cancelling its background job.
- Completed subagent rows retain their result inline and can reopen the full
  child conversation after a reload. Their restored identity is no longer
  guessed from the task text.
- OpenAI/Codex plan meters now follow the response-declared window duration,
  rather than assuming the primary header always represents the five-hour
  window.

## [0.25.1] - 2026-08-03

### Fixed

- The activity line no longer moves when nothing is happening. Its playful
  gerund rotated every four seconds on a timer, so copy changed on its own and
  read as progress: a stalled run and a busy one looked the same, and the line
  was liveliest exactly when it had nothing to report. A gerund now belongs to
  an episode — picked once and held until a tool actually starts or ends — so
  stillness means nothing has happened, which is the honest signal. The list
  grew from 16 to 42 verbs, and a verb is never immediately repeated, so a held
  phrase still reads as chosen rather than stuck.
- Waiting on machinery said "Working…", the emptiest word available, during the
  longest pauses there are: a wait on a subagent can run for minutes. Those
  waits now name themselves — "Waiting on a subagent", in the plural when
  several block at once — and the tools that fell through the same gap say what
  they are doing: tasks, memory, verify, the docs, and MCP servers by name.
  Machine waits read "waiting on" while a prompt for you keeps "waiting for
  you", so the two kinds of pause stay distinguishable at a glance.

## [0.25.0] - 2026-08-03

### Added

- `/handoff` continues the work in a fresh session. Long conversations end up
  carrying context that no longer earns its place, and the only ways out were
  compacting in place or starting from nothing and re-explaining the task. The
  current model writes a curated handoff, then a new session starts and runs
  with it. Model and thinking level are inherited unless `--model` or
  `--thinking` say otherwise. Available in both frontends.
- Every memory fact now declares when it stops being true. Memory accumulated
  claims that had quietly gone stale — a phase still "pending" long after it
  shipped, a version three releases behind — because nothing in a fact said
  what would end it. Deleting was never the missing piece; knowing *which* fact
  to delete was. A write now declares either `invalidate_when`, a condition
  another agent can check right now against a concrete source, or
  `durable: true` for facts that outlive the work that produced them. Staying
  silent is not an option, because a default of "permanent" is how the pile
  grew. The condition shows when a fact is read and is kept out of the
  always-injected index, so it costs no context until someone opens the fact.
  Existing facts carry no condition and read back as durable: nothing to migrate.

### Changed

- Project memory follows the git repository instead of the working directory.
  Every worktree of the same repository used to get its own store, so a fact
  learned in one branch was invisible from another and the same correction had
  to be repeated per checkout. Memory is now keyed by repository — all of its
  worktrees share it — while permissions and MCP vetoes stay per directory on
  purpose, since those are decisions about one checkout on one machine.
  Migration is one-shot and copies rather than moves, so rolling back is just
  the previous binary. Stores that cannot be attributed to a repository are
  left untouched and listed in `codebases/orphaned-memory.json`.
- The session list can group by folder, on the phone's drawer and the desktop
  spine. It is optional, lives in the `⋯` menu, and the preference is
  remembered.

### Fixed

- Searching the session list returned noise instead of results. It matched by
  subsequence — an algorithm borrowed from the command palette, where it suits
  twenty short command names. Against sentence-length titles it matched almost
  everything: with 119 sessions, "iread" returned 75 of them, because those
  five letters appear, in order, in most titles. Sessions now match whole terms
  as substrings, in any order, with diacritics folded so a Spanish keyboard
  finds "sesión" by typing "sesion". Command actions keep the fuzzy match they
  were designed around.
- A folder with dozens of sessions filled the screen, so the grouping hid the
  structure it existed to show: you scrolled past one archive to learn a second
  folder existed. A group now previews its most recent saved sessions behind a
  "show all". Open sessions are never hidden — a running or attention-needed
  session behind a disclosure is worse than a long list, and that limit would
  otherwise bury exactly the rows worth acting on.
- Group headers sat flush against their first session while sessions had gaps
  between them, and consecutive groups were separated by less space than rows
  within a single group — spacing that contradicted the hierarchy it was meant
  to express. The whitespace now goes to the boundary that carries meaning, and
  a header reads as a label rather than as another card.
- The menus in the session list can be driven from the keyboard: arrows, Home,
  End and Escape, with focus returning where it came from.

## [0.24.1] - 2026-08-02

### Fixed

- Closing the conversation you were looking at on a phone no longer drops you on
  the "no open sessions" screen while other sessions are still open. Closing
  keeps the session in the store, so the effect that re-fills the screen on a
  session count change never fired; the freed slot now goes to the next open
  session, on mobile and on the desktop tiles.
- A phone creates sessions in exactly one place. The same screen had two ways in
  — the drawer's own new-session view and the empty state, which opened the
  command palette's create step, a second chassis with its own session list and
  its own back button. Both now open the drawer. The palette keeps its create
  step on desktop, where ⌘K is its home.

## [0.24.0] - 2026-08-02

### Added

- Moa can read its own documentation. Installing it gets you a single binary and
  nothing else, so the agent answered questions about flags and config files
  from whatever it happened to remember — confidently, and sometimes wrongly.
  `docs/*.md` is now embedded at build time and served by a `moa_docs` tool, so
  you can ask for a `.moa/verify.json` or how to trigger a run from a webhook
  without cloning anything. Being embedded rather than installed alongside the
  binary means the pages always describe the version actually running.
- Verify can run another repository's checks: `/verify <dir>` in both frontends,
  `cwd` on the tool. In multi-repo work the conversation starts in one checkout
  and the real work happens in a worktree or another repo, and the only way out
  was editing `.moa/verify.json` so its commands reached across — rewriting a
  project's own definition of "correct" to work around the tool reading it. The
  target's own config is what runs, and it must pass the session's path policy.
- Answers to `ask_user` can be dictated by voice. Answering meant reaching for
  the keyboard, so on the phone the usual workaround was to cancel the prompt
  and dictate into the composer instead — which leaves the tool waiting on a
  question nobody will answer. The submit button doubles as push-to-talk with
  the composer's own gesture (hold to record, slide up to lock), Cmd+. / Alt+.
  on the web and Ctrl+R in the TUI. Speech fills the field rather than sending
  it, so an answer can be dictated in several passes and reviewed before it goes.

### Changed

- Approving a command with "always allow", or switching an MCP server off for a
  while, no longer lands in `<cwd>/.moa/config.json`. That file mixed two things
  with different owners: what a project uses belongs in the repository, but one
  person's decision on one machine was being appended to it — a click produced a
  diff nobody wanted to commit, and it followed the repository to everyone who
  cloned it. Those now go to `~/.config/moa/projects/<hash>/state.json`, the
  scheme memory already uses. Allow patterns already sitting in a project config
  keep applying: moa cannot tell a deliberate team policy from a leftover click,
  so it migrates nothing.
- A normal session no longer writes into the checkout at all, which is what made
  a shared checkout unusable: the file was created private, so whoever approved
  something first owned the directory and locked everyone else out of
  `verify.json`, skills and prompts.
- `state.json` takes a config block. Global config covers every project and
  `.moa/config.json` is committed and shared, so there was nowhere for a setting
  about how *you* work in *this* project — a turn limit you prefer here, your own
  review model. It merges after the project's own config, so it can tighten a
  limit but never relax one.
- `MOA_CONFIG_DIR` now moves all of moa's state. The variable existed but only
  some call sites honored it, producing a half-moved instance — credentials and
  attachments in the new directory, config, sessions, skills, prompts and memory
  still in the home one — which is worse than not supporting it at all, since it
  looks like it worked. An unresolvable directory now disables the feature
  instead of falling back to a relative path, which could write `auth.json` into
  whatever repository you were standing in.

### Fixed

- An installed iOS PWA no longer keeps running an interface the server replaced,
  which previously needed deleting the icon and adding it again. Assets ship
  under fixed names from an embedded filesystem with a zero modtime, so they
  were served with no validator and no cache directive at all; they now carry a
  content ETag and `Cache-Control: no-cache`. Because iOS is not guaranteed to
  revalidate, the app also compares its own build id against `/api/version` and
  reloads onto a URL the cache has no entry for, once, reporting it instead of
  looping if the stale bundle wins.
- A stale build tree left behind after a deploy no longer ships inside every
  binary. It was unreachable, but users carried it: one that got committed
  during a rebase was 732 KB, 2.2% of the binary.
- An MCP veto written by an older moa into a trusted project's config can be
  undone from the panel. It was merged in on every read, so switching the server
  on wrote to the user's state and the next session turned it off again — a
  button that reported success and changed nothing. Vetoes are imported into the
  state once, where the toggle owns them. One written by hand in the new config
  block never reached the effective policy either: it read as valid
  configuration and silently did nothing.
- Concurrent config updates are no longer lost. The read-modify-write had no
  lock, so two sessions in the same project each saved what they had read and
  the last one won — reproduced at 40 concurrent approvals, of which 2 survived.
- A nil path policy answers `IsAllowed` on the nil receiver. A typed nil wrapped
  in an interface is not `== nil`, so a check at the call site could not see it.

## [0.23.0] - 2026-08-01

### Added

- Background bash jobs can be opened from the live dock, like async subagents.
  The dock already listed them, but only agents were inspectable: reading a long
  command's output meant waiting for it to land in the transcript, and stopping
  one meant asking the agent. A bash row now opens a read-only view with the
  full command, its working directory, live output and a Stop button, on desktop
  and mobile. A job that ends while you watch it settles in place, and a
  reconnect (every phone screen sleep) no longer ejects you from it.

### Changed

- On desktop the activity now-line moved above the composer, where mobile
  already had it: what the agent is doing right now belongs next to where you
  would interrupt it, while the status strip below keeps the standing telemetry
  (context, cost, permissions, MCP, tokens). Desktop also gains the elapsed
  timer it never had.
- The activity label now trails an ellipsis while work is in flight
  ("Untangling…", "Searching the code…"). "Waiting for you" keeps none: the run
  is parked on a human, and trailing dots would claim progress that isn't
  happening.
- The model pill is a single button again. It had been split into two targets —
  the name opened the model popover, the meter cycled the thinking level in
  place — and a button nested inside what reads as one button is a confusing
  affordance, with a small target for a setting you can hit while aiming
  elsewhere. The meter goes back to being a state indicator.
- The composer's queued-image hint uses the app's own icon instead of a system
  emoji.

### Fixed

- A tool call that is still running no longer degrades to a nameless "Calling"
  when you switch to another conversation and back. A call is written to history
  only when its assistant message closes, and its result only when the tool
  ends, so a call still streaming its arguments — or a two-minute background
  command — fell in the gap between a reconnect snapshot that didn't mention it
  and events that had already been delivered. The snapshot now carries the calls
  in flight, and clients patch the existing row instead of duplicating it.
- A message queued while the agent works (a steer) keeps its image thumbnail
  when it is delivered. The attachment always reached the model, but the event
  announcing the delivery carried only the plain text, so the thumbnail vanished
  until a reload rebuilt the message from history. The TUI had the same gap and
  now shows the attachment marker too.
- Document previews and other modals are no longer painted under the composer,
  the live dock and the status line on mobile. A preview opened from a message
  rendered inside the chat subtree, where its z-index could not compete with its
  ancestors' siblings, so a shared document ended up boxed into the transcript's
  gap instead of covering the screen.

## [0.22.0] - 2026-07-31

### Changed

- Archiving is gone. Closing a session now unloads it from memory and leaves the
  conversation on disk as a saved session: still listed, still searchable, and
  resumable with nothing lost. Archiving instead hid a session from the lists,
  and the mobile drawer's search never looked at archived ones (the desktop
  palette did) — so closing a conversation from the phone could make it vanish
  with no way back. Delete remains the only destructive action, and sessions
  carrying the legacy flag come back on their own. `POST /api/sessions/{id}/archive`
  is replaced by `POST /api/sessions/{id}/close`, and the TUI drops its archive
  (`ctrl+a`) and show-archived (`ctrl+v`) bindings.
- Closing is refused with 409 while the session is still working — a run, a
  pending permission, or background subagents and bash jobs whose output the
  teardown would kill. The web client surfaces that as a toast instead of
  failing silently.

### Fixed

- An image whose extension lied about its format no longer poisons a
  conversation permanently. A GIF saved as `.png` made every later turn replay a
  tool result with a mismatched media type, which the provider rejected with a
  hard 400 — the session could only be salvaged by branching the entry away. The
  type is now read from the file's magic bytes, and a mislabelled declaration is
  corrected again on the way to the provider, which also heals histories that
  were already persisted wrong.
- The installed PWA no longer asks for microphone permission on every open. iOS
  binds the grant to the installed web app's identity, and a launch that is not
  recognised as one keeps the grant in memory only; the capability metas are back
  and the manifest now declares an explicit id so that identity survives updates.

## [0.21.1] - 2026-07-31

### Fixed

- Sending a message to a busy session no longer paints a phantom message. When
  the web client's local snapshot lagged behind (it believed the session was
  idle while the server was already running or had queued work), the message
  was drawn as a normal sent message while the server actually queued it as a
  steer — leaving a ghost that the agent seemed to ignore and that vanished on
  reload. The `/send` response now names the rail the message really landed on
  (send vs. steer) and the client adopts it as the truth, swapping its
  optimistic view to the confirmed chip (or vice versa) with attachments and
  the live token tally preserved.

## [0.21.0] - 2026-07-31

### Added

- User messages sent to a session through the API now appear live in every
  connected web client. Until now the SPA only painted its own messages with a
  local optimistic update, so a message sent from another tab or an external
  client (e.g. a voice companion steering a session) was invisible until the
  page was reloaded. A new `UserMessageAppended` bus event — emitted only once
  the message is truly part of the session history, so a reconnecting client
  can never miss it — is broadcast over the WebSocket and deduplicated by
  message ID in the frontend. Queued steers gained the same
  announce-after-append guarantee. Client-supplied message IDs are validated
  and re-minted when they would collide with anything in the session tree.

## [0.20.0] - 2026-07-31

### Added

- Moa can now be driven by other systems, not just by a person in front of it.
  A new Automation API (`docs/automation.md`) lets an external service — a CI
  job, an issue tracker webhook, a cron script — start an agent session with a
  single authenticated HTTP request and follow it to completion:
  - `POST /api/automation/runs` starts a run behind a dedicated bearer token
    (`--automation-token` / `MOA_AUTOMATION_TOKEN`); without the token the
    routes do not exist. Idempotency keys make webhook retries safe.
  - When the run finishes — or the moment it blocks on a question or a
    permission — Moa posts a signed callback (`done` / `failed` /
    `needs_input`) to the caller's URL, carrying a summary, a link to the
    session, and the pending question when there is one.
  - The caller can answer back through endpoints scoped to the sessions its
    token created: send a follow-up message, answer an `ask_user` prompt, or
    resolve a permission request. Machine permission decisions are a
    deliberate, documented handover of authority — whoever wires them up owns
    that risk.
  - A run can bring its own tools: `mcp_servers` attaches remote MCP servers
    (URL-only, never local commands) for the life of the session, so an
    integration can expose e.g. `mark_task_done` to the agent instead of
    inferring business state from run completion.
  Automation-created sessions are ordinary sessions — same runtime, same
  permissions, fully usable from the web UI and TUI — distinguished only by an
  origin tag shown in the session lists of both frontends. Integrations stay
  out of core by design: vendor-specific glue is a recipe
  (`docs/recipes/linear.md` shows a complete Linear integration in ~40 lines
  of relay), not a connector.
- MCP servers can now be remote: a `.mcp.json` entry may declare a `url`
  (streamable HTTP transport, with optional auth headers) instead of a local
  `command`. Credentials never follow cross-origin redirects, connections are
  time-bounded so a dead endpoint cannot wedge a session, and header values are
  validated against injection.

## [0.19.0] - 2026-07-31

### Added

- Installing Moa no longer means building it: a
  `curl -fsSL https://letmoa.run/install.sh | sh` one-liner and a Homebrew tap
  (`brew install e-aleixandre/tap/moa`) join the prebuilt release archives. The
  install script verifies the download's checksum, installs to `/usr/local/bin`
  or `~/.local/bin`, and never invokes `sudo`.
- `moa update` updates Moa in place: it downloads the release archive for your
  platform, verifies its SHA-256 against the release checksums, and replaces the
  binary. `moa update --check` reports what would happen without downloading
  anything. It deliberately never restarts anything — it reports the old and new
  version and leaves the restart to you — and it refuses to overwrite binaries
  owned by Homebrew or Nix, pointing at the package manager instead.
- `moa --help` now lists the subcommands (`serve`, `update`, `version`) before
  the flags, which the flag defaults alone would never mention.
- `stt_vocabulary` teaches the voice transcriber your words. Speech-to-text
  reliably mangles exactly the words you most need it to get right (proper
  nouns, project jargon: "goreleaser" heard as "go release"), so the config key
  takes a short list of correct spellings and biases transcription toward them.
  It starts empty on purpose: a vocabulary is a hint, and somebody else's terms
  would push the model to hear their words in your audio.

### Fixed

- Long sessions with many screenshots could become permanently unsendable on
  Anthropic. The API enforces a stricter 2000 px per-side image cap once a
  request carries more than 20 images, so the moment image 21 entered the live
  context, any earlier image over 2000 px (a phone screenshot, say) made every
  turn fail with a hard 400. Moa now retires the oldest images past the
  threshold, substituting a note inviting the model to read the file again if
  needed; the newest images stay at full resolution, where the strict cap does
  not apply. Retirement happens in batches so the prompt cache survives, and
  previously poisoned sessions recover on their own next turn.
- The update check queried a repository that does not exist (`ealeixandre/moa`
  instead of `e-aleixandre/moa`), so release builds could never discover a newer
  version. The same typo is fixed in the README's clone URL.

### Changed

- The Go module path is now `github.com/e-aleixandre/moa`, matching where the
  repository actually lives; the old path (no hyphen in the user name) was
  unresolvable, which among other things made `go install` impossible. The main
  package moved from `cmd/agent` to `cmd/moa` accordingly, so
  `go install github.com/e-aleixandre/moa/cmd/moa@latest` produces a binary
  named `moa`. Forks and open PRs need the same mechanical rename.

- Speech-to-text now uses `gpt-transcribe` instead of `whisper-1`: on the same
  Spanish dictation it was faster, 25% cheaper per minute, and got the technical
  vocabulary right where Whisper garbled it ("MCP" became "MSP", "goreleaser"
  became "Gore Leaser") — precisely the words you end up dictating to an agent.
  The model is now a config key (`stt_model`) rather than a constant, so trying
  another one — `gpt-4o-mini-transcribe` halves the cost, `whisper-1` goes back
  — needs no rebuild, and a project can override the global choice.

## [0.18.1] - 2026-07-30

### Changed

- The MCP panel is now a per-server dossier: the list at rest is one calm line
  per server, and opening one reveals its own detail where all three scopes are
  set together, so the scope you are changing is always next to the switch you
  are touching. It replaces the panel-wide scope selector, whose hidden mode
  reinterpreted every row at once.
  - Each scope carries a plain On/Off chip and, when another scope is what
    actually keeps a server off, the panel says so in words instead of leaving
    you to infer it from badges. The word "veto" is gone from the interface.
  - Broad (project/global) changes now confirm inline inside the panel rather
    than through a native browser dialog, which never belonged in an installed
    web app.
  - An untrusted project scope shows a locked chip with its reason instead of
    hiding the capability.
- The desktop status line now speaks the same language as the mobile one: the
  permission mode is the same quiet chip in both — its color still carries the
  safety signal — instead of a filled pill with an icon on desktop only, and
  context + cost lead the line in both densities instead of sitting on opposite
  sides. Model selection stays in the desktop header and the task/mode pills
  stay desktop-only, where the density difference is deliberate.

## [0.18.0] - 2026-07-29

### Added

- MCP servers now have a live health panel and status-line indicator in both the
  web app and the terminal UI. The status line shows how many servers are
  configured and turns red only when a server that should be running actually
  failed or exited; a deliberately disabled server is shown as a neutral
  "(N off)" note, never as an error.
- You can enable or disable individual MCP servers without editing config files,
  at three scopes: just this session (in memory, until the process restarts),
  this project, or globally. Vetoes accumulate — a server disabled globally
  stays disabled even if a narrower scope tries to re-enable it — and the UI is
  honest about it: removing one scope's override tells you when another scope
  still keeps the server off. Project-scope changes require the project's config
  to be trusted first.
  - Web: open the MCP panel from the status line, pick a scope, and toggle each
    server; broad scopes ask for confirmation.
  - Terminal: the new `/mcp` command opens a picker — `s` cycles the scope,
    space toggles the selected server, `r` restarts a running one, and
    project/global changes ask for a y/N confirmation.
- A single MCP server can be restarted in place from the panel/picker when it
  has failed, without restarting the whole session.

### Changed

- Disabling a server now takes effect as soon as the session is idle: if you
  toggle it mid-run, the preference is recorded and applied at the next quiet
  point rather than being refused. The base system prompt is rebuilt from the
  live tool set whenever servers are enabled, disabled or restarted, so the
  agent's advertised tools always match what is actually running.

### Fixed

- Enabling, disabling, restarting and reloading MCP servers are now safe under
  concurrent use: a toggle made mid-run is applied atomically the moment the
  session goes quiet (never against an in-flight run), toggles are never lost
  when they arrive as a deferred change is being applied, and a restart refuses
  to revive a server you just disabled. Server enable/disable state is also kept
  per conversation in the terminal UI, so a session-scoped change in one
  conversation no longer leaks into another.
- MCP server processes are no longer orphaned when a restart and a shutdown race
  each other; per-server lifecycle operations are now serialized.
- Restarting a single MCP server no longer times out in the UI before a slow but
  valid restart finishes, and it is refused on platforms that cannot reliably
  reap the old process tree (rather than risk orphaning it).
- On desktop, entering or leaving a subagent view now lands at the bottom of the
  transcript instead of leaving the scroll position stranded mid-conversation.

## [0.17.2] - 2026-07-29

### Fixed

- Installed as a Home Screen web app on iOS, the app now fills the whole screen
  instead of leaving a dark native band below the interface on newer iPhones
  (e.g. iPhone 17 Pro). The deprecated `black-translucent` status-bar mode was
  making iOS 26 hand the web app a short viewport; the app now takes its
  full-screen chrome from the web manifest alone.
- The mobile composer no longer stacks a fixed gap on top of the home-indicator
  safe area, so there is no extra dead strip under the status line on devices
  with a larger bottom inset.

## [0.17.1] - 2026-07-29

### Fixed

- The mobile conversation's top edge no longer shows a hard band under the status
  bar. It now dissolves with the same soft fade already used at the bottom,
  instead of a painted cover that met the transcript in a visible seam.

## [0.17.0] - 2026-07-27

### Added

- `/compact` takes an optional focus: `/compact keep everything about the phase 3
  work` tells the summarizer what to hold onto, so the thread you are about to
  continue keeps its detail instead of being flattened like everything else. It
  applies to that one compaction only — a later automatic compaction is
  unaffected — and works both immediately and when queued mid-run.

### Fixed

- The mobile conversation no longer shows a dark band under the status bar. The
  gradient that covers the top edge of the transcript still faded from the old
  near-black surface after the rest moved to the lighter one.

## [0.16.0] - 2026-07-27

### Added

- A shared image or HTML file opens readable on a phone. The preview takes the
  whole screen instead of a small centred box, and a document laid out for a
  phone is no longer rendered at desktop width and shrunk to fit — on a 390px
  viewport the preview area more than doubles. Images have their own
  pinch/pan/double-tap zoom, so enlarging one no longer means zooming the entire
  app; on a desktop, drag and ctrl+wheel do the same, plus a full-screen toggle.
- Opening a subagent shows the subagent's own figures — its context, model,
  effort, tokens and cost — instead of the parent session's, and reopening a
  finished one reads the same as while it ran.

### Fixed

- Compaction no longer summarizes over the most recent turns. When the
  conversation overflowed the summarizer's input, the stretch that fell off was
  the newest one — the part describing live work.
- Tool results reaching the summarizer keep their ending. They were cut to 500
  characters from the head, hiding the outcome of every call: the failing
  assertion, the final error, the line summing up a test run. Measured across
  12,598 real results, the summarizer saw 23.6% of what it was asked to
  summarize; it now sees 53.5%.
- The summary has an explicit size budget that scales with the context window.
  Previously its ceiling was whatever the provider defaulted to, regardless of
  how much was being summarized.
- The session checkpoint survives automatic compaction. Only manual compaction
  appended it, so an automatic one silently discarded a checkpoint the model had
  already been asked to write.
- Global memory facts reach the prompt. The index budget was consumed by project
  facts before ever reaching the globals, so standing instructions and user
  preferences were never visible to the model.
- One oversized image no longer breaks a conversation for good. Providers reject
  an image above their per-side limit outright, and since the history is replayed
  every turn the failure repeats on every later message. Such an image is now
  kept on disk instead of sent inline, and a conversation already carrying one
  becomes usable again.
- Locking the phone no longer closes the subagent you were reading: reconnecting
  dropped any subagent that had finished while the screen was off.
- The mobile conversation is a single surface from the status bar down. The
  scroll lock, the theme colour and the subagent view each used a slightly
  different background, which showed as a darker band under the clock.
- A subagent that hits its time or turn limit now tells the parent it can be
  resumed, and keeps its partial work in both cases. The limit was reachable
  without any hint that the child's transcript was still there.
- A finished subagent opens from its card again after a page reload. The
  restored card pointed at the tool-call id rather than the job, so the tap
  quietly did nothing.

### Changed

- The web UI is a single frontend served at the root. The retired one is gone,
  and with it the `/next/` path: a PWA installed from `/next/` has to be
  installed again from the root.

## [0.15.0] - 2026-07-24

### Added

- The mobile usage sheet can now set where a session compacts, as a share of the
  context window. The threshold survives a resume and is rescaled when the model
  changes, so "compact at 70%" stays 70% on a window of a different size.
- Any of your own messages can be rewound from the transcript, on mobile and
  desktop alike.
- The mobile conversation carries a title chip, and starting a session from the
  drawer offers a directory picker.

### Changed

- Mobile sheets are lighter: the session drawer, the model selector, and the
  permission flows lost chrome that the phone had no room for.

## [0.13.0] - 2026-07-23

### Added

- Mobile conversations now use a headerless, four-door status line for context and usage, model and thinking, permissions, and sessions.
- A live activity line appears above the mobile composer while the agent is working, thinking, or waiting.
- The mobile session drawer includes a global Settings handoff for notification preferences.

### Changed

- Mobile session controls now use composer-safe bottom sheets, including dedicated context, current-session, and permission flows.
- The mobile model selector keeps the current model visible and scales to larger catalogs with filtering and collapsible provider groups.

## [0.11.0] - 2026-07-21

### Added

- Redesigned the entire web UI. The conversation is now a "studio" work log:
  the user's prompt is a waypoint, the agent's work flows as a document, and
  tool calls fold into a collapsible activity ledger with a single live cursor.
- Tool calls stream live: the model's arguments (a write's content, an edit's
  diff) render as they arrive, and a running tool shows a fade-top rolling
  5-line window of its output. Tap the content to expand it to the full output
  in real time; tap again to collapse.
- Expanding a finished tool row shows its full input first (the whole command,
  path, or search pattern), a divider, then the output — so an ellipsised path
  is always recoverable.
- Live Dock: async work (background bash, async subagents) lives in a docked
  tray so it is never lost off-screen, while sync subagents stay inline. A wave
  of subagents folds into one delegation block with its own view.
- Rebuilt the model selector (thinking first, models as codename chips), a
  command palette (⌘K), a real pane grid with resize and drag & drop, and a
  non-destructive rewind timeline.
- Mobile: a phone-first layout with a swipe-to-open sessions drawer, a tappable
  model/thinking sheet, push-to-talk voice on the composer, PWA install and
  Pulse pairing, and iOS safe-area handling.
- Two-level telemetry: an at-a-glance status strip plus a Usage panel, with a
  live per-run token pulse and the session cost colored by plan usage.

### Changed

- The redesigned frontend is now the default at the root.

## [0.10.2] - 2026-07-18

### Fixed

- Keep the agent's replies in the owner-facing transcript after a session has
  compacted. They were dropped from `/api/sessions/{id}/messages`, so Pulse's
  "read the last message" could report only the owner's own turn even when the
  agent had already answered.

## [0.10.1] - 2026-07-18

### Fixed

- The new-session sheet could get stuck open with an unresponsive Close button
  (a leftover reference threw on open); its X now reliably closes it.

## [0.10.0] - 2026-07-18

### Added

- Redesigned the new-session flow: recent projects as cards (with middle-elided
  paths and duplicate-name disambiguation) plus a filesystem browser with a
  tappable breadcrumb, in one shell that reads the same framed on desktop and
  full-screen on mobile.

### Changed

- Redesigned the rewind branch picker as a conversation timeline: a rail threads
  the turns, roles show by color (no emojis), and a single "you are here" marker
  sits at the tip of the current path.
- A pending `ask_user` now surfaces as the blocked (yellow) state instead of the
  running (blue) one, so a session waiting on your answer no longer looks busy.
- Unified session attention colors to the palette: yellow for blocked/waiting,
  red for errors.

### Removed

- The "Needs attention" box (desktop layout bar and mobile overview) — each
  session's dot and border already signal its state.
- The redundant subagent badge from the chat and tile headers (the agent tray
  below already lists background jobs).

### Fixed

- A stuck subagent count that could keep a session showing as busy after an
  async job finished while a mobile pane had no live connection.

## [0.9.0] - 2026-07-17

### Added

- Pulse companion backend: device pairing, guardian WebSocket channel, Realtime
  client-secret broker, device authentication, session brief, and per-session
  conversation/message read endpoints.
- Show the running version and a discrete update notice in the TUI and web UI.
- Add a best-effort, privacy-conscious GitHub release check with an opt-out.
- Establish curated changelog and release-process conventions.

### Changed

- Moved the version indicator out of the conversation header in the web UI (kept
  in the session overview and layout bar).

## [0.8.1] - 2026-07-17

### Fixed

- Made shared HTML previews interactive while retaining their sandboxing.
- Fixed PWA share downloads so shared files are delivered correctly.
