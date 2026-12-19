# Configuration

Moa loads config from two levels, merged together:

1. **Global**: `~/.config/moa/config.json`
2. **Project**: `<cwd>/.moa/config.json`

CLI flags override both at runtime. Project config extends global config; some fields are global-only (noted below).

Both files describe *what you configured*. What moa decides on its own while
you work — the approvals you granted with "always allow", the MCP servers you
switched off for a project — is kept separately, in
[your project state](#your-project-state), and never written into the project.

## Example

```json
{
  "permissions": {
    "mode": "ask",
    "allow": ["Bash(git:*)", "read"],
    "deny": ["Bash(curl:*)", "Read(**/.env)"],
    "model": "haiku",
    "rules": ["Deny writes outside repository"]
  },
  "pinned_models": ["claude-sonnet-5-5", "gpt-6.2-sol"],
  "max_budget": 2.00,
  "max_turns": 100,
  "web_search": { "provider": "auto" },
  "mcp_servers": {
    "docs": {
      "command": "uvx",
      "args": ["my-mcp-server"],
      "env": { "API_KEY": "..." }
    }
  }
}
```

## Config fields

### Permissions

| Field | Type | Description |
|-------|------|-------------|
| `permissions.mode` | string | `yolo`, `ask`, `auto` (default `yolo`) |
| `permissions.allow` | []string | Glob patterns auto-approved in `ask` mode |
| `permissions.deny` | []string | Glob patterns always denied |
| `permissions.model` | string | Model for `auto` mode evaluator |
| `permissions.rules` | []string | Natural-language rules for the evaluator |

**Pattern format**: `Tool(argPattern)` — e.g. `Bash(npm:*)`, `Write(*.go)`, `Edit(pkg/*)`. Case-insensitive tool names, glob-like arguments. Arg scoping now applies to `grep`/`find`/`ls`/`multiedit` (matched on their `path`), `fetch_content` (on its `url`), and `apply_patch` (matched against every file the patch touches).

> **Bash deny is not a security boundary.** `Bash(...)` rules match the *literal command string* by prefix/glob. A rule like `Bash(rm -rf:*)` does **not** reliably block recursive deletes — it is trivially evaded by flag reordering (`rm -fr`, `rm -r -f`), absolute paths (`/bin/rm -rf`), a leading space, or shell aliases. Use `deny` to reduce accidents, not to contain an adversarial command. For real containment use `mode: ask`/`auto` (a human or model approves each call) and the path sandbox (`path_scope`).

### Voice calls

Global config only; also set from **Settings › Voice** in `moa serve`.

| Field | Type | Description |
|-------|------|-------------|
| `voice.provider` | string | Plan a call uses: `chatgpt-plan` or `grok-plan` (default: ChatGPT, then Grok). Never a paid provider |
| `voice.paid_provider` | string | Paid provider offered, on a tap, when the plan fails: `openai-live-api` or `xai-api` (default: the plan's own) |
| `voice.backend_model` | string | Model that works for the call (default `gpt-6.2-sol`) |
| `voice.voice` | string | Voice of ChatGPT-plan calls: `cove` or `sol` (default `cove`) |

### Paths & sandbox

| Field | Type | Description |
|-------|------|-------------|
| `path_scope` | string | `workspace` or `unrestricted` |
| `allowed_paths` | []string | Extra directories allowed outside workspace |
| `disable_sandbox` | bool | Deprecated — use `path_scope: "unrestricted"` |

### Limits

| Field | Type | Description |
|-------|------|-------------|
| `max_budget` | float | Max USD per run (0 = unlimited). Counts the run's subagents too, including ones left running in the background: the run stops when the whole family has spent more than this |
| `max_turns` | int | Max agent turns per run (0 = unlimited) |
| `max_tool_calls_per_turn` | int | Max tool calls per turn (0 = unlimited) |
| `max_run_duration` | string | Go duration, e.g. `"30m"` (empty = unlimited) |

### Features

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `memory_enabled` | bool | `true` | Cross-session project memory |
| `auto_verify` | bool | `false` | Run verification checks automatically after changes |
| `brave_api_key` | string | | Legacy Brave Search API key. In `auto`, used as the API fallback when no `api` is named. Also accepted for `brave` |
| `web_search` | object | `{"provider": "auto"}` | Global only. Where the `web_search` tool searches. `provider` is one of `auto`, `plan`, `exa`, `brave`, `tavily`, `searxng` or `off`. `auto` searches through a connected plan first, then, if no plan is connected or every plan fails, the API named in `api` (`exa`, `brave`, `tavily` or `searxng`) or the legacy `brave_api_key`; with none of them the tool is not registered. A plan search is one separate request to that plan's own web search (ChatGPT, Claude or SuperGrok signed in with `moa --login` or Settings; an API key is never used for it), and only the titles, URLs and snippets it returns reach the conversation. The plan of the session's provider goes first, then the other connected plans. `plan` uses only connected plans, with no API fallback; with none connected the tool is not registered. `exa`, `brave`, `tavily` and `searxng` always use that API. `off` removes the tool. `api_key` is the API key (SearXNG: optional bearer token); `api_key_env` names an environment variable to read it from instead (default `EXA_API_KEY`, `BRAVE_API_KEY` or `TAVILY_API_KEY`). `url` is the SearXNG instance, `http://` or `https://`, which must have the JSON format enabled. Besides the plans you signed in to, no query is sent to a service you have not named here. An invalid block turns `web_search` off and prints a warning |
| `push_summaries` | string | `"passive"` | How push notifications announce an owner digesting a report and wake-on-event deliveries. `passive` = no sound, one per project (per source for events) that replaces the previous one. `active` = as loud as a finished run. `off` = never. Questions and permissions are not affected: they are always urgent |
| `push_relay_url` | string | `"https://moa-push-relay.ealeixandre.workers.dev"` (provisional; moves to `https://push.letmoa.run`) | Origin of the native push relay. Change it only if you build the iOS app with your own APNs key and run your own relay (`relay/`). HTTPS origin only (plain HTTP is accepted for a loopback relay under test). Read from the global config only |
| `cache_ttl` | string | `"1h"` | Interactive prompt-cache TTL. Only `"5m"` changes behavior; any other value falls back to the 1h default. On Anthropic it also sets when the web UI warns that the cache has expired and offers [Start fresh](./serve.md#prompt-cache-expiry-and-start-fresh) |
| `cache_keepalive` | object | all off | Global only. Keeps idle Anthropic conversations' prompt cache warm by resending their last request with no output, so the next message does not pay a cold cache write. Switch it on per role in Settings → Cache keep-alive or here: `owner`, `session` and `subagent` (a subagent only while it waits on a tool), each `{"enabled": true}`. Settings shows what the pings cost today and an estimate of what they saved (the cold cache writes of the messages that found the cache ready), in catalog dollars. Optional per-role horizons (`idle`, `idle_large`, `ask_user`, `ask_user_large`, `waiting`, `waiting_large`, Go durations, `"0"` = never; `min_context_tokens`), plus `large_context_tokens`, `ping_every_1h` and `ping_every_5m`. Pings are counted apart in the session's usage and traced in `keepalive.jsonl` beside the sessions directory |
| `stt_language` | string | `"en"` | Speech-to-text language hint (ISO-639-1, e.g. `"es"`, `"en"`). Avoids mis-detection on short clips. Use `"auto"` to let the model detect |
| `stt_model` | string | `"gpt-transcribe"` | Speech-to-text model. `"gpt-4o-mini-transcribe"` costs half as much per minute; `"whisper-1"` is the older, slower model it replaced |
| `stt_vocabulary` | string[] | `[]` | Words the transcriber keeps getting wrong (names, jargon, product names). Accumulates across scopes: a project adds its terms to your global ones. Keep it short — long lists make transcription worse (max 50 terms) |
| `persistent_shell` | bool | `true` | Whether `bash` persists working directory and exported env between calls in a session |
| `ask_user_async` | bool | `true` | `ask_user` in `moa serve` sessions posts a durable question and returns at once; the answer arrives later as a `question_answer` event. Set `false` for the blocking `ask_user`. Turning it off does not keep questions in use: resolve or withdraw them and let them drain first. Going back to a binary from before it is safe only with no runs or publications in flight and these three queries on `tasks.sqlite` all returning 0: `SELECT count(*) FROM questions WHERE state='open'`, `SELECT count(*) FROM questions WHERE work='due'`, `SELECT count(*) FROM task_notifications WHERE kind='question_answer' AND state IN ('pending','held','sent')` |
| `compact_at` | int | `0` | Default auto-compaction threshold in tokens for sessions that set none of their own. `0` = automatic: compaction waits for the model's window. A session's own limit always wins, and a subagent inherits its parent's, falling back to this. Values under the engine's floor (reserve + kept context + margin, ≈41k) are raised, since a lower threshold would compact on every turn. Editable from the web Settings sheet |
| `compact_strategy` | string | `notify` | What the agent gets before an **automatic** compaction, which otherwise arrives mid-task with no warning: anything it had worked out but not written down is replaced by the summary. `plain` = no warning. `notify` = a reminder as the threshold nears, so it can persist unfinished work first; costs nothing, since the notice rides on the next request. `prepare` = a full turn to write things down before summarizing; more thorough, but costs an extra request. Subagents are never warned under any setting: they have no memory or checkpoint to write to, and their findings already travel back in their report. Editable from the web Settings sheet |
| `compact_model` | string | `session` | Model that writes compaction summaries. `session` (or unset) = the session's own model, which is how compaction has always behaved. Any model spec (`terra`, `sonnet`…) makes that model summarize instead. The summarizer request shares no cached prefix with the conversation. The chosen model needs its provider's credentials; when they are missing the session's model summarizes instead and the transcript says so. The same happens at run time: if that model fails with anything but an unrecoverable error (a temporary provider error, an overload, a usage limit), the summary is retried once with the session's model, the transcript says *Summarized with ‹model› — ‹compact model› was unavailable (‹reason›)*, and your setting is left as it is. Authentication and invalid-request errors, a context too long for the model, and a refusal are not retried Editable from the web Settings sheet |
| `dreaming_reader_model` | string | _(unset)_ | Model that reads each changed sheet in the nightly dreaming. Unset means the default for the providers that are connected on the night: Haiku with only Anthropic, Luna otherwise. Only models whose one call fits the night's budget are accepted; a stored value that does not fit, is unknown or has no credentials falls back to the default and the morning news says so. Global config only. Editable from the web Settings sheet |
| `dreaming_organizer_model` | string | _(unset)_ | Model that cross-checks and writes the dreaming's plans. Unset means the default for the connected providers: Sonnet when Anthropic is connected, Sol with only OpenAI. Same rules as `dreaming_reader_model`. Global config only. Editable from the web Settings sheet |
| `trim_disabled` | bool | `false` | Turn off the tool-result elision that runs *before* a compaction. On by default: when context crosses the threshold, older tool outputs are replaced by short placeholders that name what was elided, and the conversation continues without a summary; only when that no longer frees enough does the summarizer run. The transcript keeps the original outputs — the elision applies to what the model is sent. Set `true` to go straight to compaction as before |
| `context_mode` | string | `compact` | Global only. How a context that reaches the compaction threshold is made smaller. `compact` = summarize it, as always. `prune` = the session's own model folds closed spans of its context into short notes and elides heavy tool outputs, under rules the harness enforces: your messages are never folded or reworded, and everything pruned stays in the transcript, `history` and `/rewind`. When the prune is not valid after two attempts, or cannot free enough, the session compacts as usual. Applies to sessions, owners and subagents; read when a session or subagent is created, so live sessions switch on the next restart (each loses its prompt cache once, because the tool list gains `prune`). The system prompt is not rebuilt on a prune: the book, `AGENTS.md` and the date stay as they were until a reload, a Start fresh or a fallback compaction |
| `resume_after_restart` | bool | `true` | Global only. After `moa serve` restarts (a deploy, or a crash), wake each session the restart cut mid-turn with a note of what was cut; a session working for a project owner is not woken, its owner gets one notice listing them. A turn paid with the backup API key, a session cut twice in a row, a cut more than an hour old, and everything after two crashes in a row stay stopped and are listed in one For you item per restart. A woken turn is never paid with the backup API key: with the plan exhausted it waits for the plan. Set `false` to leave cut sessions stopped; owners are still told, without a turn |
| `update_check` | bool | `true` | Check GitHub for a newer stable Moa release (six-hour ETag cache); set `false` to opt out |
| `events` | object | absent | Wake-on-event sources (`events.sources.<name>`). Each source is a webhook with its own `secret`, a `target` (`{project:dir}`, `{session:id}`, `{owner:id\|name}`, or `"inbox"`), `when_none` (`inbox`/`create`), `when_many` (`inbox`/`latest`), `create` (`model`, `thinking`, `yolo`, `title`), `autorun` (default false; set true to start a turn), and `rate` (auto-deliveries and session creations per rolling hour, default 10). **Global-only** — secrets live in `~/.config/moa/config.json`. See [Event hooks](./automation.md#event-hooks) and `moa hooks` |
| `stale_work` | object | absent | **Experimental, off by default.** Review inactive checklist tasks in already open owner conversations. `hours` (int ≥ 0, default `0` = off) is the age after which an owner is nudged; `owners` maps a stable `owner.ID` (not the display name) to its own hours, where `0` switches that owner off; `window` (`from`, `until` as `HH:MM`, and an IANA `tz`) limits when wakeups may start, `[from,until)` in that zone, and is 24×7 when omitted. **Global-only** — a project config, prompt or tool cannot enable it. Any invalid value turns the whole block off (wakeups stop; nothing else is affected) |
| `preview` | object | absent | The [Live Preview proxy](./serve.md#the-live-preview-proxy) listener `port` is remembered after activation. The web UI derives the public address separately for each browser; old configs may still contain `public_url` as an API fallback. Running state is in memory, so restarting `moa serve` never reopens the port. **Global-only** — a repository must not be able to tell Moa where to publish a proxy |
| `remote_mcp` | object | absent | The [remote MCP control server](./automation.md#remote-mcp-control): `enabled` (bool), `listen` (default `127.0.0.1:8091`; setting it also turns the server on) and `public_url` (the HTTPS origin remote clients reach it through). It runs on its own listener that serves only `/mcp`, `/oauth/*` and `/.well-known/*`. **Global-only** — a project config can neither turn it on nor change it |

To pilot `stale_work` on just one project, use its owner ID in the global config:

```json
{
  "stale_work": {
    "hours": 0,
    "owners": { "<owner-id>": 24 },
    "window": { "from": "09:00", "until": "19:00", "tz": "Etc/UTC" }
  }
}
```

This can start a model turn after **more than** 24 hours of tracked inactivity.
The five-minute check is independent of ordinary heartbeat settings. It waits
30 minutes after opening the owner or finishing a turn. At most three IDs per
review, one review per six hours globally and one per project per 24 hours.
Reservations count even if interrupted. Two attempts at least 72 hours apart,
then silence until a human comments on that task. Remove the block to disable
future reviews; toggling it does not reset the limits.

Start `stt_vocabulary` empty and add words only once you catch the transcriber
getting them wrong. It is a hint, not a substitution: listing a word biases
spelling toward it, so a long list starts forcing your terms onto words that
merely sound similar. Because it accumulates, your own name belongs in the
global config and a project's jargon in its `.moa/config.json`:

```json
{ "stt_vocabulary": ["goreleaser", "Preact", "esbuild"] }
```

### Subagents

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `subagent_max_turns` | int | `100` | Max agent turns per subagent run (0 = package default) |
| `subagent_max_run_duration` | string | `"10m"` | Max subagent wall-clock duration, Go duration (empty = package default) |
| `subagent_max_concurrent_async` | int | `5` | Max concurrent async subagents (0 = package default) |
| `subagent_allowed_models` | []string | `[]` | Model IDs a subagent may run under. Empty = no restriction. Excluded models are hidden from the agent and refused if requested; a change applies to sessions already open, without a restart. The list governs the model a delegation explicitly asks for: a child that inherits the parent's model still runs when that model is not listed. Editable from the web Settings sheet. **Global-only.** |

### Models

| Field | Type | Description |
|-------|------|-------------|
| `custom_models` | []object | Models to add to the catalog or override by `provider` and `id`. Only the fields supplied override an existing model. **Global-only.** |
| `custom_providers` | []object | OpenAI-compatible providers with an `id`, a `base_url` and optional `api_style`, `api_key_env` and `models`. See [Custom models and OpenAI-compatible providers](#custom-models-and-openai-compatible-providers). **Global-only.** |
| `pinned_models` | []string | Models shown as shortcuts in the web selector. Pinning or unpinning a model there updates this list. **Global-only.** |
| `auto_title_model` | string | Model for automatic session titles: `auto` (default), `off`, or a valid model spec/alias. After a new conversation accepts its first prompt, Auto sends that prompt to the selected available auxiliary provider; it does not retitle conversations restored with history. If the process stops while generation is in flight, the provisional title remains after restart. OpenAI Luna is selected when normal OpenAI completion credentials exist, otherwise Anthropic Haiku. Thus an Anthropic/xAI session can be sent to OpenAI, or an OpenAI/xAI session to Anthropic when Haiku is the fallback. Privacy-sensitive users should choose an explicit same-provider model or `off`. |
| `session_brief_model` | string | Model for web/Pulse session status briefs: `auto` (default), `off`, or a valid model spec/alias. Auto has the same cross-provider behavior as titles: a snippet of any session transcript can be sent to Luna, or to Haiku when it is the available fallback. Choose an explicit same-provider model or `off` when that is not acceptable. |

The xAI picker offers `grok-4.7` (also available as `grok`). Older IDs
`grok-4.6` and `grok-4.5` still resolve. These models
always reason: see [Thinking levels](./cli.md#thinking-levels). A
provider-qualified custom model such as `xai/<model-id>` is accepted, but Moa
has no context-window or pricing metadata for it unless it is in the built-in
registry or `custom_models`.

The Meta models are `muse-spark-1.3` (also available as `muse`) and
`muse-spark-1.3-contributor`. The contributor variant is much cheaper because
Meta uses its prompts to improve their products. `muse-ember-1.0` is Meta's
cheap execution model (Standard mode only, no alias); a request with more than
200K input tokens, cache included, is billed entirely at its higher long-context
rates. Muse models always reason, so `off` resolves to the lowest effort.

The OpenAI aliases `sol`, `astra`, `terra` and `luna` point at `gpt-6.2-sol`,
`gpt-6.3-astra`, `gpt-6.1-terra` and `gpt-6-luna`; `gpt-6` points at `gpt-6-astra`.
`gpt-6-sol` remains selectable for Daybreak.
`gpt-6.1-sol`, `gpt-6-astra` and `gpt-5.6-terra` still resolve by ID but no longer appear in the selector.
GPT-6 Astra, GPT-6.1 Sol, GPT-6.1 Terra, GPT-6.2 Astra, GPT-6.2 Sol and GPT-6.3 Astra map
their five thinking positions to `low`, `medium`, `high`, `xhigh`, and `max`,
so the `off` position selects the lowest reasoning effort rather than
disabling reasoning.

#### Custom models and OpenAI-compatible providers

Add either array to **global** `~/.config/moa/config.json`. A repository cannot
set endpoints or choose environment variables. Reload the web page to fetch the
catalog again, or start a new CLI invocation. Removing an override restores the
original entry. Invalid entries are skipped with an indexed warning.

```json
{
  "custom_models": [
    {
      "provider": "openai", "id": "gpt-next", "name": "GPT Next",
      "max_input": 400000, "max_output": 128000,
      "pricing": {"input": 2, "output": 10}, "thinking": ["off", "low", "high"]
    }
  ],
  "custom_providers": [
    {
      "id": "deepseek", "name": "DeepSeek",
      "base_url": "https://api.deepseek.com/v1", "api_key_env": "DEEPSEEK_API_KEY",
      "models": [{"id": "deepseek-chat", "name": "DeepSeek Chat"}]
    }
  ]
}
```

Use IDs, token limits and rates from your provider; the values above are
illustrative. Set `DEEPSEEK_API_KEY` **in the environment running Moa** or run
`moa --login deepseek` to save a key in Moa's credential store. The named
variable wins. Never put the key itself in `config.json`. With no `api_key_env`
and no stored key, Moa sends no authorization header (e.g. local Ollama at
`http://localhost:11434/v1`). Only configure endpoints you trust with the
conversation and tool results; use HTTPS for remote servers.

- `base_url` includes the API version if needed. `api_style` defaults to
  `chat_completions` (appends `/chat/completions`); `responses` appends `/responses`.
  Select the model in the picker or use `moa -model deepseek/deepseek-chat`.
  For IDs with slashes, use the full route, e.g. `openrouter/org/model`.
- `custom_models` requires `id` and `provider` (`anthropic`, `openai`, `xai`/`grok`,
  `meta`/`muse`, `antigravity`/`gemini`, or a custom provider ID). Nested `models`
  inherit the provider. Use unique IDs. An existing ID on the **same provider**
  overrides only the fields supplied, e.g. `{"provider":"openai","id":"gpt-6.2-sol","max_input":400000}`.
  This does not grant model access or change the native provider's protocol.
- `name` defaults to the ID. `max_input` and `max_output` are positive token
  counts. `pricing` replaces the rate table in USD per million tokens (`input`,
  `output`, optional `cache_read`, `cache_write`). Omit it for unknown prices.
  `thinking` lists supported levels from `off`, `low`, `medium`, `high`, `xhigh`;
  `[]` hides the selector and is the default for external providers.

### MCP servers

| Field | Type | Description |
|-------|------|-------------|
| `mcp_servers` | map | MCP server definitions (see example above) |
| `mcp_servers.<name>.lazy` | bool | Delay connecting until the first tool call after tool metadata has been discovered (default `false`) |
| `mcp_servers.<name>.idle_timeout` | string | Close the server after this much time without tool calls; reconnect on the next call (Go duration, e.g. `"15m"`; default unset = never) |
| `disabled_mcp_servers` | []string | Server names vetoed at this config level: the server stays configured but is never started. In a project file this is legacy — moa now records your vetoes in [your project state](#your-project-state) |
| `trusted_mcp_paths` | []string | Project dirs whose `.mcp.json` is trusted. **Global-only.** |
| `trusted_project_paths` | []string | Project dirs whose `.moa/config.json` and `.moa/tools/*` are auto-loaded without a trust prompt. **Global-only.** |

Moa also loads `.mcp.json` files (Claude Code-compatible format):

- `~/.config/moa/.mcp.json` — always loaded
- `<cwd>/.mcp.json` — loaded only when the path is trusted

#### Transports: local command or remote URL

A server entry declares **exactly one** transport:

- `command` (+ optional `args`, `env`) — stdio: Moa spawns the server as a local
  subprocess.
- `url` (+ optional `headers`) — streamable HTTP: Moa connects to a remote
  endpoint. Only `http` and `https` are accepted.

`lazy` and `idle_timeout` are available per **local command-based server**. They
are not supported for remote URL servers; an entry setting either key on a
remote server is rejected. For example, in `~/.config/moa/config.json`:

```json
{
  "mcp_servers": {
    "playwright": {
      "command": "bun",
      "args": ["x", "@playwright/mcp@latest", "--headless", "--isolated"],
      "lazy": true,
      "idle_timeout": "15m"
    }
  }
}
```

Servers without these keys still start when a session opens and stay connected
until it closes. An `idle_timeout` alone retains eager initial discovery; `lazy`
alone stays connected once used. A lazy server needs its tool names, schemas and
descriptions before the model can call it. On a cache miss (for instance a new
server or a changed command), Moa connects once to discover its tools, then
closes it; subsequent sessions can advertise those tools without starting it.
The first call after a lazy start or idle close waits for the server to reconnect.
After an idle close, the first tool result notes that state held by the old
process (such as open browser pages or logins) is gone.
The metadata cache is in the OS user cache directory (`moa/mcp-tools`); it
contains tool definitions, not tool results or config credentials. Its key
includes the server name, working directory, command, arguments and
environment. Changing those invalidates its cached metadata.
If a server changes its tools without a config change (for example an `@latest`
package update), use **Restart** in the MCP panel to rediscover its tools; new
tools cannot be advertised from an old cached list before that. These keys work
in both config levels and in the global or trusted project `.mcp.json` (under
`mcpServers` there); same-name entries replace rather than extend one another.

```json
{
  "mcpServers": {
    "local": { "command": "uvx", "args": ["my-mcp-server"] },
    "relay": {
      "url": "https://relay.example.com/mcp",
      "headers": { "Authorization": "Bearer ..." }
    }
  }
}
```

Setting both `command` and `url` — or neither — is a configuration error and the
file is rejected. `headers` are sent on every request to that endpoint, so they
are where static credentials go; they are stored in plain text in the config
file like any other key there. Credentials embedded in the URL itself
(`https://user:pass@host/mcp`) are rejected — the URL is shown in the MCP panel
and written to logs, so it is not a place for secrets.

A remote server that answers `401` shows up in the MCP panel as needing sign-in,
with a **Connect** button (**Reconnect** once a previous sign-in has expired).
Moa supports servers that follow the MCP authorization spec: it discovers the
authorization server, registers itself with a loopback redirect
(`http://127.0.0.1:<port>/callback`) and uses PKCE. Sign in on the page that
opens; it ends on a `127.0.0.1` address that does not load — paste that address
into the panel. Tokens are kept in `mcp-oauth.json` in the config directory
(mode `0600`), shared by every session, and renewed automatically. Once signed
in, the OAuth token replaces any static `Authorization` header for that server.
Servers that require a pre-registered OAuth client are not supported. To drop a
sign-in, use **Sign out** on the server in the MCP panel: the server goes back to
needing sign-in in every open session.

Redirects are never followed: `headers` would be re-sent to whatever origin a
`30x` points at, so a redirecting endpoint fails the request instead.

A remote server has no process to supervise: it shows up in the MCP panel like
any other server, and enable/disable/restart just drop and re-dial the
connection. If the connection is lost the server is reported as exited and can be
restarted. The endpoint is an outbound connection to an address **you**
configured — Moa applies no network policy beyond the scheme check, exactly as
with automation `callback_url`s.

In `moa serve`, the first prompt of a new session waits up to 16 seconds for
its MCP servers to finish starting, so their tools are there from the first
turn. A server that fails, or is still starting after that, does not hold the
turn: its tools join once it is ready.

### ACP agents

Any coding agent that speaks the [Agent Client Protocol](https://agentclientprotocol.com)
over stdio can run moa sessions, as Antigravity does: the agent keeps its own
loop, tools and history, and moa shows what it does. Each entry becomes a
provider with its own group in the model selector, for sessions and owners.

| Field | Type | Description |
|-------|------|-------------|
| `acp_agents` | map | Agents by id. **Global-only.** The id names the provider; it may not be a built-in provider, model or alias |
| `acp_agents.<id>.command` | string | Executable that speaks ACP on stdin/stdout (required) |
| `acp_agents.<id>.args` | []string | Its arguments |
| `acp_agents.<id>.env` | map | Environment variables added to moa's |
| `acp_agents.<id>.label` | string | Name shown in the UI (default: the id) |
| `acp_agents.<id>.default_model` | string | Model the agent uses when a session picks the agent itself (model `<id>`); default: the agent's own |

```json
{
  "acp_agents": {
    "myagent": { "command": "/usr/local/bin/my-agent", "args": ["acp"], "label": "My Agent" }
  }
}
```

For agents that report context usage and support compaction, Moa asks the
agent to compact its own history before the next prompt when usage reaches
`compact_at`. The session setting takes precedence over the global setting.
An effective threshold of `0` leaves the timing to the agent. If compaction
fails, the turn continues and Moa holds off before trying again.

The agent's models are the ones it advertises (`configOptions`, category
`model`), read once in the background when moa serve starts with an agent it
has not seen, and refreshed whenever a session opens. Name one as
`<id>/<model id>`, split at the first `/`: `myagent/vendor/model-x` is model
`vendor/model-x` of `myagent`, even before its list is known. Each session runs
one agent process in the session's directory, reopens its conversation after a
restart (`session/resume` or `session/load`), gets moa's session tools as an
HTTP MCP server and moa's context as the first prompt's assistant-audience
block. The calls the agent asks permission for follow the session's permission
mode.

## Project directory: `.moa/`

Project-specific files live in `<cwd>/.moa/`:

| Path | Purpose |
|------|---------|
| `config.json` | Project config (merged with global) |
| `verify.json` | Verification commands for the `verify` tool |
| `hooks.json` | Declarative lifecycle hooks (`PreToolUse`, `PostToolUse`, `Stop`) |
| `tools/*.json` | Custom [script tools](./tools.md#custom-script-tools) |
| `skills/<name>/SKILL.md` | Project [skills](./serve.md#skills-and-reload) |

`config.json`, `hooks.json`, and `tools/*.json` are only loaded for directories
listed in the global `trusted_project_paths`; `.mcp.json` needs
`trusted_mcp_paths`. Until a path is trusted, moa uses the global config (and
global `~/.config/moa/hooks.json`) alone. In the web UI, the MCP banner offers
**Trust & Load** to add the current directory to `trusted_mcp_paths`;
`trusted_project_paths` is edited by hand in `~/.config/moa/config.json`.

## Declarative hooks (`.moa/hooks.json`)

Project hooks live in `<cwd>/.moa/hooks.json` (loaded only when `<cwd>` is in
`trusted_project_paths`), and optional global hooks live in
`~/.config/moa/hooks.json` (always loaded). Global rules run before project
rules so global guardrails cannot be bypassed by repository rules. Changes to
`hooks.json` take effect when starting a new session.

Three events are supported:

```json
{
  "PreToolUse": [
    {
      "matcher": "bash",
      "command": "scripts/check-bash.sh",
      "timeout": "5s"
    }
  ],
  "PostToolUse": [
    {
      "matcher": "edit|write|multiedit|apply_patch",
      "command": "gofmt -w .",
      "timeout": "10s"
    }
  ],
  "Stop": [
    {
      "command": "scripts/check-stop.sh",
      "timeout": "15s"
    }
  ]
}
```

- **`matcher`**: tool name pattern for `PreToolUse` / `PostToolUse` (`""` or `"*"`
  matches all tools; `|` separates non-empty exact names or glob patterns such as
  `"edit|write|multiedit|apply_patch"` or `"mcp_*"`). Optional for `Stop`.
- **`command`**: shell command run via `bash -c` inside the workspace root. Each
  hook receives a JSON event payload on `stdin` (`event`, `tool_name`,
  `tool_input`/`tool_output`, `cwd`, and for `Stop`: `stop_hook_active`,
  `retry_count`, `tools_used`, `verified_by_extension`) plus `MOA_HOOK_EVENT`,
  `MOA_TOOL_NAME`, `MOA_CWD`, and `MOA_STOP_RETRY` environment variables.
  `verified_by_extension` lists only extensions successfully edited by `write`,
  `edit`, `multiedit` or `apply_patch` in this run. For example, `{".go":true,
  ".js":false}` means the latest `verify` passed after the last Go edit but
  before a JS edit. A missing or failed `verify` leaves every edited extension
  false. This tracks tool order and results, not shell writes, changes by other
  agents, or which directory and checks were selected.
- **`timeout`**: positive Go duration string (default `10s`, maximum `60s`).
  Exceeding the timeout or cancelling the run kills the hook's entire process
  group immediately.
- **Exit codes (fail-open on hook errors)**:
  - `PreToolUse`: `0` allows execution; `2` blocks the tool call and returns
    trimmed `stderr`/`stdout` (capped at 4 KiB) to the model; any other non-zero
    exit (e.g. `127` command not found) or timeout is logged as a warning and
    allows execution so a broken script cannot brick the session. Runs after
    permission checks and applies to subagents and Antigravity MCP calls too.
  - `PostToolUse`: `0` or `2` with non-empty `stderr`/`stdout` (capped at 4 KiB)
    appends feedback to the tool result (skipped after human permission
    rejections); other non-zero exits or timeouts are logged and ignored.
  - `Stop`: `0` allows the run to finish; `2` injects trimmed `stderr`/`stdout`
    as internal feedback and continues the loop, strictly capped at **2 retries
    per run** to prevent infinite loops; other non-zero exits or timeouts are
    logged and allow completion.
- **Safety & degradation**: project `hooks.json` requires `trusted_project_paths`
  and is resolved with symlinks checked against the workspace and active path
  policy. Missing or invalid files log a warning and degrade cleanly without
  breaking session startup.

## Your project state

`~/.config/moa/projects/<hash>/state.json` holds what moa records about a
project **on your behalf**, kept out of the repository:

| Field | Written when |
|-------|--------------|
| `permission_allow` | You approve a tool call with "always allow" |
| `disabled_mcp_servers` | You switch a server off with the `project` scope |
| `config` | Never — this one is yours to edit (see below) |

The split follows who the decision belongs to. `.moa/config.json` describes the
project — which MCP servers it uses, what its limits are — and is meant to be
committed and shared. Approving a command on your machine is not that: it used
to be appended to the project's config file, so a click produced a diff nobody
wanted to commit, and it followed the repository to everyone who cloned it.

This also keeps moa from writing into the checkout at all during a normal
session, which is what previously made a shared checkout unusable: the file was
created with private permissions, so whoever approved something first owned it.

Consequences worth knowing:

- A `project`-scoped MCP veto is now yours alone; it no longer travels with the
  repository. To keep a server out of a project for everybody, don't declare it
  in `.moa/config.json`.
- The `project` scope no longer requires trusting the project, because nothing
  is written there. Trust still governs whether the project's own config,
  script tools and `.mcp.json` are loaded.
- `allow` patterns already present in a `.moa/config.json` keep working, and so
  does a `disabled_mcp_servers` entry left there by an older moa. Moa cannot
  tell a deliberate team policy from a leftover click, so nothing is migrated
  or removed — move them yourself if you want them gone.
- The state is per workspace path, hashed the same way [memory](./tools.md#memory)
  scopes its project facts. Moving a checkout starts a fresh state.

### Settings for one project, without touching the repository

The `config` block takes the same fields as `config.json`, for settings you
want in this project but not in its repository — for example, a turn limit you
prefer here:

```json
{
  "config": {
    "max_turns": 40
  }
}
```

Moa never writes this block; it is yours to edit. It is applied after global
config and after the project's own, so it wins over both — but through the same
merge rules, so `max_turns`, `max_tool_calls_per_turn` and `max_run_duration`
can only be **tightened**: if your global config caps runs at 50 turns, asking
for 500 here still gives you 50. `max_budget` is the exception and takes any
explicit value, matching how the project's own config has always behaved. No
trust prompt is involved, because the file is yours rather than the checkout's.

It takes the same fields as `config.json`, which includes the ones that widen
what moa may do — `permissions`, `path_scope`, `allowed_paths`, `mcp_servers`.
That is intended, since the file is your own and no repository can write to it,
but it does mean a stray `"path_scope": "unrestricted"` here applies with no
prompt. It cannot grant trust: `trusted_project_paths` and `trusted_mcp_paths`
are global-only and ignored at this level, so a project cannot come to trust
itself through it.

Use it when the setting is about *how you work here*, and `.moa/config.json`
when it is about the project itself and should reach everyone who clones it.

## Environment variables

| Variable | Purpose |
|----------|---------|
| `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` / `XAI_API_KEY` / `META_API_KEY` | Provider credentials (see [Quickstart](./quickstart.md)). An environment key takes precedence over the stored credential for that provider; in particular, `XAI_API_KEY` selects the metered `api.x.ai` API-key route and eclipses a stored xAI OAuth login, and `META_API_KEY` eclipses a stored Muse subscription login. |
| `MOA_CONFIG_DIR` | Moves everything moa stores about itself (default `~/.config/moa`): `config.json`, credentials, sessions, skills, memory, attachments. See [Running two instances](#running-two-instances) |
| `MOA_SERVE_TOKEN` | Shared secret for `moa serve` opt-in authentication; equivalent to `--token` (see [Web UI](./serve.md#security)) |
| `MOA_AUTOMATION_TOKEN` | Shared secret enabling the inbound [Automation API](./automation.md); equivalent to `--automation-token`. Separate from `MOA_SERVE_TOKEN` |
| `MOA_NO_UPDATE_CHECK=1` | Disables the best-effort GitHub release check for this process |
| `MOA_DEBUG_CACHE=1` | Prompt-cache diagnostics, off by default; set it in the service environment and restart. Logs one `request shape` line per request, a `request fingerprint` line per Anthropic request (first block that differs from the previous request, where the shared prefix ends, cache marks with their TTL, and whether the previous request is still a prefix — across runs too) and an `anthropic response` line with the `request-id`. Hashes, sizes and positions only: never message content, tokens or secrets. Failure logs are always on. The plan-quota percentage and reset of each window are always stored on the assistant message (`rate_limit`), flag or not; a request that fails without producing a message leaves no record |
| `MOA_ATTACHMENTS_DIR` | Base directory for `moa serve` attachment staging (default `/tmp/moa-<uid>`); detailed in [Web UI](./serve.md) |
| `MOA_SERVE_STATIC_DIR` | Serve the web UI from this directory instead of the build embedded in the binary; for frontend development (see [Web UI](./serve.md#frontend-development)) |

## Running two instances

Everything moa keeps about itself lives in one directory, `~/.config/moa` by
default. `MOA_CONFIG_DIR` moves all of it — config, credentials, sessions,
skills, memory, attachments — so two instances can run on one machine
without sharing anything:

```bash
MOA_CONFIG_DIR=~/.config/moa-work moa serve --port 8081
```

Each instance keeps its own API keys, model defaults, MCP servers and history.
The one thing outside it is the temporary staging area for web-UI attachments,
shared per user account and overridable with `MOA_ATTACHMENTS_DIR`.

The variable points moa at a *different* directory; it does not move what is
already in the old one. A fresh `MOA_CONFIG_DIR` therefore starts empty — no
credentials, no history, no skills — and the previous state stays untouched in
`~/.config/moa`. Copy across whatever you want to keep:

```bash
cp ~/.config/moa/auth.json ~/.config/moa-work/
```

If you were already setting `MOA_CONFIG_DIR` before moa 0.24, note that it used
to move only part of the state: credentials and attachments followed it, while
`config.json`, sessions and skills stayed in the home directory. Now
that all of it moves together, that leftover state is no longer read — move the
files you still want into the override directory.

### Two people on one machine

Give each person a Unix account instead. Separate accounts already separate
everything above, and the isolation is enforced by the operating system rather
than by moa: one account cannot read the other's credentials even if moa has a
bug.

Give each account its own checkout as well. A single checkout shared through
group permissions does not currently work: moa writes `<project>/.moa/` with
private permissions, so whoever triggers the first write owns it and the other
account can no longer read the project's `verify.json`, skills or script tools.

Moa is a single-user tool by design. It has no notion of who is asking: no
per-user permissions, no ownership on sessions, no way to scope what one
person's agent may touch. Sharing one moa between two people means sharing one
identity and one set of credentials, so keep the accounts separate rather than
expecting moa to tell them apart.

## `AGENTS.md`

Moa discovers `AGENTS.md` files from the working directory upward and from `~/.config/moa/`. Their content is injected into the system prompt as project instructions. This is the main way to give the agent persistent rules, preferences, conventions and prohibitions. Reusable workflows belong in skills and executable procedures in scripts or registered tools; do not put either category in memory.
