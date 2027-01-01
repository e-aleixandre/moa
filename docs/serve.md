# Web UI

`moa serve` starts an HTTP/WebSocket server that exposes Moa in the browser.

```bash
moa serve                              # http://127.0.0.1:8080
moa serve --host 0.0.0.0 --port 8080   # expose on network
```

## Features

- Multiple concurrent sessions with per-session working directory
- Session persistence and resume
- Streaming output over WebSocket
- Permission prompts and cancel
- Subagents, MCP (see [MCP servers](#mcp-servers))
- Model and thinking reconfiguration per session, with pinned-model shortcuts and provider drill-down
- Per-session [fast mode](./cli.md#fast-mode) on the models that support it
- Queue commands and messages while the agent is working (strict send order)
- Per-session cost readout (main run + subagents)
- Account plan-usage panel when a supported subscription OAuth login is active
- Rename (`/rename <title>`), save for later and delete sessions from the [session panel](#session-panel)
- A [session list](#session-list) ordered by recency or grouped by project; the choice is saved locally
- Unread result badges on sessions whose successful run finished while you were
  away; they are held only in Moa's process memory and rise into **Needs
  attention** in the session list. Selecting a session marks the result read
  after its authoritative transcript snapshot arrives while the tab is in the
  foreground. When that completed unread result is opened, the transcript starts
  at the last reply's reading position rather than jumping to its tail; live
  sessions continue to follow their newest output. Permission and question
  badges instead reflect pending session state and disappear when the request
  is resolved.
- [Quick terminal](#quick-terminal): run a short shell task without opening a session
- [Live Preview](#live-preview): the web app the agent is building, inside the conversation, with tap-to-inspect feedback
- [Artifacts](#files-sent-by-the-agent): reopen files delivered by the agent without searching the conversation
- Multi-pane tiled layouts
- Keyboard-first navigation
- [Voice input](#voice-input), and [calls](#calls) to a conversation that leave minutes in it
- Session IDs the agent writes in its replies become chips that open that session
- Share a file or link from another app into a conversation (installed web app, and the [native iOS and Android apps](./mobile.md))
- [Rewind](#rewind): go back to any of your messages and edit it, without losing the branch you leave
- [Provider sign-ins](#provider-sign-ins) managed from Settings, also from a paired phone
- A native [iOS and Android app](./mobile.md) with push notifications and passwords saved behind Face ID on iOS
- Stage short-lived secrets for the agent without putting their values in chat
- [Project owners](./owners.md): a standing agent per codebase, shown at the top of the session list
- Pair a Pulse device by scanning a **QR code** (or manual code) from **Settings → Voice & Devices → Paired devices** or the palette's **Pair Pulse…** (`POST /api/pulse/pairings`)
- **Version indicator** in the session list's foot that links to the latest release when an update is available

## Quick terminal

Open **Quick terminal** from the sidebar or command palette. Type or dictate
what you want, for example “Which directory am I in?” Each command appears
as it starts, followed by its output when that step finishes. The terminal
starts in the server user's home directory. Closing it forgets the scrollback
and current path, but does not undo commands. It creates no session.

The planner uses the first available model in this order: `claude-haiku-5-5`,
`gpt-6.2-sol`, `muse-ember-1.0`, `grok`. Its provider may differ from your
session's. It can receive your request, current path, up to six recent entries
and excerpts of redacted output. Moa withholds truncated output and omits
standard output for recognized file readers and credential paths. Don't enter
secrets here.

The model judges `safe` by what a command would do, not by its name:

- `safe: true` runs automatically. The model is instructed to use this only
  for local reads and easily reversible local changes you explicitly requested.
- `safe: false` leaves the command for you to review, edit and **Run**. This
  includes destructive or uncertain actions, changes to external systems,
  network, services or processes, elevated privileges, credentials, and
  requests to prepare a command without running it.

This is a model decision, not a sandbox. Typing `!` before a command runs it
**directly**, without asking the planner. Dictation cannot trigger that shortcut.
A request is limited to six steps, 30 seconds per command and 80 seconds overall.

## Live Preview

When the agent is building a web interface, the thing you actually need to judge
its work is the app itself — and it usually runs on the same machine as the
agent, on a port you cannot see from a phone. Live Preview puts that development
server **inside the conversation**: the app on one side, the run on the other,
and a way to point at a concrete element and say what is wrong with it.

It is aimed at the loop this whole product exists for: the agent changes a
screen, you look at the screen, you answer *"this button"* instead of describing
from memory which button you meant.

### Opening it

Live Preview belongs to one conversation, and each conversation remembers its
own URL (stored in the browser, per session).

- **Mobile** — tap **+** in the composer and pick **Live preview**. It takes the
  whole screen: on a phone the app is the thing you came to look at.
- **Desktop** — the preview button in the conversation head. It takes over the
  conversation area, so the rest of the interface stays put.
- **In a pane grid** — each pane has its own preview button and its own preview,
  so two sessions can watch two different apps side by side.

The first time, the panel asks you to **Open your app**: type the URL of your
development server (`http://localhost:5173`, or just `localhost:5173` — a bare
`host:port` typed on a phone keyboard is accepted and prefixed with `http://`).
On Linux, the servers already listening on this machine are offered below the
field. Moa asks each one once, with a `HEAD /` that waits 0.7 seconds at most,
to leave out databases and other services that do not speak HTTP; a server that
is slow to answer stays in the list. Type the address of one that is missing.
To change the URL later,
click the address in the preview's header on desktop, or pick it from the
dock's `⋯` menu on a phone.

### Looking at the app

Four viewport widths are offered — **Phone · 390px**, **Tablet · 768px**,
**Desktop · 1280px** and **Fit to pane**. On desktop they sit in the preview's
header row, next to **Back**, the address, **Reload**, **Inspect** and close.
On a phone the app takes the whole screen once it loads, and every control
lives in a floating **dock**: close, back, a `⋯` menu (address, **Reload**, the
four widths), **Inspect** and **Write to Moa**. Drag the dock by its grip to
any edge, or tap the grip to send it to the other side; it remembers where you
left it on that device.

The first three widths render the app at that CSS width and scale it down
to whatever room the panel has, which is how you check a phone layout from a
desktop pane, or a desktop layout from a phone. **Fit** simply gives the app the
panel's own size.

- **Touch:** pinch to zoom (up to 4×), drag with two fingers to pan, and use one
  finger to scroll. Pinch to zoom back out to the original scale.
- **Mouse:** use **Ctrl+wheel** to zoom, the wheel to scroll, and **Shift+wheel**
  to scroll horizontally.
- **Trackpad:** pinch to zoom and slide with two fingers to scroll.
- **Desktop panning:** hold **Space** and drag with a mouse or trackpad. Space
  still types normally in text fields and editors; browser keyboard zoom
  shortcuts are unchanged.

Scrolling moves the app's page or list first. While zoomed, movement left over
at a scroll boundary pans the enlarged preview instead.

While the preview is open it covers the transcript, so the run is shown as a
**stream**: each thing the agent does — a tool call in the ledger's own grammar
("Editing style.css"), or a run of its prose — floats up from the bottom over
the app and dissolves. Idle, nothing at all is drawn over the app. One card does
not expire: a run parked on a question or a permission stays until you answer
it. Tapping a prose card opens the full message; **Go to chat** closes the
preview and returns to the transcript.

Use **←** (Back in preview) to go back after following a link. If the
browser blocks native history traversal for security reasons, the same click
reloads the URL you originally configured instead. This reload can discard
temporary app state. On browsers without the Navigation API, use **Reload**.

To write to the agent without leaving the app, use **Write to Moa**: the
conversation's own composer opens over the preview.

If an external page cannot load or no longer connects to Moa, choose **Return
to app** to reload the configured URL. Live Preview does not bypass external
websites' framing restrictions.

### Inspect: pointing at an element

<p align="center">
  <img
    src="./assets/serve-live-preview-inspect.png"
    alt="Live Preview on a phone with Inspect on: a button in the previewed app is highlighted and the composer opens with it as the reference"
    width="320"
  />
  <br/>
  <em>Inspect mode: tap an element in your app and write (or dictate) what should change.</em>
</p>

**Inspect** is the reason the panel exists. Turn it on and tap (or click) any
element of your app: it is outlined, and the composer opens over the app with
that element named in its head. Type what should change, or tap the microphone
and dictate it — the same [voice input](#voice-input) the conversation uses.
On desktop, **Done** in the hint ends Inspect; on a phone, tap **Inspect** in
the dock again.

**Send** posts an ordinary user message into the conversation. The agent
receives your comment plus an unambiguous handle on the element:

```text
Give this action a bit more presence.

[UI feedback · selected element in preview]
page: /pricing (http://localhost:5173/pricing)
element: button#buy.btn.btn-primary  — text: "Buy"
ancestors: main.pricing > section.pricing-grid > article.card.card--pro
selector: .card--pro .btn-primary
attrs: type="button" data-plan="pro"
```

That block is what the model needs — the page, the tag, id and classes, the
containing elements and a CSS path — not what you should have to read. In the
transcript the message paints as a short reference instead; see
[Element references and attachment skirts](#element-references-and-attachment-skirts).

### How the app gets the inspector

Inspect works through a small script that runs **inside your app** and talks to
Moa by `postMessage` only. There are two ways to get it there:

- **Let the proxy inject it** (recommended) — Moa serves your dev server through
  its own listener with the script already in the page, so you change nothing in
  your project. Nothing to enable up front: the listener is started the first
  time you load a URL in the panel (see below).
- **Add it yourself** — if you do not use the proxy, the panel loads your dev
  server URL directly in the iframe, so the script has to be part of your app.
  Copy `pkg/serve/frontend/src/components/LivePreview/inspector.js` into it and
  load it with `<script src="/inspector.js" data-moa-origin="<your moa origin>">`.

Without the script the preview still shows and reloads your app, but the panel
says **Inspect isn’t available on this page**; tap-to-inspect and touch
gestures stay unavailable until the script is there.

### The Live Preview proxy

The proxy exists so Inspect works on an app you did not modify, and so the
preview can reach a dev server that your browser cannot see directly.

**It starts and stops while Moa runs.** There is nothing to enable at startup
and no restart to pay: the listener is opened the moment you load a URL in the
preview panel, and closed again when you leave it. With no preview open Moa
holds no extra port at all. This matters because `moa serve` is long-lived —
restarting it to turn a preview on would cut every session running under it.

The browser derives the proxy address each time from the host and scheme it
uses for Moa and the configured listener port. For example, reaching Moa at
`https://dev.example.ts.net:7401` with a preview port of `7402` uses
`https://dev.example.ts.net:7402`. The default port is Moa's own port plus one;
you can set it with `--preview-port`. Only the port is remembered in your global
config (`preview` in [Configuration](./configuration.md#config-fields)), not a
browser-specific address. Running state is never remembered.

If the port is busy, activation fails and says so — Moa never reports a live
preview it did not bind. If the address is unreachable from this device, expose
that same host and port through your network ingress, then retry. If an ingress
remaps the external port, the automatic address will not work.

The listener binds `127.0.0.1`. Moa is **transport-agnostic** and never manages
tunnels: expose that port however you already expose Moa itself. The proxy
rewrites the dev server's origin to the browser's derived address, keeping links, HMR
websockets and redirects inside the app working.

`--preview-port` selects the listener port without opening it until first use.
The older `--preview-public-url` remains a fallback for API clients that do not
send their own address; the web UI always derives its address per browser.

```bash
moa serve --preview-port 7492
```

What the proxy does to the traffic:

- Injects `<script src="/__moa/inspector.js">` into HTML responses, right after
  `<head>`, unless the page already carries it.
- Strips `X-Frame-Options` and the app's own `Content-Security-Policy` (header
  and `<meta>`) so the page can be framed, and replaces it with one allowing
  only Moa's origin as a frame ancestor.
- Rewrites the dev server's origin to the public URL in HTML, CSS, JavaScript
  and JSON bodies of any size, and in `Location`, `Refresh` and `Link` headers.
- Namespaces the previewed app's cookies per target and clears them when you
  switch target, so two apps previewed in turn never see each other's state.
- Refuses service worker scripts and unregisters any the page already has, so
  a worker cannot outlive the preview or intercept a later target.
- Refuses a redirect that leaves the validated target.

Only one target is active at a time, across all browsers and paired devices.
Opening the preview on another device or changing the URL in the panel repoints
the proxy, closes the previous target's connections and issues fresh credentials.
Closing the preview goes further: the listener itself is torn down along with
every connection through it, including requests still in flight and HMR
websockets, and the credentials issued for that session stop working — turning
the preview on again mints new ones.

**Trust model — read this before pointing it anywhere.** The previewed app is
served from the proxy's origin, so it runs with whatever that origin is allowed
to do in your browser. Live Preview is for **your own development servers**, on
machines you control. Do not point it at a third-party site or an app you do not
trust.

Moa enforces the boundary it can:

- A target must resolve to a **loopback, private or tailnet (CGNAT)** address.
  Public addresses, link-local, unspecified and IPv4-mapped IPv6 targets are
  refused, as is the Tailscale metadata service.
- A target may not point back at Moa itself or at the preview listener.
- Validated addresses are pinned at dial time, so a hostname cannot be
  re-resolved to a different address between the check and the connection.
- Every request through the listener — documents, assets, websocket upgrades —
  needs a capability issued by Moa's authenticated API (including paired devices), exchanged
  once for an `HttpOnly` cookie. Publishing the preview port therefore does not
  publish an unauthenticated way into your private network.

The flags themselves are listed under
[`moa serve`](./cli.md#serve-subcommand).

### Element references and attachment skirts

<p align="center">
  <img
    src="./assets/serve-preview-reference.png"
    alt="Two messages in a transcript, each with a one-line reference to the element selected in the preview hanging off the message spine"
    width="320"
  />
  <br/>
  <em>What you pointed at, read back: the element's own words, the containing card, and the page.</em>
</p>

A message sent from the preview carries a technical block the agent needs and
you do not. In the transcript that block is not printed as text: it is read back
and painted as a **reference hanging off the message's own spine** — the
element's visible text (or its accessible name behind a tag mark, for an image
or an icon button), one disambiguator such as the containing card, and the page.
Tapping the reference opens the full selector, ancestors and attributes. What
the agent receives is unchanged, and messages already in your history paint the
same way.

Attachments on your own messages are grouped into a **skirt**: one box at the
foot of the message, with a header carrying the file count and the total weight
and one row per file. A single attachment needs no header. Past four, three rows
are shown and the rest fold behind **N more**, so a message keeps a predictable
height however much was sent. Image rows still open the lightbox, other rows
still download, and a file this device cannot reach stays as a non-interactive
row.

<p align="center">
  <img
    src="./assets/serve-attachment-skirt.png"
    alt="Two messages with attachment skirts: one listing three files, one folding five of eight behind a 'more' row"
    width="320"
  />
  <br/>
  <em>Attachments as the foot of the message: count, total weight, and a fold past four files.</em>
</p>

## Keyboard shortcuts

| Shortcut | Action |
|----------|--------|
| `⌘K` / `Ctrl+K` | Open session palette |
| `⌘G` / `Ctrl+G` | Open the pane grid (desktop) |
| `⌘1..9` / `Alt+1..9` | Focus pane by number |
| `⌘.` / `Alt+.` | Start or stop dictation in the focused composer |
| `Alt+↑` | Bring the whole message queue back to the composer |
| `←` / `→` | Previous / next file in the artifact reader |
| `Esc` | Close palette / go back; in the composer, stop the run (or discard a recording) |

On non-Mac platforms the labels show `Alt` instead of `⌘`; the palette and grid
chords also accept `Ctrl`.

## Session palette

The session palette (`⌘K` / `Ctrl+K`, or the search button at the top of the session list) puts commands whose names start with your query first, followed by matching owner names and session titles. **Messages** lists conversation text across projects, newest first, including owner messages and answers to questions but not tool calls. Select a message to jump to it. Matches on a project path or model alone come last. **Show more** expands long lists. The palette also carries actions such as **Go to grid** and **Pair Pulse…**.

For **New session**, choose a recent project or enter a path. Projects show the owner's face when available. Expand the other folders under the same owner, or type a folder name to find it even when folded. **Browse** starts in your home directory on the machine running moa.

## Session list

On desktop the session list is the left column; on a phone it is a drawer you
open with the sessions button in the header or by dragging from the left edge
of the screen. The
head holds search (`⌘K`), **+** for a new session, and the two orders:

- **Recent** — **Owners** first, then **Needs attention** (a permission or
  question waiting, an error, or an unread result) and **Active**. Owners and
  Active fold with their heading; Needs attention never does.
- **By project** — one group per project with something open, its owner as the
  first row. A folded group still shows its most urgent state.

Closed owners and saved sessions are one row each: it opens a screen of its own
in the same column, with a filter. **‹**, Escape or a drag to the right go back.
[Dormant owners](./owners.md#the-interface) share the closed owners' screen. A
saved session with an open question stays in the list until you answer. In **By
project**, each group also has a row for its own saved sessions.

Each row says why a session wants you in words, not only in colour. Use a row's
menu to close or reopen it, copy its ID, or delete it. **[For you](#for-you)**
is the first row of the list, including in the phone's drawer. The foot holds
[**Events**](#events), [**Tasks**](#using-tasks-in-the-web-ui) and **Settings**
(compaction, notification sound and push, subagent models, **Providers**, paired
devices, **Saved passwords** in the iOS app, and the version under **About**). The gear shows a dot when a newer release is out.

On a phone, every panel opens as a bottom sheet: swipe it down from anywhere on
its surface, or tap the scrim, to dismiss it. A step opened from inside a sheet
opens as a page of that same sheet, with a back button, rather than a second
sheet on top.

## Session panel

Click the conversation's title (tap it on a phone) to open its panel: the name,
which you can edit in place, the folder, and rows for **Tasks** (see
[Using tasks in the web UI](#using-tasks-in-the-web-ui)), **Usage**, **MCP** and
**Artifacts**. At its foot:

- **Detach from ‹owner›** / **Reattach to ‹owner›** — on any session in a
  project that has an [owner](./owners.md), including one the owner launched. A detached session
  sends that owner no reports and is out of its reach; the choice survives a
  restart.
- **Save for later** — stops the agent; **Reopen session** picks it up again.
- **Delete session…** — click twice to confirm.

The status line under the composer opens the same places directly: the model
and thinking picker, the permission mode, MCP, and the context and cost gauge
(→ Usage). Short chips appear on it only while they apply: `fast` when
[fast mode](./cli.md#fast-mode) is on, `api` while a run is being served with
your Anthropic API key because the plan hit its limit (see [Provider
sign-ins](#provider-sign-ins)), the goal, MCP and extra-usage states, and
**tasks**: your open requests and the session's checklist progress (`0/2`),
which opens that session's tasks. On a phone the tasks chip stays visible while
the session has unfinished tasks, in its short form; it gives way only to
alarms (two on the line, or one next to the owner's face on the narrowest
screens) and never pushes the context gauge off the line.

## Mentioning owners and sessions

Type **`@`** in the composer and select a result. The menu groups **Owners →
Sessions → Files**; a path such as `@src/` narrows it to files. Use the arrow
keys to move and Enter or Tab to choose, or tap a row. Owners and sessions
appear highlighted in the composer and as chips in your sent message.

- **@owner** gives the agent an identifiable reference (name, ID and project),
  not an instruction sent to that owner. An owner may use `tasks send` to pass
  work on, under the existing directional permissions. A mention does not
  change those permissions or start a turn by itself.
- **@session** offers ordinary sessions of the **same project**, live or
  saved, not subagents. In an ordinary conversation, selecting and sending
  that reference lets its agent read the mentioned conversation with
  `read_session`. It does not grant write, send or approval access. A detached
  session can be read this way; detachment still keeps it outside its owner's
  reach. Owners use their existing `sessions read` access instead.

`read_session` returns recent messages abridged to their beginning and end;
`message_id` (or `"last"`) reads one in full, `offset` pages a long message,
and `tools: true` includes tool calls. Only sessions you explicitly selected
and sent **in this conversation** can be read. Pasting a title, an ID or a
copied mention block does not grant access. The grant survives compaction;
rewind removes grants whose messages are no longer on the active branch.
Every read rechecks the project and target: deleting or moving the referenced
session can make it unavailable. Subagents do not inherit `read_session`.

## Model and thinking

Open the model from the status line. The picker names the model you are on,
then shows **Pinned** models, **All models** grouped by provider and family, the
**Thinking** levels the current model accepts, and **Fast** where it is
supported. To change your pinned models, tap **Edit** on the Pinned heading and
tap models to pin or unpin them (inside a provider's page too); tap **Done**
when you are finished. Pins are saved in your global preferences.

## Panes

On desktop, you can split panes horizontally or vertically, switch focus by keyboard, and apply layout presets from the grid toolbar.

## Reading the transcript

- A compaction and a finished wave of subagents fold to one line; tap it to
  open the details.
- When Moa frees context by trimming old tool output instead of compacting, a
  thin line says how much it freed.
- A line marks where **Start fresh** cut the model's context; the messages
  above it stay in the transcript but are no longer sent to the model.
- Your own messages show a safe subset of Markdown: fenced and inline code
  (fenced blocks have a **Copy** button), `**bold**` and links. Italics, lists,
  headings, quotes, tables, HTML and images stay as the literal text you typed,
  and the spacing you used is kept.
- Each tool call is a row; open it for the details. `read` of an image, or any
  tool that returns a stored image, shows a thumbnail there that opens in the
  lightbox (past the fourth, a **+N** button reveals the rest; a very large
  image is a tap-to-open tile so nothing heavy is fetched unasked). If the
  image has since been removed, the lightbox says *Image unavailable*.
- `apply_patch` rows list the files they changed with `+N −M`; open one to see
  each file's diff, taken from what was really written (long patches show the
  first diffs only).
- A row for `subagent`, `subagent_steer`, `sessions` or `tasks` shows where the
  text went and its first lines; open it for the whole message, rendered as
  Markdown, with the result below it.
- Video, audio and PDF files (agent artifacts, file cards, your attachments)
  open in an in-app viewer instead of handing you to the system share sheet;
  PDFs are drawn page by page.

### Chat error reports

If a step or conversation cannot be displayed, the web app sends a diagnostic
to the same Serve instance. It logs the frontend build ID, the parent session
ID, an error class, a known row or tool kind, and up to five `app.js` line and
column pairs. Unrecognized tools are reported as `mcp` or `unknown`. No error
message, raw stack, URL, chat text, tool arguments or results are included.
The page tries each combination of build, class, kind and positions once,
up to 20 reports in total. A failed report is not retried. Across browsers,
the server logs each combination once, up to 100 distinct reports per process.

### Replies and reactions

Swipe right on a message to quote it in your reply. Long-press it on a phone
or use the menu that appears on hover on desktop. **Select text** lets you
start anywhere in the message and copy or quote just the passage you want.
You and the agent can both react with emoji. Reactions stay on the message;
the agent can acknowledge a simple notice without adding a text reply.

### Rewind

Choose **Rewind** on your message. Moa asks **Rewind here?**; a
rewind on your own message goes back to just before it, **keeps the reply that
came before**, and puts the message back in the composer with its text and
attachments so you can change it and send it again (**Rewind and edit**). It is
meant for the case where a message should not have been sent as it was, say
because the provider refused it. If the composer already holds a draft, the
message is added below it; an attachment that only exists as a file on disk
cannot come back and the toast names it. A message that was your first one
leaves the conversation empty; one you sent mid-turn returns to the last complete
reply before it, and the confirmation says so.

Nothing is deleted: rewinding starts a new branch and the one you left stays
reachable. **See all points and branches** in the confirmation opens the rewind
timeline. Search the messages, jump to an agent reply or expand a fork to
resume an earlier branch. An empty conversation links to the timeline as
**Earlier branches**.
Rewind is refused while the agent is working; stop the run first.
The REST form is `POST /api/sessions/{id}/branch` with `{"entry_id", "before"}`;
`before: true` is the edit form and answers with the message to restore.

## Prompt cache expiry and Start fresh

After the prompt cache expires, a line at the end of the conversation says
**Old tool output clears when you send** if there is enough to save. Your
next typed or voice message clears that work from the model's context
only if this offer is visible when you send. Choose **Keep it** to send everything once. The choice is shared by
your devices, survives a restart and can be undone until you send.

The composer signals a visible offer with `cold_return_visible: true` on
`/send` or the corresponding `true` form field on `/voice-send`. If the
line is offscreen, has not appeared, or the client omits the field (including
notes sent from a document), the full context stays. The server checks again
at admission. If the cache is warm again or the edit cannot be applied, the
message goes through with the existing context. Non-human wakes — events,
scheduled tasks, owner messages, session reports, bash and subagent
notifications, answers to questions, and restart notices — apply the same
cut automatically when a cold conversation starts a turn, without a prior
offer line, leaving the **Old tool output cleared** line in the transcript.
If **Keep it** is set, non-human wakes respect it without spending it; only
a human send spends it. Slash commands do not trigger this edit, and a
message arriving during a run never cuts the context of that run.

The cache window is the configured [`cache_ttl`](./configuration.md#features)
on Anthropic (1 hour by default, or 5 minutes), and 30 minutes on OpenAI.
Other providers and backends that manage their own context are unaffected.
The threshold is an estimated saving of **both 25% and $0.25** of the cold
input cost, or 25% and 30,000 tokens if the price is unknown. This works
in either context mode.

The **Usage** page of the session panel says how often the cache missed: the
number of misses, what re-caching cost over a cache read, and the latest miss
with its probable cause (idle past the provider's window, a model change, a
compaction or a context cut). On Anthropic, **effort changed** means the
request-level setting changed, not just the selector. **images** means an
additional batch of previously visible images was retired. A cause is named
only when the transcript shows it; otherwise the miss is left as unknown.

On Claude models that support per-message effort, moa keeps the initial
adaptive effort fixed and sends later changes at the next user input. A tool
result alone continues at the previous level; a steer counts as new input.
Each response records the effective level so replay and keep-alive reproduce
the same changes. Changing between adaptive levels while idle keeps the last
request warm. Switching models, turning thinking off where supported, or
using a model without this capability still uses the request-level setting.
Older sessions start recording effort on their next response; changing it
before that first response can still cause a cold write.

Images from uploads, `read` and MCP keep their originals for viewing and
downloading. Only Anthropic uses the separate, proportionally scaled copy
of new PNG and JPEG images above 2,000 pixels on either side. Other providers
receive the original. Images above 25 megapixels, failed or oversized conversions,
and missing copies after a rollback fall back to the original. Existing input
limits still apply. Anthropic requests keep up to 40
images and 28 MiB of encoded image data. When a limit is crossed, the oldest
20 are replaced by notes, or fewer if necessary to keep the newest image.
If any remaining image exceeds 2,000 pixels per side or has unknown dimensions
(for example an older attachment or an unsupported WebP), at most 20 images
are sent. Older conversations with more than 20 images can incur a one-time
cache rewrite when the batch policy changes.

Only older tool calls and results are removed from the request.
Your messages, replies, reports, events
and the recent part a compaction would keep all stay in context. Older
reasoning, superseded For you snapshots and obsolete internal compaction
notices no longer take up space. User attachments stay intact. This is not a
summary: no model runs. Where the tools ran, the model gets short pointers to
both sides of each exchange in `history`, grouped as internal notes rather
than words from either speaker. For images, `history` shows a placeholder;
read the original file again if it is still available. Questions and answers, assignments
and task receipts that might otherwise be lost are preserved. The transcript
still shows the original work, plus a line marking the change. Rewind to before
the line to restore the earlier context.

For a larger cut, type `/start-fresh` even before expiry. The model keeps
only the recent messages a compaction would keep verbatim, without a summary.
No model is called and the transcript keeps everything. If the conversation
is already short, the command tells you so and leaves it unchanged.

- A session ID written by the agent becomes a chip showing that session's name
  and state; tap it to open the session.

## Voice input

Requires `moa --login openai-transcribe`. Browser microphone access usually needs HTTPS, so it works best on localhost or behind your own HTTPS setup.

Tap the microphone (**Dictate**) to record. While it records, the strip
offers three buttons: **✕** discards the recording, **✓** stops and puts the
transcript at the cursor so you can edit it (dictate, fix a word, dictate
more), and **↑** stops and sends it straight away. With ↑ the server
transcribes and sends the message itself, queued like any other if the agent
is busy. Once the upload finishes, you can lock the phone without waiting
for transcription. `Esc`
discards a recording. `⌘.` / `Alt+.` does the same as ✓; with the focus on
the strip, `⌘↩` / `Alt+↩` does the same as ↑.

Dictation also works when steering a subagent.

Agent questions (`ask_user`) take dictation the same way: with the free answer
empty, its button is a microphone; or use the shortcut while the question is on
screen. Speech is appended
to whatever the answer already contains, so a long reply can be dictated in
several passes; dictating over a chosen option replaces it.

If it keeps mangling a name or a piece of jargon, add that word to
[`stt_vocabulary`](configuration.md#features). The model and the language hint
are configurable there too.

### Calls

Call a conversation with the phone button in its composer, or with the ☎ on an
owner's row in the sidebar. The call runs over your ChatGPT or Grok plan
(ChatGPT first, then Grok, unless **Settings › Voice & Devices › Calls** says otherwise);
Moa carries the audio, so the browser never talks to the provider.

- During the call you can ask about the session, pass it work, and answer what
  waits for you. You can answer any open ordinary question by voice, not only
  the oldest. On an owner's call the voice also sees the project's open
  sessions and past conversations, read only. A question marked
  tap-only and every permission need a tap on their own card, and a secret is
  never given by voice: the call points you to the card.
- If the plan cannot take the call, you get the reason and, when one is set up,
  a button to call with a paid API instead. Nothing paid starts without that
  tap.
- **End call** hangs up. The conversation gets the minutes — Decided, Passed to
  this session, Still open — with `transcript.md` to download. Decisions come with
  their reason and any limitation you accepted, and a question the call put to
  the session that nobody answered is listed as still open. Your draft is
  left as it was. If the call drops, the minutes say so and the transcript
  remains.
- In a browser, keep the page open and the screen on during a call; it can
  drop if the page goes to the background or the phone locks. The [native
  app](./mobile.md#calls) keeps the call going and can ring you.
- **Uses your plan** means the call runs on your ChatGPT or Grok subscription,
  not that it is free. How much of the plan's quota it uses, and whether an
  account that also has API credits is charged, is not verified: check your
  provider's usage page.
- **Settings › Voice & Devices › Calls** lists which providers are ready, the paid provider to
  offer, the model that works for the call, and what recent calls measured.
  The spend shown there is how much the session's own spend changed while the
  call was open, which includes anything else it ran.

Owners can also [ask to call you](./owners.md#calls-from-an-owner), subject to
the level you chose for each owner and your allowed call hours. A call only
gets your attention; it never authorizes a deployment, release or permission.

## Questions from the agent

In `moa serve`, **`ask_user` is asynchronous by default**, for owners and
ordinary sessions. It posts a durable question, returns a `question_id` to the
agent immediately, and leaves the conversation free to continue. The return
value is an acknowledgement, **not your answer**.

The question sits in the live bar above the composer, and in **[For
you](#for-you)** even when its conversation is not open. When it arrives, the
bar shows its text once for a few seconds, without moving the conversation or
the message box; tap the text to answer. After that the bar's button keeps an
amber count, such as *1 question*. Tap the button to unfold **Asked of you**
(questions, late runs and requests), **Scheduled**, and then the sessions,
subagents and commands in the background. **Answer** opens the question
[over the conversation](#questions-and-decisions). The agent can include
`context` explaining what is happening, why it asks and what each option
changes. Questions can offer a single choice or multiple choices, with
optional free text. Multiple picks arrive joined by `; `, followed by your
free text.

Confirming saves the answer and delivers a `<question_answer>` event tied to
the question, with its original text, when it was asked and answered, and who
answered. It reaches a working agent at a safe point; an idle or saved session
is started to receive it. Answers and open questions survive a server restart.
The model receives an up-to-date, bounded list of its open questions on each
request and can use `ask_user` action `list` for their full detail.

While waiting, the agent is instructed to continue only with work that meets
**all five** conditions:

1. It is already inside your task, without widening it or turning a draft into
   a decision.
2. It is right whichever answer you give, or is an isolated, labelled
   experiment that applies neither option.
3. It is local and fully reversible, with no important consequences before
   the reversal.
4. It commits nothing important: no product behavior, permissions, security,
   relevant persisted data, public contract, message to a third party,
   publication or deployment.
5. It starts no new spending, heavy load or data egress.

If nothing qualifies, the agent ends its turn and waits for your answer to
wake it. This is **guidance to the model**, not a server-enforced dependency
lock; an open question is never authorization. Permissions and password
requests still block the action they protect.

- Only **one open `ask_user` invocation per session** is allowed, five for a
  project owner; each can contain up to 32 questions. At the limit the agent
  must wait, withdraw one or replace it.
- A question from a session a project owner started
  [goes to that owner first](./owners.md#questions-from-its-sessions).
- Closing the question leaves it open, with what you wrote. **Dismiss** closes
  it without answering or calling the model. A question that blocks its session
  has **Skip** instead: the session goes on without your answer.
- **Stop** stops work and cancels a pending question call, but leaves the
  question open. Dismiss it too if you no longer want to answer it. A later
  answer can start work again.
- The agent can retire an obsolete question with `action: "withdraw"`,
  `question_id` and `reason`. Withdrawal is not an answer or an approval.
- Compaction and Start fresh keep open questions. Rewind invalidates those
  whose asking tool call is no longer on the active branch; returning to an
  old branch does not reopen a closed question.
- **Needs your tap** (`requires_tap`) accepts only your own tap or typed
  answer, never an owner agent, automation or voice relay. Ordinary answers
  from someone else are attributed as *Answered by ‹name›*, not as your words.

Set [`ask_user_async`](./configuration.md#features) to `false` to use the
blocking card instead. Resolve or withdraw existing asynchronous questions
and let their answers drain first; the configuration reference also gives the
conditions for returning to a binary from before asynchronous questions.

An owner's own questions can [escalate to a call](./owners.md#calls-from-an-owner).
Ordinary sessions' questions, blocking questions, permissions and `tasks ask`
requests do not automatically call you.

## Attachments

Paste at least 2,000 characters or 30 lines in the composer and Moa attaches
a `.txt` or `.md` document instead of filling the message.
Rename it or choose **Paste as text** to put the original back in the draft.
For shorter snippets, choose **+ → Paste as file**.

Attach files from the composer's **+** menu (**Attach files**) or by pasting an image. With Moa installed as a web app, you can also share a file from another app: Moa asks which conversation it belongs to and puts it in that composer, unsent. The native iOS and Android apps have their own share sheet, which can [send it straight away](./mobile.md#sharing-into-moa). How each file is handled depends on its type:

- **Images** (`jpeg/png/gif/webp`) are sent to the model natively as vision input. Large photos are downscaled in the browser before upload. The server validates the file's magic bytes against the declared type — a binary mislabeled as an image is saved to disk instead of being forwarded to the provider.
- **PDFs** are sent to the model natively as a `document` block **when the active provider supports it AND the bytes are actually a PDF** (`%PDF-` magic; Anthropic always supports documents, OpenAI on the API-key path). xAI Grok currently supports images but not native document/PDF input in Moa. If the active provider does not support native documents — the PDF exceeds the size limit, or the content isn't a real PDF — it is saved to disk as a fallback (see below) and the agent is told where to find it. Because Moa is provider-agnostic and you can switch models mid-conversation, this decision is made per message against whichever provider is active at send time; a `document` already in the history is degraded to a text note if you later switch to a provider that can't accept it.
- **Small UTF-8 text** (≤256 KiB: `.txt/.md/.csv/.json`, source code, etc.) is inlined directly into the message, wrapped in an `<attachment>` marker.
- **Everything else** (`.xlsx/.docx/.zip`, binaries, and text larger than 256 KiB) is **saved to disk** under `/tmp/moa-<uid>/<session-id>/`, and that directory is added to the session's path allowlist so the agent can process the file with its own tools (`bash`, `read`, etc.). Moa itself does not parse Office/archive formats — the agent decides how, on demand.

In the conversation history, attachments are listed at the foot of your message: image rows open full-size, and every other row downloads the stored file.

### Files sent by the agent

Ask the agent to send a file, then open its card, or use the **Artifacts** button
in the conversation header (or the Artifacts row of the session panel) to find it
again. Every file delivered through `send_file`
appears in that conversation's collection; creating or editing a file alone does
not add it. Search the collection by title or filename.

On desktop, the reader opens on the right and can expand to full screen. Each grid
pane has its own Artifacts entry, but all panes use the same drawer: opening another
pane's collection switches its contents; merely changing pane focus does not. On
mobile, tap **+** in the composer and pick **Artifacts**; the reader fills the
screen. Use Back to return and Share to download the file or open the OS share
sheet where supported.

The reader shows the file's position in the collection (`2 of 5`). Move to the
previous or next file with the arrows beside its name, the `←` / `→` keys, or a
sideways swipe on a phone.

Markdown, text, images, video, audio and PDF can be read in the viewer. HTML supports interactive
reports inside a sandboxed iframe, without access to Moa's DOM, cookies or storage.
External HTTPS resources may load automatically; the resource inspector lets you
check their domains. Keep local HTML assets inline or use externally hosted assets:
publishing an HTML file does not publish the rest of its directory. Other formats,
and files too large to preview, remain downloadable.

#### Commenting while you read

In a Markdown or HTML file you can answer as you read, without leaving it. Tap a
paragraph (a click on desktop) to comment on it, or press and hold to select
exact words. A small note opens under the document: write in it, or tap the
microphone to dictate (the same dictation as the composer). **Add** keeps the
note in a tray at the foot (**3 notes · Send 3**); tap the count to review, edit
or delete them. **Send 3** posts one message to the conversation that delivered
the file, each note with its quote and your reply; **Send now** posts just that
note and keeps you in the document. Sent notes leave a grey mark on the
document. Drafts live on the device, per file.

A paragraph that opens with a bold number and asks a question (`**P1.** Do you
want…?`) shows **Yes**, **No** and **Your call** under it; one tap is a whole
note, and **Your call** tells the agent to go with its recommendation.

In a PDF or image, tap **Mark an area to comment** and drag a box over the
part you want to comment on. The note includes a crop; a PDF note also quotes any text found
inside the box. Add, review and send these notes from the same tray as text
notes. **Cancel** leaves area-marking mode without adding a note.

Keep files you want to revisit in a stable location. Artifacts retain a reference
to the original file, **not a copy or a version**:

- References survive server restarts and closing or reopening a conversation.
- Opening or sharing reads the file's **current content**, including edits made by
  another conversation. Sending the same canonical path again updates its entry
  instead of adding a duplicate.
- Deleting a conversation removes its artifact references, not the original files
  in your project.
- If the source is moved, deleted or cleaned from temporary storage, restore it at
  the same location and retry, or ask the agent to send its new location.
- Older download links whose in-memory registrations have already been lost are
  not recovered automatically.

The `send_file` tool accepts optional `title` and `description` fields for the card
and collection. Existing `path` and `name` arguments continue to work.

### Uploaded files saved to disk are ephemeral

- They live under `/tmp/moa-<uid>/<session-id>/` and are **deleted when you delete the session**.
- They may **disappear if the server restarts** (`/tmp` is not durable). Resuming an old session does not restore them.
- "Attaching" a spreadsheet does **not** mean the model has read it — the agent must open it explicitly (e.g. via `bash`). Attached files are untrusted user data; the agent is told to treat them with care.

### Limits

- Up to **8 attachments** per message.
- **32 MB** per file; **64 MB** decoded total per message; **200 MB** on-disk per session.
- Native binary content (images, plus any natively-forwarded documents) is additionally capped at **48 MB cumulative across the session's history** (`maxSessionNativeDocBytes`), because native blocks are re-sent to the model every turn; individual images are capped at **5 MB** decoded. Content beyond the cumulative budget falls back to disk instead.
- Files that exceed the client-side cap are rejected before upload. Raising these limits would require changing the transport (currently base64-in-JSON), which is out of scope.
- The base directory can be overridden with the `MOA_ATTACHMENTS_DIR` environment variable. It defaults to `/tmp/moa-<uid>`: the directory is created `0700` and moa refuses one owned by another account, so keying it by user is what lets two accounts on the same machine both stage attachments.

## Staging secrets

An owner-authorized client can send a short-lived credential batch to
`POST /api/sessions/{id}/secrets` without putting the values in the chat:

```json
{
  "secrets": [
    {"name": "db-produccion", "value": "…"},
    {"name": "netrc", "value": "…"}
  ]
}
```

Moa writes one `0600` file per alias in a fresh `0700` directory below the
system temporary directory, then tells the agent only that directory and the
aliases. The agent installs each credential where its client expects it and
deletes the files afterwards. Batches are also removed on session close/delete
or periodically once they are at least six hours old. The response contains
only `directory` and `aliases`.

**Important boundary: this is not a vault and does not protect a secret from
the agent.** The agent's shell runs as the same Unix user and **can read the
staged files**. If it reads or prints a value, that content enters the model
context and transcript like any other tool output. Only use it with
repositories and commands you trust.

What staging does provide is narrower: the value never passes through chat
input, is never persisted in your message, and Moa itself never sends it to the
model — only the directory path and aliases.

In the web UI, use `/secret alias1 alias2` to enter a masked value
for each alias, or `/secret` to add aliases one at a time. Type **only names,
never values**, after `/secret`: values are deliberately not accepted on that
command line, and the command takes at most three aliases so a pasted value is
less likely to be read as a name — add further names in the masked form. Moa
refuses and discards every recognized `/secret` command before it can enter its
composer history, local draft, dispatch, or transcript. Your browser, terminal,
keyboard, or OS may still retain what you typed, so if you accidentally type a
value there, rotate that credential.

## Queued commands and mid-run messages

You don't have to wait for a run to finish before lining up your next move. What you type while the agent is working is handled in **strict send order** — the order you sent things is the order the agent sees them.

- **Messages** typed mid-run are *steered* onto a queue and delivered to the agent once its current step (the batch of tool calls it already asked for) finishes, so they never cut work in progress (or, if they arrive after the run ends, they start the next one). If the agent is blocked in `bash_wait` or `subagent_wait`, a message wakes that wait immediately while its background job continues. They show up at the end of the transcript as one line — `N queued · read at the next step` — with a short trace of each message.
- **Redirect now**: when what the agent is doing is wrong, press **Redirect now** on the queued line, or send with `⌘+Enter` (`Ctrl+Enter` off Mac). The whole queue is read before the agent's next tool starts: the calls it asked for but has not started are withdrawn and reported to it as not executed; a tool already running is not cancelled. The line then says `redirecting`. Automatic notices in the queue (events, schedules, reports) are never redirected. The same line, button and shortcut work in a subagent's view, on that subagent's queue.
- **Slash commands** typed mid-run are classified by what they do:
  - **Queued** (`/compact`, `/prepare-compact`, `/clear`, `/model`, `/thinking`, `/verify`, `/reload`, `/goal <objective>`) — these rewrite or reconfigure the conversation, so they can't run in the middle of a live turn. They wait in the queue (their trace shows the command) and run at the next idle point, in order relative to your messages. So `message → /compact → message` compacts *after* the first message lands and *before* the second.
  - **Instant** (`/rename`, `/permissions`, `/path`, `/tasks`, `/goal status`, `/goal stop`) — these only touch side state, so they run immediately without waiting.
    `/schedule` is retired: it only points to Tasks and the composer clock. Scheduled and recurring tasks live in the task database; on first start, pending records of the old `schedules.json` are imported as scheduled tasks for their session (one already due waits for the owner's Run or Skip) and the file is renamed `schedules.json.migrated`.
  - **Rejected** (`/start-fresh`, `/handoff`, `/undo`, `/branch`, `/back`, `/plan`) — these only make sense against a settled conversation and are rejected while the agent is working (the `reject` queue policy); stop the run first. `/handoff` also requires an empty message queue so its generated brief cannot omit queued context.
- **Attachments** can be added to a mid-run message too (**Attach files** stays available while a run is in flight); the image/file rides along with the steered message.
- **Editing the queue**: press the queued line (or `Alt+↑`) to bring your queued messages and commands back into the composer, in order — this cancels the not-yet-delivered items so you don't get both the originals and your edit. Individual items can't be edited in place. Queued images can't be brought back, so re-attach them if needed.
- **Stopping**: press **Stop** in the live bar (tap it twice to confirm) or `Esc` in the composer. Your pending messages return to the composer. Incoming items such as reports and task notices are counted separately. Neither recalling your queue nor stopping the run puts them in your draft or discards them.

`/clear` while a run is queued behind it starts a fresh conversation but keeps the items queued after it — they belong to the new conversation.

## Skills and `/reload`

A **skill** is a folder with a `SKILL.md` in `.moa/skills/<name>/` (project) or
`~/.config/moa/skills/<name>/` (global). Its first heading is the title, and a
one-line description follows it.

Global skill folders may be symbolic links. This lets
`~/.config/moa/skills/` act as an activation directory while personal and
third-party skills remain in separate repositories. The link name is the
installed skill name. Symbolic-link activation is supported only in the global
skills directory; entries directly under a project's `.moa/skills/` must be
ordinary directories. Unlike `AGENTS.md`, project skills are read only from the
session's exact CWD; Moa does not search parent directories for
`.moa/skills/`.

By default a skill is listed in the system prompt so the agent can pull it in
with `load_skill`, and you can invoke it yourself by typing `/<name>`. Arguments
land wherever you write `$ARGUMENTS`; if the file has no placeholder they are
appended at the end.

Invoking a skill without `context: fork` (`/<name> [args]`) loads it and starts a
run, as if you had sent the rendered `SKILL.md` as a message. The transcript
shows it as a compact "Skill: <name>" row (arguments beside it, content on
expand) rather than as a message from you. Like any other command that adds to
the conversation, it is refused while the session is running. A skill with `context: fork` instead starts an
isolated subagent: the rendered `SKILL.md` is the child's task, and the parent
does not inherit that body.

Optional frontmatter at the top of `SKILL.md` narrows who can invoke it and how
it runs:

```yaml
---
disable-model-invocation: true   # only you, via /<name>
user-invocable: false            # only the agent, via load_skill
context: fork                    # isolated subagent, no inherited messages
background: true                 # with fork: run async, do not block the parent
parent-transcript: snapshot      # with fork: freeze the active branch and give the child its path
---
```

`disable-model-invocation` also keeps the skill out of the system prompt
entirely, so a skill you use once a month costs nothing the rest of the time.

`background` and `parent-transcript` only apply to `context: fork`. The child
is a regular subagent: it does not get `memory`, `ask_user`, nested subagents,
or `checkpoint`, and `load_skill` will refuse another forked skill.

When the agent calls `load_skill` on a forked skill, a foreground fork blocks
and returns the child's result; a background fork returns a job id immediately
and keeps working, and the child's result reaches the parent later through the
usual subagent completion notification (`subagent_status` / `subagent_wait` /
`subagent_cancel` still work, and the dock still shows it). `background` spares
the parent the work, not the conclusion: a forked skill is an ordinary
subagent, so what it found always comes back.

`/<name>` on a forked skill always launches asynchronously so the command does
not hold the session. It is recorded in the conversation as a launch row
carrying the job id, which is what keeps the child openable after a reload and
gives the agent an antecedent for the completion that follows. Slash fork while
the session is busy is refused in this MVP.

`parent-transcript: snapshot` writes a copy of the **active** conversation
branch (not later messages, not abandoned branches) and adds that absolute path
to the child's task, with a warning to treat it as evidence rather than
instructions. The file is immutable in the sense that moa writes it once and
does not rewrite it. The copy is the full branch, including messages that
compaction already summarized for the parent model — those stay as evidence.
The child reads it with `read`. This needs a serve session tree; the CLI
errors instead of inventing a complete history.

Omitting `parent-transcript` forks without a snapshot. Requesting `snapshot`
when none can be written is an error.

If a skill is named after a built-in command, the **command wins**: a file
dropped in a skills directory cannot take over `/compact` or `/undo`. The skill
is still reachable as `/skill:<name>`, and both appear in the slash menu.

**`/reload`** re-reads `AGENTS.md`, the skill index and the memory index, and
rebuilds the system prompt of every open session — they all read the same files.
Use it after editing `AGENTS.md`: without it a session keeps the instructions it
started with, which on a long-lived session can be days old. A session saves its
system prompt and the inputs it was built from, so a restart or an update sends
the same prompt (keeping its prompt cache and thinking blocks); `/reload`,
compaction and **Start fresh** are what rebuild it.

Editing the *body* of a skill needs no reload (it is read from disk each time);
`/reload` is for the index, so a newly created or deleted skill is noticed. A
`SKILL.md` is capped at 50 KB when loaded, truncated with a notice rather than
rejected — the same contract as `read`.

The reload is silent — the agent gets the new instructions, not an announcement
about them — and a busy session applies it as soon as it settles. It reports what
changed in each session, and does nothing at all when the files are unchanged.

A session also re-reads these files, on its own and only for itself, whenever it
compacts (manually or automatically) or you use **Start fresh**: the cached
prompt prefix is lost at that point anyway, so refreshing it costs nothing.
Subagents it launches afterwards see the new files. Nothing changes if the files
did not.

## MCP servers

A session lists its configured [MCP servers](configuration.md#mcp-servers) on
the MCP page of its [session panel](#session-panel) (also reachable from the
status line), with each server's state, tool count and error, a switch to
enable or disable it, and **Restart**.

A remote server that needs sign-in shows **Connect** (**Reconnect** once a
sign-in has expired). Sign in on the page that opens; it ends on an address
that does not load — paste that address into the panel. **Sign out** forgets
the server's token. See [MCP servers](configuration.md#mcp-servers) for what is
supported.

Opening a session does **not** wait for the MCP handshake: servers connect in
the background (in parallel, with a 15-second start timeout each), so one slow
server — Playwright spawning Chromium, for example — cannot delay reopening a
saved session. Consequences worth knowing:

- The first message of a new conversation waits up to 16 seconds for servers
  still connecting, so its first turn already has their tools. A server that
  fails or is still slow does not hold the turn beyond that.
- A server's tools appear once its handshake finishes. If that lands mid-turn,
  registration is deferred to the next idle point, so the tool set never changes
  underneath a running request — the tools arrive for the following turn.
- A server that fails to start is reported as failed in the panel and simply
  contributes no tools; the session works without it.
- Disabling a server with the `project` scope is recorded in
  [your project state](configuration.md#your-project-state), not in the
  repository.

## Provider sign-ins

**Settings → Providers** shows Anthropic, OpenAI and Grok (xAI) with their
state (*Ready*, *Sign-in expired*, *API key rejected*, *Managed by environment*…)
and lets you sign in, replace an API key, or switch between a
subscription and an API key, without a terminal. The only key you can remove
here is the Anthropic key kept beside a plan sign-in; a provider's main key is
replaced, not removed. What you change applies to
every session on its next request. Switching between a subscription and an API
key says who will bill you before it replaces anything. A provider whose key
comes from an environment variable is shown but not editable here. A phone you
paired can do everything the browser can, with the same protections as the rest
of the [pairing](#security).

**Several Anthropic plan accounts.** Anthropic lists your plan sign-ins in
priority order, each with its state (available, exhausted until a time,
reconnect) and its own 5-hour and weekly usage. **Add another account** signs in
through the usual paste flow; the arrows reorder and **Remove** (confirmed)
deletes one. The first account that is not exhausted serves; when a 5-hour or
weekly limit is confirmed, the same request moves to the next, and the API key
is used only when every account is exhausted. When the account serving you is not
the first, the status line and the usage widget name it by email (or
*Account N*).

**Anthropic plan plus an API key.** Anthropic has one **API key** field beside
the subscription sign-in; saving a key does not sign you out of the plan.
With both, moa uses the plan. When the plan's 5-hour or weekly limit is
confirmed to be reached, requests go out on your API key (the status line shows
`api` while that lasts, and nothing is added to the conversation), and the next
request goes back to the plan as soon as the provider accepts it again. If the
API credits run out, the provider's error is shown as it is; moa does not hide
it behind a wait or switch your model. With only a key, the key is the main
credential, as before. Removing the key removes the fallback.

**No key to fall back on.** When a plan limit has been reached and there is
none, moa waits instead of failing: the live bar says *Waiting for 5h quota*
or *Waiting for weekly quota*, with the announced reset and next attempt when
the provider gives them. **Stop** ends the wait; changing the model
continues right away on the new one, except for a continuation already bound to
its model (after `max_tokens` or `pause_turn`), where you Stop and then
continue with the new model. A restart keeps the turn and a note about the wait
but does not resume it by itself. A subagent's own time limit pauses while it
waits.

The Providers API (`GET /api/providers` and `/status`, and `POST
/api/providers/{provider}/oauth/begin|complete|progress|cancel`, `api-key`,
`api-key/remove`, `retry-save`) answers only the owner or a paired device, and a
`POST` must come from moa's own page.

## Plan usage

The usage panel shows plan usage and reset times for OpenAI and Grok when
the provider reports them. Switching to an API key hides cached plan meters.
For xAI, plan usage is available only for `moa --login xai`: Moa reads the SuperGrok/X
consumer plan through a private consumer endpoint on a best-effort basis. This
is not a public consumer API promise and is not a billing authority. It may be
unavailable or stale if that endpoint changes or cannot be reached; failure to
read it never blocks a Grok request.

Meta plan usage is not shown at all: the only known subscription snapshot rides
the Muse key-mint response, so the panel states the credential kind instead of
polling.

`XAI_API_KEY` uses the separate, metered `api.x.ai` developer API, so its plan
usage is intentionally not shown in this panel. Moa does not publish xAI
pricing or calculate xAI run cost until that information is verified.

## Security

By default `moa serve` has **no authentication** — anyone who can reach the port controls your agents. For access beyond `127.0.0.1`, pass `--token <secret>` (or set `MOA_SERVE_TOKEN`) to require a session cookie or `?token=<secret>` on every request; visiting that URL once sets an `HttpOnly` cookie for subsequent requests. A browser that opens Moa without either gets a page that says so; the API answers `401` with `unauthorized`. The owner boundary is therefore either that token, when configured, or the operator-selected network boundary (localhost/Tailscale) when it is not. That owner can pair a revocable Pulse device. A claimed device authenticates REST and WebSocket requests with `Authorization: Moa-Device <device-id>.<secret>`; its credential is separate from the owner token and is rejected outside direct loopback unless the request uses TLS. Pairing and device credentials are not accepted in URLs.

When a normal OpenAI API key is configured for auxiliary features (the
`openai-transcribe` credential, set with `moa --login openai-transcribe`, or a
plain `OPENAI_API_KEY` / API-key `openai` credential — never OpenAI OAuth), a
paired device
may call `POST /api/pulse/realtime/client-secret` with exactly `{}` to receive a
Realtime client secret requested for 60 seconds (Moa accepts at most an additional
5 seconds for OpenAI clock/transport skew). This is a device-only route: owner cookies and
tokens cannot mint it. Moa sends only the server-controlled `gpt-realtime-2.1`
Realtime configuration to OpenAI and returns a minimal credential DTO; Pulse then talks directly to
OpenAI. Moa does not proxy, store, or log audio, SDP, conversation data, the
client secret, or the permanent API key. Revocation prevents a subsequent mint
from being delivered once it wins the device lifecycle boundary; it cannot recall
a client secret already delivered, which may remain usable until its OpenAI expiry.
The route has the same Host, CSRF,
TLS/loopback, revocation, concurrency, and rate-limit protections as other
paired-device operations.

A paired Pulse device represents the owner on Serve's **generic API**:
it can read sessions, conversations and activity and use the same generic
actions as the web client. This is deliberate: Pulse is a client of Moa, not a
separate restricted product surface. A paired device has the same administrative reach as the browser: it can create
pairings, list paired devices, revoke devices and manage [provider
sign-ins](#provider-sign-ins). It cannot use a pairing claim to turn a captured
pairing code into a new credential, and a device can be revoked at any time
from the Devices page.

Inbound automation (webhooks, cron, CI) uses a **separate** shared secret,
`--automation-token` / `MOA_AUTOMATION_TOKEN`, presented as
`Authorization: Bearer <secret>`. It only opens `POST /api/automation/runs`;
neither the owner token nor a paired device can call that route, and the
automation token grants nothing else. Without the token configured the
automation routes do not exist (404), even on localhost. See
[Automation API](automation.md).

## Attention queue and permission decisions

Permission cards show hidden characters such as zero-width spaces and
bidirectional controls as Unicode code points. Review them before approving:
the labels change how the request is displayed, not what would run.

`GET /api/attention` returns an informational, cross-session snapshot of
unresolved attention items. It describes what needs the owner's attention; it
does not define an approval or echo-confirmation protocol. For a permission
item, an owner-authorized client uses its `session_id` and `ref_id` with the
existing generic `POST /api/sessions/{id}/permission` action to decide it.

Permission items retain `risk_level`, `risk_flags`, and `verbatim` so a client
can present or read the assessed risk and exact command before making that
generic decision. They are information for the client and owner, not a
server-enforced confirmation ceremony. The attention item intentionally no
longer includes `requires_verbatim_confirm`; clients must not infer an
echo-confirmation requirement from the queue. Serve has no formal API version;
this is the current attention contract.

In the interface, the permission card sizes itself to the room that is left:
a long command scrolls inside the card, and **Allow**, **Always** and **Deny**
stay pinned at its foot, on short screens and in landscape too, with **Add
rule** and feedback inside the scrolling part.

Moa also rejects requests whose `Host` header isn't `localhost`, an IP literal, or an explicit `--allowed-hosts` entry (anti DNS-rebinding), and requires an `X-Moa-Request` header on non-GET requests (CSRF protection). None of this replaces a real network boundary: prefer localhost, Tailscale, or a reverse proxy for remote access, and use `--token` on top of it. When pairing remotely, terminate TLS at Serve or a trusted proxy; Tailscale connectivity alone does not make an HTTP request TLS to Serve.

xAI login and plan-usage support do not change this security model or expose a
new Serve authentication route.

## Without a connection

When the conversation on screen loses its connection with moa, the line above
the message box says so, and goes away by itself once it is back:

| It says | When |
|---|---|
| Nothing | For the first 4 seconds. Returning to the app or a short restart fits in them |
| **Reconnecting…** | From then on |
| **No connection** | The device itself has no network |
| **Can’t reach moa** | The device has a network, but 20 seconds have passed: check the VPN or the server |

The last two also say when the screen was last updated and offer **Reconnect**.
The counters and movement of running work stop meanwhile, because whether it
still runs is not known.

A message that gets no answer stays at the end of its conversation as **Not
sent**, with **Try again** and **Edit**. It is never sent by itself. It is kept
on that device with its attachments, for up to 30 days, also across reloads and
in every tab; if the device has no room for it, the message says so. **Try
again** cannot send it twice, even if the first try did arrive. **Edit** moves
it to your draft as a new message; if it does not fit there with what the draft
already has, it stays where it is.

## Session WebSocket resume

`GET /api/sessions/{id}/ws` sends an `init` event before live events. A client
with a retained transcript may pass `since_msg=<durable message ID>` to request
a smaller init: if that entry is still on the session's current tree path, the
init includes `delta_base` with that ID and `messages` contains only the suffix
after it. Clients append that suffix only when they still have the named base.

The server falls back to the ordinary full, bounded history snapshot when the
token is absent, stale, from another branch, removed by `/clear`, or when the
suffix itself cannot fit the reconnect history limit. A resume token is an
optimization, not an event replay cursor: clients must continue using the
normal `server_instance`, `last_seq`, and `attention_namespace` semantics from
every init. Unknown query parameters are ignored, so clients and
servers can be upgraded independently.

## Attention read cursor

Attention is tracked per session as a read cursor: **you have seen everything
through bus sequence N**. An attention-producing event whose sequence is above
that cursor keeps the session marked unread. A confirmed WebSocket `init` for a
selected session acknowledges its `last_seq` while the tab is in the foreground;
a rendered live attention event acknowledges its own sequence. A hidden tab
never acknowledges attention.

`POST /api/sessions/{id}/read` advances that cursor. It takes these query
parameters:

- `through_seq`: the bus sequence through which the client has rendered.
- `attention_namespace`: the runtime incarnation that owns that sequence.
  It is `serverInstance:incarnation`, where the incarnation increases when a
  session runtime is recreated.

The endpoint returns `204 No Content` on success, `400 Bad Request` for an
invalid or future cursor, `404 Not Found` for an unknown session, and `409
Conflict` when the namespace has been superseded. A client must obtain both
values from the current runtime rather than carrying a cursor across a session
resume.

Every WebSocket `init` includes `last_seq` and `attention_namespace`.
`last_seq` is a conservative acknowledgement boundary, not an atomic snapshot
of every field in the init: all attention effects at or below it are represented
or superseded by the snapshot. `attention_namespace` identifies the ordered
runtime incarnation for its bus sequence, preventing an old socket's sequence
from being interpreted against a recreated runtime.

The `GET /api/sessions` roster includes `unseen`, `unseen_seq`, and
`attention_namespace`. `unseen` is the current attention badge,
`unseen_seq` is the highest unread attention occurrence, and
`attention_namespace` scopes that occurrence and any read cursor to its runtime
incarnation.

## Questions and decisions

A question opened from For you or the live bar always looks the same: what is
asked, what the agent says about it and the options. Choose one, or write your
own, then **Confirm**; nothing is chosen for you. On a computer the letters
choose and `⌘↩` (`Alt+↩` off Mac) confirms. Several questions asked together are
on one page and go in one send; the button says how many are left and takes you
to the next.

From a conversation the question opens over it. Answer, dismiss or close it
and you are back at the same line, with your draft as it was. After an answer
or a dismissal, if anything else waits, the live bar says so for a few
seconds: tap **Next** to open the next question over the same conversation, or
the number to see them all in **[For you](#for-you)**. From For you a question
takes the whole screen on a phone and the side pane on a wide one, and you go
back to the list.

When a question is more than a formality, the agent can post it as a **case**:
what it checked, what follows from each option, the one it recommends, what
happens if you don't answer, and images, pages or a comparison to look at. The
material is a copy made when the question was asked.

**Ask** opens a conversation about the question without leaving it. On a phone
it slides over the question, with the options at the top: touching one takes
you back with it chosen, still to be confirmed. **‹**, `Esc` or a
swipe from the left edge take you back to the question; dragging the sheet down
closes it. Where there is room it stands beside the question instead. There,
no shortcut answers the question.

What you have written and not sent, there or as your answer, is kept on the
device, also if the app reloads. It goes when you send it or the question
closes, or after 30 days. If the question closes while you have it open, your
words stay within reach until you leave: **Draft** shows what you were asking.

Your message goes to the session that asked, and its answer appears in the same
place, so you can leave and come back. For a question an owner asked on behalf
of one of its sessions, the owner answers: **Ask** on the session's own question
leads there, and is not offered while the owner still has it. A line under the
question says that you have talked about it, how many messages there are and
whether an answer is on its way or not read yet; For you and the live bar say
the last two. What you have read is kept on each device. The conversation of the
session keeps one line per question you asked about: it opens the question on
what was said, also after it closed. A message that could not be sent stays
there, with **Try again** and **Edit**. A question takes up to 20 messages;
after that, choose an option or write your own. Asking never answers the
question or authorizes anything, including questions only you can answer. If the
session stops without replying, the question says so. A question that blocks its
session cannot be asked about.

**One by one** takes you through every question, a project at a time. **Later**
leaves one for the end; what arrives meanwhile waits in For you.

If the agent posts a new version while you read, your answer to the old one is
refused and the page offers the new one with the changes marked. If the
question closes, the page says whether it was answered, and with what,
withdrawn or dismissed.

Stop, compaction, Start fresh and restarts keep the question, its material and
its conversation. Rewinding to before the question closes it. Deleting the
session deletes all three.

## For you

Open **For you** at the top of the sidebar or phone drawer to see what needs
you across conversations. The button at the **top right of a conversation**
opens a sheet scoped to that session; an owner's sheet also includes its
sessions. Both entry points remain available when there is nothing new, so
you can return to earlier news. Create new sessions from the sidebar's **+**.

The amber number counts **questions and blocking waits**, not task requests
or news. A violet dot means unread news. Simply looking at a question does
not close it. The main sections are:

- **Waiting on you** — questions, permissions and passwords, newest first.
  A row says **Still working** when the agent carries on meanwhile; the others
  are stopped until you answer. Answer a question or allow/deny a permission there; **Enter
  password** opens that conversation's secure input. Tap-only questions keep
  their human-only requirement wherever you answer them.
- **News** — deliberate updates from an owner or a session in a project
  without an owner, not every final reply. Opening an item marks that item
  read; **Mark all read** marks the displayed unread items. Items read during
  your visit stay in place until you leave. **Earlier news** keeps read items
  available for seven days after they were read. Read state is shared across
  devices and survives restarts.
- **Requests · N** — tasks agents asked you to do, grouped by project and
  newest first within each project, after News. More than three requests fold
  by default; those a week old or older fold separately. **Done** tells the
  asking session, without waking it if it is saved (it receives the notice
  when opened). **Dismiss** deletes the request without telling the session.
  Older requests can be dismissed together after confirmation. **Open in
  Tasks** opens that session's task list; Back returns here. If a request
  changed meanwhile, it returns with **This request changed** rather than
  closing a newer version silently.

The general view can also show **Running on its own** for recurring tasks
that need a review; see [Scheduled tasks](#scheduled-tasks).

Agents publish News with `notify`, using `done`, `deployed`, `problem` or
`info`. Reusing a `key` updates the same item and marks it unread again. Only
`problem` news sends a push notification; its title and body are not copied
to the lock screen. Sessions under an owner report to that owner instead of
publishing News themselves. Recent news and its read state are provided to
the publishing session to help it avoid repeating an update as new; this is
guidance, not a guarantee against repetition.

The agent receives its open questions and recent News as saved context
snapshots when that state changes, and again after compaction. Older snapshots
remain history; the latest one governs. These internal snapshots are not
shown as messages in the conversation.

This is separate from **Events**, which holds incoming external webhooks.
`GET /api/for-you` returns the current waiting items and news; resolving an
item uses its own session or task endpoint, not a blanket approval endpoint.

<a id="event-inbox"></a>

## Events

External events — a mail reply, a failed pipeline, a cron job — reach moa
through [`POST /hooks/<source>/<secret>`](./automation.md#event-hooks) and are
addressed to a project, a session, or the inbox, according to that source's
config.

By default an event is sent straight to a live session in the target project,
so the work continues without you opening moa. When routing cannot pick one
session (none, several, a missing/errored target, a busy session with autorun
off, or a rate-limited source), the event waits in **Events** — its own
surface, not a group inside the session list. Its door is the **Events** button
in the session list's foot, which appears once any event has arrived; on a
phone the count also rides on the title chip, so waiting events are visible
without opening the drawer. Each waiting row says **why** it is there, and opens
its payload on the same code surface the transcript uses, so you can read what
actually arrived before deciding:

- **Send it to** — pick a live session of that project to inject it into. The
  sessions offered are exactly the ones the server will accept.
- **New session** — open a session in that project and inject it there, using
  the source's configured model and thinking unless you change them with
  **Change…**.
- **Ignore** — drop it. Nothing is sent anywhere. **Ignore all from ‹source›**
  drops every waiting event from the same source.

Choosing a destination starts a turn on it: placing an event by hand *is* the
instruction to act on it, whatever the source's unattended `autorun` setting
says. A route the server refuses leaves the event pending with an error instead
of silently closing Events.

[Hooks](./automation.md#event-hooks) are managed here too, with the **Hooks**
button at the top of Events, or from **Settings → Conversations → Hooks** before
the first event arrives.

The Events view keeps history: pending, delivered, and dismissed. A dismissal
survives a restart (`~/.config/moa/events.json`).

A push notification announces each arriving event, and opens Events rather
than the home screen. Following the push contract it carries only what happened
and, at most, the session title — never the event's own text, which is external
content that would land on a lock screen. It is quiet and one per source: the
next event of a source replaces the previous notification (see
[Push notifications](#push-notifications)).

In a conversation, an event is a monochrome timestamped mark with its payload on
the tool code surface: it neither impersonates you nor competes with the
assistant. A session that an event created is marked as such in the session list.

## Tasks

Tasks live in one SQLite database, `tasks.sqlite` in the config directory, shared by every session, the CLI and `moa serve`. A change made in one process shows up in the others within about half a second. Each task sits in one of three places:

- **You**: your own notes, and the requests agents file for you with `tasks ask`. An agent never sees your notes; a request is visible to the session that asked and its project's owner, which can withdraw it when it is no longer needed.
- **Backlog**: a project's ideas nobody has decided yet (a project is a repository: all its worktrees share it). Only the project's owner reads it, adds to it (`tasks create` with `place: "backlog"`) and takes an idea onto its checklist once you decide it (`claim`); the sessions it runs do not see it.
- **Agents**: a session's own checklist, which is what `tasks create` adds to.

A task can have one level of subtasks and can wait for other tasks (`Waits for` / `Unblocks`, across places; cycles are refused). Done tasks stay listed as done and are archived seven days after completion; archived tasks are left out of listings and counts.

`/tasks` shows the current session's checklist and requests, `/tasks done <id>` completes one of them and `/tasks reset` clears only that session's checklist. Checklists that older versions kept inside the session file are not imported: they stay in the file, unused.

If `tasks.sqlite` was written by a newer moa, this one reads it but refuses to change it, and says so.

### Using tasks in the web UI

**Tasks**, at the foot of the session list, opens every task in one view. Its
number counts only the requests agents made that are still open; your own
notes never add to it. The view groups tasks under **You** (requests first,
then your notes), each owner's checklist under its face and name, one
**Backlog** per project and **Done**, folded. The title's count leaves out
backlog ideas. An owner's task it gave to a session says who is on it:
**Working · ‹session›**, **Stopped 3d · ‹session›**, or **Not started ·
‹session›**. Other sessions' checklists stay out of sight until you turn on
**Agents' tasks**. An open task from a closed non-owner session is left out
of this view if both the task and the session last saw activity more
than 30 days ago. It remains in the database, reachable by its ID or in the
list with `include_archived=1`. **All projects** narrows the view to a
project when you pick one. Opening tasks from a session's status line shows
just that session's list: clear its name chip
to show every task again. A request that arrived since your last visit carries
a dot. **Done since you last looked** stays visible above the older **Done**
fold; each list keeps its own last-visit mark.

Click a task to open it on the right; on a phone it opens as a sheet, and
**Move** is a page of that same sheet. In the detail you edit the title and
details, add subtasks and tasks it waits for, and use:

- **Move** — to **You**, a project's **Backlog**, or a session (which assigns
  it and tells that session).
- **Done** — on a request you can add a note for the agent that asked;
  **Reopen** undoes it.
- **Save** / **Save and notify** — appear once you change something. **Save
  and notify** is only offered when the task has a session to tell.

A finished task keeps its closing note in the detail: **Summary** for an
agent's checklist, **Your note** for a request you completed, and **Result**
or **Can't do** for work between owners. Agents must supply a short note
when using `tasks done`: what is true now, how it was checked, and the
evidence. Your own Done note is optional (except for Can't do between owners).
An obsolete request can be closed by its asking session or its project's
owner with `tasks withdraw` and a required reason. It stays in Done as
**Withdrawn by …: ‹reason›**; this does not answer a question, approve an
action or cancel a schedule. Subagents cannot withdraw requests.

Keyboard, in the view: `j`/`k` or `↓`/`↑` move between tasks, `c` creates one,
`m` opens Move, `Alt+Enter` (`⌘Enter` on a Mac) completes the open task, and
`Esc` closes the detail.

Inside a conversation, the session panel's **Tasks** row lists what that
session asked you under **Requests**, separately from its own checklist and
scheduled tasks, with **Add a task** to give it one.
The live bar above the message box counts the session's open requests and says
how long is left until its next scheduled run. Unfold it to see both lists:
each request has **Done**, and a run that is late and needs your OK is in amber
with **Review**.

In Tasks, when a gesture would tell a session that is saved rather than open, moa asks
before sending anything: **Wake and notify** opens it now; **Notify when
opened** keeps the notice until you open it. Neither is preselected. An open
session is told at once, without asking. **Done from For you** is the
exception: it always holds the notice for a saved session, without waking it
or asking you to choose.

A notice that has not arrived is said in the task's detail, in words:
*Waiting for ‹session› to open* with **Wake now**, *Not delivered* with the
reason and **Retry**, or *Couldn't notify* when the session is gone. In the
list, such a task shows the same state next to its title. In the conversation,
a notice appears as a folded **tasks** event.

### Notices to sessions

Some of your gestures tell a session what happened, as a folded event in its conversation (like an [external event](#events)):

- assigning a task to a session (creating it in **Agents**, or moving it there);
- **Save and notify** on a task with a session: its assignee, or the session that asked for a request. Plain **Save** tells nobody;
- completing a request, with your optional note: the session that asked;
- completing a session's task, or deleting one that is still open: that session.

Deleting an open request, a finished task, and whatever an agent does with its own tasks, tell nobody. One gesture sends at most one notice. The agent reads what happened, the task's ID, your note quoted as data, and that it can read the task with its `tasks` tool.

A session that is working gets the notice as a queued message; one that is stopped gets it as a prompt and starts a turn. For a session that is saved but not open you choose: **wake** opens it and delivers like to a stopped one; **hold** keeps the notice until the session is opened, by any means. Without a choice the notice waits.

A notice that cannot go in stays visible in the task's detail with the reason: the session was deleted (final), too many sessions are open, or the session is waiting for your answer to a question or permission. It is not retried in a loop and never goes to another session. It is tried again when that session opens, when it goes idle after your answer, when `moa serve` starts, or when you press **Wake now** / **Retry**.

If you press **Stop** or pull the queue back before the agent read a queued notice, the notice stays in the conversation without starting a turn, and it does not come back to your message box. A notice counts as delivered once it is saved in the conversation; after a restart, one that was accepted but never saved is delivered again, and one already saved is not repeated.

### Tasks between owners

A [project owner](./owners.md) can give work to another owner with `tasks` action `send`. If you allowed that pair (**Can send tasks to** in Edit owner, one direction only), the task goes straight onto the other owner's checklist and wakes it; otherwise it waits in **You** with **Send to X**, **Always allow A → X** and **Decline**, and the other owner hears nothing until you answer. Declining closes it as Can't do and tells the sender.

Such a task, and any request an agent made to you, has a thread. The sender, the recipient and you can write in it; everyone involved except the author hears each comment, and a comment of yours on a request wakes the agent that asked. The recipient closes it with an outcome (`done` or `cant_do`) and a note, which the sender receives; you can close it too, with Done (note optional) or Can't do (note required). The sender reads the task, its state and the thread, but cannot edit or close it. Every notice of this kind wakes its owner and, when it is working, goes in between two tool calls. The recipient sees the task, the thread and the sender's name, never its sessions or project.

The record carries `handoff` (`from_owner_id`, `from_owner_name`, `to_owner_id`, `to_owner_name`, `state`: `awaiting_permission`, `sent` or `declined`, `outcome`: `done` or `cant_do` once closed) and `comment_count`. `GET /api/tasks/{id}/comments` is the thread (`{"comments": [...]}`), `POST` there with `{"body"}` writes yours; `POST /api/tasks/{id}/handoff` with `{"action": "send" | "allow" | "decline", "revision"}` answers a request waiting for permission (`allow` stores the permission in the sender's `owner.json` first); `PATCH /api/tasks/{id}` takes `outcome`.

### Scheduled tasks

A task can be scheduled from **When** in its detail or the **clock beside
Send** in the composer. Enter a time in English or Spanish, or use the date
and time controls, and check the resolved date, timezone and **Send to**
before confirming. Choose an owner, an existing session or a new session.
Agents can use `tasks create` with `when` to schedule work in their own
session, not another destination.

**Scheduled** stays at the top of Tasks and never folds away. It shows every
task that needs you (a run waiting for your OK, or one that was not sent,
paused or not) and every one-off task that is still going on, however many, and
then what fires next, up to 4 on the phone and 6 on the
desktop. **Show N more** lays out every scheduled task by project. A row says
what it does, when it fires next, how often and in which project; who set it,
its runs and, when it was measured, their cost are in its detail. Times are
shown in your device's timezone where the rule can be represented faithfully;
a monthly rule that crosses a calendar day is shown in its original, named
timezone.

Use **Pause / Resume** on a recurring row or **Delete** (with confirmation)
to remove its schedule: behind **⋯** on the phone, on the row under the
pointer or the keyboard focus on the desktop. A one-off task that was not
sent stays on top; one that was sent and never finished asks for nothing
and goes to the end of the full list, under **Never finished**. Either one
is archived after seven days from its scheduled date or latest attempt,
whichever is later. A run still marked **Waiting to start**, a run in
progress or a decision waiting for you does not age out. The run history
remains available by task ID. An owner's
Tasks also shows the schedules filed under its project, including ones its
sessions created; an agent's pause/resume/delete authority is still limited
to schedules it created itself, never another session's or yours. Subagents
cannot use those controls through the tool. Deleting a schedule does not
remove runs already delivered to a checklist.

In the general **For you**, **Running on its own** asks you to review an
active, agent-created recurring task after at least three runs. **Keep
running** records your review so it no longer asks; Pause and Delete are also
available there. This is a review reminder, not a gate that stops scheduled
runs pending your answer.

A task can run later or repeat. Such a **template** is a private task of yours; when its time comes the scheduler turns each run into an ordinary task on the checklist of the session it targets, delivered as a [notice](#notices-to-sessions). The API adds these optional members to `POST /api/tasks` and `PATCH /api/tasks/{id}`; tasks without them look exactly as before:

```json
{"title": "…", "when": {"kind": "once", "at": 1790000000000},
 "tz": "Europe/Madrid",
 "target": {"kind": "session", "id": "…"},
 "delivery": {"busy": "steer", "saved": "wake", "late": "ask"}}
```

- `when` is `{"kind":"once","at":<UTC ms>}` or `{"kind":"repeat","rule":{"freq":"daily|weekdays|weekly|monthly","dow":0-6,"dom":1-31,"h":0-23,"mi":0-59}}` (`dow` 0 is Sunday). A rule is read in `tz`, an IANA zone; a slot that falls in a DST gap moves forward by the gap, one that happens twice fires once.
- `target` is `{"kind":"session","id"}`, `{"kind":"owner","id":<owner id>}` (resolved to the owner's conversation when the run is released) or `{"kind":"new","project":<key>,"project_cwd":<one of that project's directories>,"model":<model spec>,"thinking":<level>}`, which creates a session for each run. Projects and directories are the ones `GET /api/tasks/projects` lists; a project with several directories needs `project_cwd`. Read back, the directory is `cwd`.
- `delivery` defaults to steer into a working session (`wait` waits for idle), wake a saved one (`hold` keeps the notice), and ask before running a run found 10 minutes or more late (`run`, `skip`). A `new` target ignores `busy` and `saved`.
- A `PATCH` with any of these members needs `revision`, changes the schedule from its next run on, keeps the members it leaves out, and refuses `null`. A run already taken keeps what it was.

A template's record also carries `next` (UTC ms of its next run, or absent), `schedule_state` (`scheduled`, `late`, `failed` or `paused`), `late_count` (runs waiting for your answer), `failure` (`occurrence_id`, `reason`, `note` of the newest unresolved failed run) `created_by_session_id` when a session scheduled it for itself, `run_stats` (`ran`: runs handed to a session, `first_at`, `last`: `{due_at, state, completed_at?}` of the newest run that is not `late`, and `cost_usd`, `null` while runs do not record what they cost: unknown, never zero) and `kept_at` when you said Keep to it. A run's task links back with `parent_task_id` and `occurrence_id`. `GET /api/tasks/{id}` of a template adds `runs`, newest first, 20 at a time (`?runs_before=<run id>` for older ones), and `decisions`: every `late` run of the template, oldest first, with its `id` and `revision`, whatever page of `runs` it falls on (empty when none). A late run can be answered from `decisions` even under a paused template, which stays paused. A run is `{id, schedule_task_id, revision, at, state, trigger, reason?, note?, child_task_id?, session_id?, notice_id?, observed_at, confirmed_at?, admitted_at?, completed_at?, missed_count?}`; states are `late`, `ready`, `assigned`, `done`, `failed` and `skipped`. A recurring task has at most one run waiting to be delivered: when a slot is taken (on time or with Run now), every earlier run of the same task that its session has not admitted (`ready`, `late`, or `assigned` and not yet admitted), including one you ran or confirmed by hand, is `skipped` with reason `superseded` and counted in the new run's `missed_count`; one whose delivery was uncertain is kept as history and not counted. A `/schedule` reminder whose prompt was already in its session when it was imported is a `skipped` run with reason `legacy_delivered`. A run whose assignment was on its way to its session without its admission being recorded (moa stopped in between, say) is a `late` run with reason `delivery_uncertain`: it may already have been delivered, so it is never sent again on its own; answering `run` sends it again as a new task, which may duplicate the work. A run whose admission was recorded is never sent again.

Controls answer `409` with `current` (the task or run as it is now) when their `revision`, or the `due_at` they name, is stale, so a retried gesture never takes the following slot:

| Route | Body | Effect |
|---|---|---|
| `POST /api/tasks/{id}/run-now` | `revision`, `due_at` | Runs the next slot now; it is that slot early, not an extra run. Answers the run |
| `POST /api/tasks/{id}/skip` | `revision`, `due_at` | Recurring only: the next slot is skipped. Answers the run |
| `POST /api/tasks/{id}/pause`, `/resume` | `revision` | Recurring only. Resume continues after now, without the paused dates. Answers the task |
| `POST /api/tasks/{id}/keep` | `revision` | Recurring only: you reviewed it and it may go on running, so For you stops asking. Answers the task |
| `POST /api/tasks/occurrences/{id}/confirm` | `revision`, `action`: `run` or `skip` | Answers a `late` run. Answers the run |
| `POST /api/tasks/occurrences/{id}/reroute` | `revision`, `session_id` | Sends a `failed` run that was never delivered to another existing session, reusing its task. Answers the run |
| `POST /api/tasks/when/parse` | `text`, `tz` | Reads English or Spanish ("tomorrow at 9", "cada lunes a las 9", "in 20m") with the server's clock, changing nothing. Answers `{when, tz, next, alt?, adjusted?}`: `alt` is the same time in the other half of the day when the hour was not qualified, `adjusted` says the wall time moved because of a DST gap. Empty text answers `{tz}`; an unreadable one is `400` with `code` `unknown`, `repeat`, `invalid` or `past` |

`GET /api/tasks` counts stay as they were and add `late_occurrences` (runs waiting for your answer, under any parent, paused ones included) and `attention` (`open_requests` plus `late_occurrences`), whatever the filters. `GET /api/sessions/{id}/tasks` keeps `checklist` and `requests` and adds `scheduled`: the templates that target the session, that it scheduled for itself, or that target the owner whose conversation it is; for an owner's conversation, also every template filed under its project, whichever session scheduled it. `POST /api/sessions` takes an optional `tz` (IANA): the zone the session's agent schedules in; without it the agent uses UTC and says so.

## Push notifications

What is worth a notification is decided on the server, in one place
(`pkg/push/policy.go`); Web Push only delivers it.

| What happened | How it arrives |
|---|---|
| A question (`ask_user`) or a permission request | Urgent, with sound, at once |
| …that you have open and visible on another device | Waits **60 s** and goes only if it is still unanswered. If whoever was looking leaves sooner, it still goes at the 60 s mark |
| A run you started finishes (≥ 60 s), or fails | Sound, unless you are looking at the session. If your own instruction landed in a run that began as a report digest, it counts as yours |
| An answer to what you **[asked about a question](#questions-and-decisions)** | Sound, however soon it comes, unless moa is on screen on any device. It says only who answers, and opens the answer. One per answer; none if moa has been on screen anywhere since the answer, or the question closes, before it leaves. The run that gave it does not notify again when it ends |
| An owner finishes digesting a report | No sound; **one per project**, sent after 15 minutes without another one, each replacing the previous. A digest is never held back for being short |
| A wake-on-event delivery | No sound; one per source, sent after 15 minutes without another one |
| A session an owner launched | Its permissions, password requests and the questions that are yours, as above. Nothing when its runs end: the owner reports on them |
| A run you cancelled | Nothing |

Everything except questions and permissions stops after 150 notifications a
day. Waiting summaries and notifications not yet sent are kept in memory only: a
restart forgets them. Delivery uses four workers, one of them only for
questions and permissions; a tag is never sent twice at once and a newer
notification replaces an older one still waiting, and at most 64 quiet ones wait
(the oldest is dropped). Questions and permissions are never dropped.

The two quiet rows are provisional and set by [`push_summaries`](./configuration.md)
(`passive` by default, `active` or `off`). Quiet hours are iOS's own (Focus and
Scheduled Summary); moa has none.

"Looking at" is reported by each open tab over the session WebSocket as
`{"type":"presence","visible":true|false}`: true only for a conversation the
screen is rendering, once its history has been shown and while the page is
visible; it is renewed every 15 s and lapses after 45 s, so a phone that was
put away stops counting without sending anything. A connected socket does not
count by itself: neither a session that is connected but not shown (the other
tiles while one conversation is open; the Tasks screen, or Events on a
phone; a subagent or bash detail covering it) nor one still loading.

On the device, quiet notifications are `silent` and a notification replaces the
previous one with the same `tag`; urgent and ordinary ones alert again when they
replace one (`renotify`). Safari on iOS ignores both options, so there the
replacement and the sound are the OS's.

No notification carries what was said in a conversation. The one of an answer
has a tag of its own, so it never replaces one of a question or a permission. An
open page closes it once the answer is read there or the question is closed; on
other devices it stays until it is dismissed.

### Native app

The [native app](./mobile.md) gets the same notifications through a relay that
holds the APNs key (iOS) or the Firebase credentials (Android)
([`relay/`](../relay/README.md)). The content is end-to-end encrypted with a
key the iPhone generated: the relay sees an opaque handle, a fixed-size sealed
envelope, an opaque grouping id and the time, never the title, the session,
the project or the kind. The content names the conversation, not the question: tapping
the notification of an answer opens the question when that answer is the last
thing the conversation has for you. The relay holds the APNs and Firebase credentials, so its operator could send
a generic alert; it cannot decrypt the content or pass anything off as coming
from your server, because only the server the iPhone paired with has the key
that seals it.

The app registers itself with `POST /api/push/native`, removes itself with
`DELETE /api/push/native` and reads `GET /api/push/native/status`; the three
accept only the native `Authorization: Moa-Device` header, not the WebView
cookie. The registration (`push_native.json` in the config dir, mode 0600)
holds the device's push secret and disappears when the device is revoked or
expires. The server only sends to the relay set in
[`push_relay_url`](./configuration.md) and refuses a registration made against
another one. Byte-level contract: [`relay/PROTOCOL.md`](../relay/PROTOCOL.md).

## REST endpoints

Beyond the per-session WebSocket, Serve exposes a few global read/write endpoints:

| Endpoint | Purpose |
|----------|---------|
| `GET /api/version` | Current version, update state, and served frontend build id |
| `POST /api/chat-error` | [Chat error report](#chat-error-reports) with the normal auth and `X-Moa-Request` header. JSON only (1 KiB): `build_id` (12 lowercase hex digits), `session_id` (24 lowercase hex digits), `name`, `kind`, `trace` (0–5 `[line,column]` pairs of positive integers up to 9,999,999). `204` on success, `400` for invalid reports |
| `GET /api/capabilities` | Server/session capabilities (providers, features) |
| `GET /api/usage` | Usage/cost readout |
| `GET /api/providers` · `GET /api/providers/status` · `POST /api/providers/{provider}/…` | The [provider sign-ins](#provider-sign-ins): state of each provider (the full list only for the owner or a paired device), and the sign-in and API-key actions |
| `GET /api/share/destinations` | Where a native app's share sheet can drop something: owners first, then the 50 most recent conversations |
| `POST /api/quick-shell` | [Quick terminal](#quick-terminal); request `application/x-ndjson` for live `step_start`, `step_end` and `done` events |
| `POST /api/sessions/{id}/reactions` | React to a chat message with `target_msg_id` and `emoji` |
| `POST /api/sessions/{id}/branch` · `GET /api/sessions/{id}/branches` | [Rewind](#rewind) to a point (`{"entry_id", "before"?}`) and list the points that have branches |
| `GET /api/sessions/{id}/history?before={msg_id}&limit={n}` | Chronological, lossless display-history page before a message ID; the page size is an objective and can grow to keep tool calls with their results |
| `GET /api/sessions/{id}/history?around={msg_id}&limit={n}` | A window of about `n` messages centred on a message ID (a search result), from the whole transcript including what precedes compactions; returns `next_before`/`has_more` and `next_after`/`has_newer`. `before`, `after` and `around` are exclusive (400); an ID off the current branch is 410 |
| `GET /api/sessions/{id}/history?after={msg_id}&limit={n}` | The next page after a message ID, towards the tail; `has_newer` is false once it reaches it |
| `GET /api/model-preferences` · `PATCH /api/model-preferences` | Read or pin/unpin models in the owner's global preferences |
| `GET /api/compact-strategy` · `PATCH /api/compact-strategy` | Read or set what the agent gets before an automatic compaction (`plain`, `notify`, `prepare`) |
| `GET /api/compact-model` · `PATCH /api/compact-model` | Read or set the model that writes compaction summaries (`session`, or a model spec). Only models whose provider has a usable credential are offered, and an unknown spec is rejected on the spot |
| `GET /api/sessions/{id}/fast` · `PATCH /api/sessions/{id}/fast` | Read or set [fast mode](./cli.md#fast-mode) for one session; the reply also says whether the current model can serve it (`supported`) and what it costs there (`note`). Allowed while the agent is running |
| `GET /api/models` · `GET /api/subagent-models` · `PATCH /api/subagent-models` | Known models, and the models subagents are allowed to run under |
| `GET /api/compact-at` · `PATCH /api/compact-at` | Read or set the default auto-compaction threshold |
| `GET /api/commands` | The built-in slash commands and their arguments |
| `GET /api/attention` | Cross-session snapshot of unresolved attention items |
| `POST /api/transcribe` | Speech-to-text for voice input |
| `POST /api/sessions/{id}/send` | Send a message: `text`, `attachments`, `msg_id`, `steer_id`, `session_mentions`, `redirect`. With `once: true`, `msg_id` identifies the message: while it is queued or anywhere in the history, sending it again answers `202` with `duplicate: true` and sends nothing. One that left the queue without being delivered (withdrawn, or dropped when a run failed) is sent. Without `once`, every request is delivered |
| `POST /api/sessions/{id}/voice-send` | Dictation's send-now: multipart `audio` plus `before`/`after` (the message text around the transcript), `msg_id`, `steer_id`, `session_mentions`, `attachments` and `redirect` as in `/send`. The server transcribes and sends even if the client disconnects after the upload; a retry with the same `msg_id` gets the first attempt's answer |
| `POST /api/sessions/{id}/secrets` | Stage a short-lived secret batch; returns its directory and aliases, never values |
| `GET /api/sessions/{id}/artifacts` | List the conversation's published artifacts, including saved conversations |
| `GET /api/sessions/{id}/files/{fileID}` | Read or download a published artifact's current file contents |
| `GET /api/sessions/{id}/files` | Find files in the session's working directory for autocomplete |
| `POST /api/pulse/pairings` · `.../pairings/claim` · `GET /api/pulse/devices` · `POST /api/pulse/devices/{id}/revoke` | Pulse pairing and device administration (owner-only) |
| `GET /api/push/vapid-public-key` · `POST /api/push/subscribe` · `.../unsubscribe` | Web-push subscription management |
| `GET /api/preview/target` · `PUT /api/preview/target` | Whether the [Live Preview proxy](#the-live-preview-proxy) is listening right now, at what address, and which dev server it points at. `PUT` with a `url` starts the listener and points it; `PUT {"enabled": false}` shuts it down |
| `GET /api/events` · `POST /api/events/{id}/route` · `.../dismiss` · `POST /api/events/dismiss` | [Events](#events): history, sending or dropping one, or dismissing a source |
| `POST /api/sessions/{id}/steers/cancel` | Cancel every queued, not-yet-delivered message; with the header `X-Moa-Steers-Cancel-Response: discarded` the reply lists exactly what was discarded |
| `POST /api/sessions/{id}/steers/redirect` | Redirect now: mark the whole queue to be read before the run's next tool starts, withdrawing the calls not yet started. Answers `{"redirected_steer_ids": [...]}`, empty when nothing was left to mark. A single message can ask for the same when it is sent, with `"redirect": true` in the send body |
| `POST /api/sessions/{id}/subagents/{jobID}/steer` · `.../steers/redirect` · `.../steers/cancel` | Send a message to a running subagent (`{"text", "redirect"}`), redirect its whole queue, or bring its whole queue back (`{"recall_id"}` optional; answers what was discarded). `404` for an unknown job |
| `POST /api/sessions/{id}/mcp/{server}/oauth/start` · `.../oauth/finish` · `.../oauth/signout` | Sign a session's remote MCP server in or out |
| `GET /api/tasks?project=&include_agents=&include_archived=` · `POST /api/tasks` · `GET`/`PATCH`/`DELETE /api/tasks/{id}` · `GET /api/tasks/projects` · `GET /api/sessions/{id}/tasks` | The [task database](#tasks): the owner's view of every task. `PATCH` and `DELETE` need the `revision` you last read and answer `409` with the current task when it is stale. A gesture that [notifies a session](#notices-to-sessions) takes `"deliver": "wake"` or `"hold"` for a saved one (`DELETE` in its JSON body or as `?deliver=`); `PATCH` takes `"notify": true` for Save and notify. `GET /api/tasks/{id}` adds `recipient` (who a gesture would notify now, and whether it is `live`, `saved` or `missing`) and the task's last five `notices`; the list marks a task with `notice_state` when its latest notice is `held`, `pending` or `failed`. `GET /api/tasks/projects` lists each backlog with `cwds`, every known directory of that project, so a client can group sessions (worktrees included) under it |
| `GET`/`POST /api/tasks/{id}/comments` · `POST /api/tasks/{id}/handoff` | A task's thread, and the answer to a request from one owner to send a task to another. See [Tasks between owners](#tasks-between-owners) |
| `POST /api/tasks/notices/{id}/deliver` | Wake now / Retry: opens the notice's session if it is saved and tries to deliver. Answers the notice with its new state, `404` for an unknown notice, `409` when it is already delivered or on its way |
| `GET /api/tasks/ws` | Global invalidation WebSocket. `{"type":"tasks_changed","revision":N}` greets each connection and signals database changes (including questions and news from any writer). `{"type":"roster_changed"}` signals session or pending input changes. Refresh sessions, owners and For you on either, but re-read tasks only on `tasks_changed` |
| `POST /api/sessions/{id}/owner` | Detach a session from its project owner (`{"detached": true}`) or reattach it |
| `/api/owners/...` | [Project owners](./owners.md#api) and their books |
| `POST /api/voice/calls` · `GET .../{id}/ws` · `POST .../{id}/hangup` | A [call](#calls): open it, carry its audio and state, hang up |
| `GET /api/voice/status` · `PATCH /api/voice/settings` | Voice providers' availability, settings and recent calls' usage |
| `GET /api/activity` | What a restart would interrupt: running sessions, jobs and voice calls |

The web transcript initially opens on the recent conversation and automatically
loads older history as you scroll upwards. Each older page is prepended while
preserving the visible reading position.

## Frontend development

The web UI is a Preact SPA in `pkg/serve/frontend/`, served at `/`. Build it,
then override the embedded output for live development:

```bash
# build the SPA into pkg/serve/static (embedded at compile time)
cd pkg/serve/frontend && node esbuild.mjs --prune   # or: bun esbuild.mjs --prune

# serve that build directory without recompiling the binary
MOA_SERVE_STATIC_DIR=pkg/serve/static moa serve
```

The design lab (token catalog, framed desktop/phone/grid of the real screens)
is not in the binary. It is a separate frontend:

```bash
cd pkg/serve/frontend && npm run catalog
# http://127.0.0.1:7300/?view=desktop  — listens on all interfaces
```

A change to ChatHead or the status strip shows up there on reload because the
lab mounts those components, not a copy. It does not talk to a running moa;
the conversation it shows is a frozen specimen.

The build output is one tree: the app bundle plus the assets the PWA references
absolutely at the root — the service worker (`/sw.js`, which push runs through),
the icons and the manifest.

The build stamps that runtime tree with one content-derived id, embeds it in
the JavaScript bundle, and publishes the shell, JavaScript and CSS together
under `/build/<id>/`. A running web app compares its id with `/api/version` on
load and when it returns to the foreground; if the server has replaced the
frontend, it navigates to the new versioned shell without installing or
restarting Moa. Embedded assets use content ETags and revalidate before reuse.
The mutable `MOA_SERVE_STATIC_DIR` tree instead uses `no-store`, and its build
id updates without restarting the development server.

## Runtime profiling

Pass `--pprof-addr <loopback-ip>:<port>` to expose Go's standard `/debug/pprof/`
endpoints on a dedicated listener:

```bash
moa serve --pprof-addr 127.0.0.1:6060
go tool pprof http://127.0.0.1:6060/debug/pprof/heap
```

- **Off by default:** when `--pprof-addr` is empty, no profiling listener is
  opened.
- **Loopback IP literals only:** only loopback IP addresses such as
  `127.0.0.1:6060` or `[::1]:6060` are accepted. Wildcards (`0.0.0.0:6060`,
  `:6060`), external interfaces, and hostnames are refused at startup.
- **Isolated router:** `pprof` runs on its own `http.ServeMux`; no `/debug/pprof`
  routes are registered on the main `moa serve` port or `http.DefaultServeMux`.
