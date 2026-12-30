# CLI Reference

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `-p` | | Prompt text, or `@file` to read from file. Without it, the prompt is read from piped stdin |
| `-model` | `sonnet` | Model alias or `provider/model-id` |
| `-thinking` | `medium` | `off`, `low`, `medium`, `high`, `xhigh` — see [Thinking levels](#thinking-levels) |
| `-max-turns` | 0 | Max agent turns per run. `0` uses `max_turns` from config (unlimited if unset) |
| `-max-budget` | from config | Max USD spend per run, subagents included (`-1` sentinel = use `config.json`; an explicit `0` means unlimited) |
| `-yolo` | false | Disable sandbox and all permissions |
| `-permissions` | from config | `yolo`, `ask`, `auto`. A one-shot run has nobody to approve, so a call that would ask is denied: cover what the run needs with `-allow` |
| `-permissions-model` | | Model for `auto` mode evaluator |
| `-path-scope` | derived | `workspace` or `unrestricted` |
| `-allow` | | Permission pattern (repeatable), e.g. `"Bash(go:*)"` |
| `-allow-path` | | Allow extra directory outside workspace (repeatable) |
| `-output` | `text` | `text` or `json` (JSON-lines) |
| `-login` | | `anthropic`, `openai`, `xai` (SuperGrok/X OAuth device login), `meta` (Muse OAuth device login), `openai-transcribe` |
| `-logout` | | Remove stored credentials for provider |

### JSON-lines output

`-output json` emits one JSON object per line: lifecycle, message updates, tool
execution, progress and errors.

It also reports what the run **cost**, so a benchmark or a cost ledger does not
have to reconstruct spending from session files:

- `message_usage` — one line per completed assistant message, with `role`
  (`main` or `subagent`), `subagent_id` for a child, `provider`, `model`, the
  token fields (`input`, `output`, `cache_read`, `cache_write`) and `cost_usd`.
- `subagent_end` — the child's terminal `cost_usd`. A resumed child's figure covers
  its whole history, so when it differs from what the run itself spent the line
  also carries `run_cost_usd`; only that enters the `summary` total.
- `summary` — the run total `cost_usd`, the aggregate `usage`, and `by_model`
  entries split by provider, model and role, each with its `messages` count,
  tokens and cost.

Tool and compaction telemetry is also available:

- `agent_start` advertises `subagent_tools` and `compaction_usage` in its
  `telemetry` list, so consumers can distinguish an older CLI from a run with
  no child tool calls.
- `tool_execution_start` and `tool_execution_end` include `subagent_id` for
  a child's tools; main-agent tool events have no child ID.
- `compaction_end` includes `summarizer` metadata when available, with token
  fields only when a call reported usage. Background summaries also carry
  `background: true` and `job_id`.
- `compaction_usage` reports a background summary call's token usage under
  the same `job_id`, even if its summary is later discarded.

```jsonl
{"type":"message_usage","role":"main","provider":"anthropic","model":"claude-sonnet-5","input":1204,"output":318,"cache_read":8192,"cache_write":0,"cost_usd":0.008}
{"type":"summary","turns":2,"tools_completed":3,"files_touched":["main.go"],"elapsed_seconds":41,"cost_usd":0.0143,"usage":{"input":1600,"output":420,"cache_read":8192,"cache_write":0},"by_model":[{"provider":"anthropic","model":"claude-sonnet-5","role":"main","messages":2,"input":1600,"output":420,"cache_read":8192,"cache_write":0,"cost_usd":0.0143}]}
```

The main run's cost comes from the run's own total and children's from their
terminal run cost, so no dollar is counted twice. Costs are rounded to the
micro-dollar, well below any provider's billing granularity.

## Version subcommand

```bash
moa version   # or: moa --version, moa -v
```

Prints the version, commit, and build date.

## Update subcommand

```bash
moa update           # download, verify, and install the latest release
moa update --check   # only report current vs latest, install nothing
```

| Flag | Default | Description |
|------|---------|-------------|
| `--check` | false | Report whether an update is available without installing it |

Downloads the release archive for your platform, verifies its SHA-256 against
the release `checksums.txt`, and replaces the running binary in place. It never
restarts anything: restart Moa yourself afterwards.

Binaries installed through Homebrew or Nix are refused with a pointer to the
package manager (`brew upgrade moa`). If the binary's directory is not writable,
the command fails with a clear message rather than escalating privileges.
Unlike the passive update notice, `moa update` ignores `MOA_NO_UPDATE_CHECK`:
it is an explicit request.

## Serve subcommand

```bash
moa serve [--host 127.0.0.1] [--port 8080] [--model sonnet] [--token <secret>] [--allowed-hosts <names>]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--host` | `127.0.0.1` | Bind address (use `0.0.0.0` for remote access) |
| `--port` | `8080` | HTTP port |
| `--model` | `sonnet` | Default model for new sessions |
| `--token` | | Shared secret for opt-in auth (or `MOA_SERVE_TOKEN`). When set, requests need a valid session cookie or `?token=<secret>` |
| `--automation-token` | | Shared secret enabling the [Automation API](./automation.md) (or `MOA_AUTOMATION_TOKEN`), presented as `Authorization: Bearer <secret>`. Separate from `--token`; without it those routes do not exist |
| `--allowed-hosts` | | Comma-separated extra Host names accepted by the anti DNS-rebinding check (localhost/IP literals always allowed; e.g. a Tailscale MagicDNS name) |
| `--preview-port` | `0` | Initial local port for the [Live Preview proxy](./serve.md#the-live-preview-proxy). With `0`, Moa suggests its own port plus one. The listener binds `127.0.0.1` on first use and closes when the preview does |
| `--preview-public-url` | | Legacy fallback for API clients that do not send their own address. The web UI derives the address per browser from Moa's host and the listener port; this flag is not required |
| `--pprof-addr` | | Optional loopback `IP:port` (such as `127.0.0.1:6060` or `[::1]:6060`) for an isolated [runtime `pprof` listener](./serve.md#runtime-profiling). Disabled when empty; non-loopback and wildcard addresses are rejected, and nothing is registered on the main HTTP port |

See [Web UI](./serve.md) for details.

## Hooks subcommand

```bash
moa hooks add <source> --project DIR [--when-none inbox|create] [--when-many inbox|latest] [--model M --thinking T --yolo] [--autorun]
moa hooks add <source> --session ID
moa hooks add <source> --owner ID_OR_NAME
moa hooks add <source> --inbox
moa hooks list [--show-secrets]
moa hooks rm <source>
```

| Flag | Default | Description |
|------|---------|-------------|
| `--project` | | Target a project directory (`{project: DIR}`) |
| `--session` | | Target a live session id (`{session: ID}`) |
| `--owner` | | Target a [project owner](./owners.md) by id or name (stored as `{owner: ID}`): events go to the owner's conversation |
| `--inbox` | false | Leave events in the inbox |
| `--when-none` | `inbox` | When the project has no live session: `inbox` or `create` |
| `--when-many` | `inbox` | When the project has several live sessions: `inbox` or `latest` |
| `--model` | | Model for `when-none=create` |
| `--thinking` | | Thinking level for `when-none=create` |
| `--yolo` | false | Create sessions in yolo permission mode |
| `--autorun` | false | Start a turn on delivery to an idle session. Off by default: the event is recorded without running |
| `--show-secrets` | false | `list` only: print the full `/hooks/<source>/<secret>` path |

`add` needs exactly one of `--project`, `--session`, `--owner` or `--inbox`.

To change a source without changing its URL, use **Events → Hooks** in the web UI:
`add` on an existing source replaces its secret.

`add` generates a 32-byte url-safe secret, writes it to the global config, and
prints the hook path on its own line, preceded by `Hook URL path (contains the
secret; store it in the provider now):`. See [Event hooks](./automation.md#event-hooks).

## Model aliases

| Alias | Resolves to |
|-------|------------|
| `sonnet` | `claude-sonnet-5-6` |
| `opus` | `claude-opus-5-6` |
| `haiku` | `claude-haiku-5-5` |
| `fable` | `claude-fable-5-2` |
| `astra` | `gpt-6.3-astra` |
| `grok` | `grok-4.7` (xAI) |
| `grok-4.7-build` | `grok-4.7` (the subscription backend's name for it) |
| `muse` | `muse-spark-1.3` (Meta) |
| `gemini` | `antigravity` (Gemini through the Antigravity CLI, `agy acp`, signed in with your Google plan) |
| `neon` | `agy.gemini-4-neon` (Antigravity model; resolves once agy's model list has been learned) |
| `carbon` | `agy.gemini-4-carbon` (Antigravity model; resolves once agy's model list has been learned) |
| `hydrogen` | `agy.gemini-4-hydrogen` (Antigravity model; resolves once agy's model list has been learned) |
| `sol` | `gpt-6.2-sol` |
| `terra` | `gpt-6.1-terra` |
| `luna` | `gpt-6-luna` |

`daybreak` (and the retired `gpt-daybreak-blue-latest`) means `gpt-6-sol` with the Daybreak mode on; it needs Daybreak provisioning and the ChatGPT plan login. In `subagent_allowed_models` it allows GPT-6 Sol with Daybreak.

The selector and the owner's `sessions` tool (`action="models"`, optional `provider` and substring `query`) show current models. Use the exact spec shown with `action="new"`. A bare search such as `deepseek abliterated` also works if all words match whole segments of just one visible model's ID or name. Exact IDs, aliases and provider routes take precedence. Ambiguous searches list the matching specs instead of picking one.

Retired models remain resolvable by ID for saved settings, history and costs. The old aliases `codex`, `codex-spark`, `codex-5.2`, `gpt-6`, `gpt-5.6`, `gpt5`, `gpt5-mini`, `gpt5.5`, `grok-4.6-build`, `grok-4.5-build` still resolve for compatibility. Models without an alias include `muse-ember-1.0` and `muse-spark-1.3-contributor` (cheaper, but Meta trains on its prompts). For provider-prefixed IDs such as `xai/<model-id>` outside the catalog, supply context limits and pricing through [custom models](./configuration.md#custom-models-and-openai-compatible-providers) to enable context management and cost estimates.

## Thinking levels

`off`, `low`, `medium`, `high`, `xhigh` are the canonical levels, but what a
model does with them differs:

- **xAI Grok** requires reasoning: `off`/`low` collapse to `low`, `xhigh` to
  `high`. Only `low`, `medium`, `high` are distinct there.
- **Meta Muse Spark** always reasons: `off` becomes `low`.
- **Claude Fable 5, Fable 5.1, Fable 5.2, Opus 5.5, Opus 5.6 and Sonnet 5.6** think on
  every turn. `off` is not a real setting for them: it runs at the model's
  default effort (`high` on Fable, `medium` on Opus and Sonnet), and the web
  selector hides the option.
- **Claude Sonnet 5.5** cannot turn thinking fully off. `off` sends its lowest
  setting, `between_tools`: no up-front thinking, only short progress notes
  between tool calls, at the default `high` effort.
- **Claude Haiku 5.5** (`claude-haiku-5-5`, 1M-token context, up to 128K tokens
  of output) thinks adaptively at `medium` effort by default and accepts `xhigh`;
  `off` sends `disabled`, which the API accepts up to `high` effort. It costs
  $0.10 / $0.50 per million input / output tokens for prompts up to 100K tokens;
  above that the whole request is priced at $0.50 / $2.50.
- **`xhigh`** is its own effort level on every Anthropic model except Haiku
  4.5, which caps it at `high`. OpenAI models accept `xhigh` as its own
  effort level. On **GPT-6 Astra**, **GPT-6.1 Sol**, **GPT-6.1 Terra**,
  **GPT-6.2 Astra**, **GPT-6.2 Sol** and **GPT-6.3 Astra**, the five UI positions map to `low`,
  `medium`, `high`, `xhigh`, and `max` respectively, so `off` is the lowest
  reasoning effort rather than disabled reasoning.

## Fast mode

Fast mode buys premium speed at a premium price on the same model. It is a
per-session switch in the web UI (`GET`/`PATCH /api/sessions/{id}/fast`), not a
CLI flag, and only some models can serve it:

| Provider | Models that support it | What it costs |
|---|---|---|
| Anthropic | Opus 5.5, Opus 5, Opus 4.8 and Fable 5.2 (not Opus 5.6) | 2.5× faster, billed as separate usage credits |
| OpenAI | `gpt-6.3-astra`, `gpt-6.2-astra`, `gpt-6.2-sol`, `gpt-6-astra`, `gpt-6.1-sol`, `gpt-6.1-terra`, `gpt-6-sol`, `gpt-6-luna` | Fast mode, 2× the token rate |
| OpenAI | `gpt-5.6-sol` | up to 2.5× faster, burns credits 2× |
| OpenAI | `gpt-5.6-terra`, `gpt-5.6-luna`, `gpt-5.4-mini`, `gpt-5.3-codex` | Fast mode, burns credits 2× |
| OpenAI | `gpt-5.5` | Fast mode, burns credits 2.5× |
| xAI | the whole catalogue | priority queue, 2× the token rate |

Turning it on for a model that cannot serve it is not an error: the setting is
not stored, and the session stays at standard speed.

The session cost (`cost_usd`, the budget guardrail) charges a fast request at
the provider's premium: 2× the standard rate on Anthropic (for example $8/$40 per MTok on
Opus 5.5 and $10/$50 on Opus 5 and 4.8, cache multipliers on top), 2.5× on `gpt-5.5` and 2× on every other supported OpenAI
model, and 2× on xAI. The multiplier applies only
to turns the provider actually served at the premium tier — Anthropic reports
`usage.speed`, OpenAI and xAI echo `service_tier` — so a turn that fell back to
standard speed is billed as standard.

## Examples

```bash
# one-shot prompt
moa -p "fix flaky tests"

# explicit provider/model
moa -model openai/gpt-6.2-sol -p "optimize this query"

# Grok 4.7 with its supported thinking levels
moa -model grok -thinking high -p "review this change"

# budget-limited run
moa -max-budget 0.50 -p "refactor auth module"

# permissions with allow patterns
moa -permissions ask -allow "Bash(go:*)" -allow "Write(*.go)" -p "fix the build"

# allow access to extra directory
moa -allow-path /tmp/shared-data -p "summarize the reports in /tmp/shared-data"

# web UI on the network
moa serve --host 0.0.0.0 --port 8080
```
