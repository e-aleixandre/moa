<p align="center">
  <img src="docs/assets/moa.svg" width="140" alt="Moa logo: a moa bird, the mascot of the Moa self-hosted coding agent" />
</p>

<h1 align="center">Moa — Self-Hosted Coding Agent for Desktop &amp; Mobile</h1>

<p align="center">
  <strong>Your coding agent runs on your machine. Steer it from anywhere.</strong><br/>
  Sessions live on the server where your code is; open them from a browser, your phone, or the native app.
</p>

<p align="center">
  <a href="https://github.com/e-aleixandre/moa/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/e-aleixandre/moa?color=fab387&label=release" /></a>
  <a href="LICENSE"><img alt="MIT License" src="https://img.shields.io/github/license/e-aleixandre/moa?color=cba6f7" /></a>
  <a href="go.mod"><img alt="Built with Go" src="https://img.shields.io/github/go-mod/go-version/e-aleixandre/moa?color=89b4fa" /></a>
  <a href="https://letmoa.run"><img alt="Website: letmoa.run" src="https://img.shields.io/badge/web-letmoa.run-a6e3a1" /></a>
</p>

<p align="center">
  <a href="https://letmoa.run">Website</a> ·
  <a href="https://letmoa.run/tour/">Tour</a> ·
  <a href="https://github.com/e-aleixandre/moa/releases/latest">Download</a> ·
  <a href="https://apps.apple.com/app/id6811558229">iOS app</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#why-moa-instead-of-a-terminal-coding-agent">Why Moa</a> ·
  <a href="#security">Security</a> ·
  <a href="#documentation">Documentation</a>
</p>

Moa is an open-source, self-hosted AI coding agent with a web and mobile interface. It
works on the machine that already has your repositories, shell and toolchain, and keeps
running when you walk away — so you can follow, answer and redirect it from a desktop
browser or a phone.

```bash
curl -fsSL https://letmoa.run/install.sh | sh   # or: go install github.com/e-aleixandre/moa/cmd/moa@latest
moa --login anthropic && moa serve               # → http://127.0.0.1:8080
```

Prefer a binary? Grab one from [GitHub Releases](https://github.com/e-aleixandre/moa/releases/latest).
Full steps are in [Quick start](#quick-start).

<p align="center">
  <img
    src="docs/assets/readme-desktop-live-preview.png"
    alt="Moa desktop web UI: project owners in the sidebar, a coding-agent conversation, and a trail page from a local dev server in Live Preview with Inspect"
    width="1050"
  />
  <br/>
  <em>Moa on desktop: project owners, the session, and the app being built in Live Preview — side by side.</em>
</p>

## Why Moa instead of a terminal coding agent?

Terminal agents such as Claude Code or OpenCode are great at the keyboard. Moa is for when
real work has to continue while you are not at it:

- **Sessions that outlive your terminal.** The agent runs as a server on your machine;
  close the laptop, open the same session from your phone.
- **Project Owners.** A standing agent per codebase with its own memory (a book of
  decisions and notes) that directs sessions — and can talk to other owners
  ([docs](docs/owners.md)).
- **Desktop and mobile, same workspace.** A browser UI with a multi-pane grid, plus a
  native app: [iOS on the App Store](https://apps.apple.com/app/id6811558229) and [Android APK](https://github.com/e-aleixandre/moa/releases) ([docs](docs/mobile.md)).
- **For you.** One inbox for everything waiting on you: questions, permission
  prompts and finished work, answered from desktop or phone.
- **[Quick terminal](docs/serve.md#quick-terminal).** Type or dictate a request without
  starting a session. Watch each command and its result as Moa works. The model can
  run local reads and explicitly requested, easily reversible local changes on its own.
- **Live Preview with Inspect.** Look at the dev server the agent is running, tap an
  element, and tell it what to change.
- **Voice calls.** Talk 1-to-1 with your owners when typing is not an option.
- **Passwords kept out of the chat.** When a command or a page needs a password, you
  type it on a card; it goes straight to the terminal (or the page) and is redacted as
  `[secret]` in the output and transcript. Read the command on the card first: it still
  receives the value ([docs](docs/tools.md#passwords-for-one-action)).
- **Remote MCP.** Let Claude, Grok or any MCP client act in Moa as you — read, answer,
  redirect, `watch` sessions and receive webhooks. Answers record the client
  (`Via <client>`) ([docs](docs/automation.md#remote-mcp-control)).
- **Your provider, your keys.** Claude, ChatGPT, Gemini (via Antigravity), SuperGrok, Meta
  and any MCP server — with your subscription or API keys — plus other agents such as
  OpenCode through ACP.

<p align="center">
  <img
    src="docs/assets/readme-for-you.png"
    alt="Moa For you inbox on desktop: questions from different project owners, one of them open with what each option means and the one the agent recommends"
    width="1050"
  />
  <br/>
  <em>For you: everything that is waiting on you, from every owner, with what each option means.</em>
</p>

<p align="center">
  <img
    src="docs/assets/readme-owners-talking.png"
    alt="Two Moa project owners, Ridgeline and Forecast API, agreeing on a time zone between themselves in the web UI"
    width="1050"
  />
  <br/>
  <em>Owners ask each other before changing a contract — and you can read the whole exchange.</em>
</p>

<p align="center">
  <img
    src="docs/assets/readme-owner-book.png"
    alt="Moa owner Book: a decision file the owners wrote together, shown read-only beside the conversation"
    width="1050"
  />
  <br/>
  <em>What the owners agree on lands in their Book, where you can read it.</em>
</p>

## Where it comes from

> **“I did not build Moa to replace my computer. I built it because I could not always be at one.”**

At some point my life stopped giving me long stretches at a desk. Some days I had two hours at the computer; some days, one. I tried the existing answers — remote-control apps for coding agents got me halfway, but sooner or later something always forced me back to the physical machine: a stuck process, an environment to bring up, a result I could not see from my phone.

So I built Moa. The agent lives on the machine where my code, repositories, and tools already are, and I steer it from wherever I am. In a normal day it works in a Git worktree, brings up the project's Docker environment, runs the builds and tests, drives the app with Playwright and sends me screenshots as evidence, or exposes a port so I can try the result myself. When a 500 shows up in production, it investigates and we fix it together — from my phone.

As I write this, I have not opened my laptop in three weeks, and I am putting in full days of real development work.

The point is not to turn a phone into a tiny laptop. It is to stay in the loop while real development work happens on the machine built for it.

Moa separates **where the agent works** from **where you steer it**. Run it on a workstation or development server that already has your repositories and toolchain, then open the same workspace in a browser. Start a task at your desk, check its progress from your phone, answer a permission request, or redirect the session without moving the project to another machine.

## The development machine stays put. You do not have to.

A phone is not the best place to edit a codebase line by line. It is a very good place to
stay in the loop.

Moa's mobile interface lets you return to the same server-side sessions, see what the agent
is doing, answer questions or permission prompts, send new direction, and stop or resume work.
The repository, dependencies, credentials, and running processes remain on the development
machine.

<p align="center">
  <img
    src="docs/assets/readme-mobile-for-you.png"
    alt="Moa on a phone: a question open over its conversation, with two options and the one the agent recommends"
    width="260"
  />
  <img
    src="docs/assets/readme-mobile-owner-thread.png"
    alt="Moa on a phone showing a conversation between two project owners"
    width="260"
  />
  <br/>
  <em>The same server-side sessions on your phone — answer a question over its conversation without reopening the laptop.</em>
</p>

## See the work, not just a chat transcript

Agent work quickly becomes more than one stream of messages. Moa can keep several sessions
open in a pane grid, use a different model for each one, and show tool activity, delegated
agents, usage, and attention state alongside the conversation.

The goal is not to make you watch more logs. It is to make it obvious what is running, what
finished, and what needs you.

<p align="center">
  <img
    src="docs/assets/readme-session-grid.png"
    alt="Moa multi-session grid showing several coding-agent sessions in panes, each with its own model and attention state"
    width="1050"
  />
  <br/>
  <em>Parallel sessions in a pane grid: what is running, what finished, and what needs you.</em>
</p>

## Look at the app, not only at the diff

When the agent is building a web interface, the only honest way to judge its work is to
look at the app. But the development server runs on the machine where the agent works —
a port you cannot reach from a phone.

**Live Preview** puts that development server inside the conversation: pick a viewport
width (390, 768, 1280 or fit), pinch to zoom, and watch the agent's activity float over
the app instead of hiding it. Turn on **Inspect** and tap any element: you write — or
dictate — what should change, and the agent receives your sentence together with an exact
handle on the element you meant, page and selector included.

<p align="center">
  <img
    src="docs/assets/readme-mobile-live-preview.png"
    alt="Moa Live Preview on a phone: a local dev server's trail page opened in the app, with the Inspect toolbar"
    width="260"
  />
  <br/>
  <em>Point at the button, say what is wrong with it. The agent gets the element, not a description of it.</em>
</p>

When you load a URL in the panel, Moa starts a proxy that injects the inspector, so your
project needs no changes and Moa needs no restart; `moa serve --preview-port …` only
presets its port. It is for **your own development servers**: the previewed app runs at
the proxy's origin, and only loopback, private and tailnet addresses are accepted. See the
[Live Preview guide](docs/serve.md#live-preview).

## Why self-host the agent?

Moa runs on infrastructure you control rather than uploading your repository to a
Moa-operated service.

- **Use the environment you already have.** The agent works with the repository, shell,
  compilers, containers, and project tools installed on the host.
- **Choose your own access boundary.** Keep it on localhost, reach it through a private
  network such as Tailscale, or place it behind your own authenticated reverse proxy.
- **Keep operational state on your machine.** Session history, configuration, credentials,
  and project memory are stored by your Moa installation.
- **Use the provider you choose.** Moa talks to Anthropic, OpenAI, xAI or Meta from your
  machine and does not add a separate hosted agent service in between.

Self-hosted does **not** mean offline: prompts, selected code or file content, and tool results
needed by the model are sent to the provider you configure. Review that provider's data
policies and use Moa's permission and path controls for the level of access you want.

## Built for a real development loop

- **Work with the whole project.** Moa can inspect and edit files, run shell commands,
  execute tests, search the repository, and use the development tools available on the host.
- **Stay in control.** Choose `ask`, AI-evaluated `auto`, or permissive `yolo` permissions,
  combine them with path scoping, and use checkpoints, budgets, and run limits.
- **Delegate and parallelize.** Run multiple sessions or let an agent spawn synchronous or
  asynchronous subagents whose activity can be inspected live.
- **Exchange real artifacts.** Attach images, PDFs, source files, and other inputs; the agent
  can return downloadable files as [Artifacts](docs/serve.md#files-sent-by-the-agent), rich
  Markdown, images, and sandboxed HTML previews.
- **Bring your own workflow.** Add MCP servers (remote ones can sign in with OAuth), custom
  script tools, verification commands, reusable skills, and project instructions through
  `AGENTS.md`.

<p align="center">
  <img
    src="docs/assets/readme-subagent-detail.png"
    alt="Inspecting a delegated subagent's own conversation, tool calls, and result"
    width="1050"
  />
  <br/>
  <em>Delegated work stays inspectable: each subagent has its own conversation, tools, and result.</em>
</p>

For the complete capability reference, see the
[Overview](docs/overview.md), [Tools](docs/tools.md), and
[Configuration](docs/configuration.md) documentation.

## Use the provider you already have

Moa supports Anthropic, OpenAI, Gemini (through Antigravity), xAI and Meta.

You can authenticate with a **Claude Pro or Max**, **ChatGPT Plus/Pro**, **SuperGrok/X**
or **Muse** subscription through OAuth, without configuring a separate API key for the
main agent. Anthropic, OpenAI, xAI and Meta API keys are supported as well. Model
availability and usage limits remain those of the provider account you use.

Add or override models with `custom_models`, or connect an OpenAI-compatible endpoint
with `custom_providers` (Chat Completions or Responses). Both are [global settings](docs/configuration.md#custom-models-and-openai-compatible-providers).

[Web search](docs/tools.md#web-search) is independent of the model you choose. By default,
`web_search` tries connected ChatGPT, Claude or SuperGrok plans before a configured
search API (`exa`, `brave`, `tavily` or `searxng`). You can limit it to plans, select
one API or turn it off.

## Quick start

Install the latest release:

```bash
curl -fsSL https://letmoa.run/install.sh | sh
# or with Homebrew:
brew install e-aleixandre/tap/moa
```

Prebuilt binaries are also available from
[GitHub Releases](https://github.com/e-aleixandre/moa/releases/latest), and `moa update`
replaces an installed binary with the latest release. To build from source,
you need Go 1.26+ and Node.js/npm for the embedded web frontends:

```bash
git clone https://github.com/e-aleixandre/moa.git
cd moa

make fe-install
make build
# → ./bin/moa  (put it in your PATH, or use ./bin/moa in the commands below)
```

Authenticate with an existing subscription:

```bash
moa --login anthropic   # Claude Pro/Max OAuth
moa --login openai      # ChatGPT Plus/Pro OAuth, or choose an API key
moa --login xai         # SuperGrok/X OAuth device flow
moa --login meta        # Muse subscription OAuth device flow
```

Or provide an API key directly:

```bash
export ANTHROPIC_API_KEY="..."
# or:
export OPENAI_API_KEY="..."
# or:
export XAI_API_KEY="..."
# or:
export META_API_KEY="..."
```

Start the web UI:

```bash
moa serve
# → http://127.0.0.1:8080
```

To reach Moa from a phone, put the server and phone on the same private network. For example,
with Tailscale:

```bash
export MOA_SERVE_TOKEN="<a-long-random-secret>"
moa serve --host 0.0.0.0
```

Open the server's Tailscale IP from the phone. See the
[Web UI security guide](docs/serve.md#security) for the token URL, MagicDNS
`--allowed-hosts`, TLS, and reverse-proxy guidance.

For complete installation, authentication, and first-run instructions, see the
[Quickstart](docs/quickstart.md).

## Security

`moa serve` binds to `127.0.0.1` by default, but it does **not** enable authentication by
default. Anyone who can reach an unauthenticated Serve port can control its agents.

For remote access:

1. Prefer localhost, Tailscale, or another private network boundary.
2. Set `--token` or `MOA_SERVE_TOKEN` in addition to that boundary.
3. Configure `--allowed-hosts` when accessing Moa through a hostname.
4. Use TLS when the deployment or paired-device flow requires it.
5. Do not expose an unauthenticated Moa port to a network.

The token is defense in depth, not a replacement for an appropriate network boundary. Read
[the full security documentation](docs/serve.md#security) before exposing Serve beyond localhost.

## Prefer the terminal?

The browser and the headless CLI share the same agent core and session model.

```bash
moa -p "fix the tests"    # one-shot, headless
```

See the [CLI Reference](docs/cli.md).

## Documentation

The docs are published, searchable, at **[letmoa.run/docs](https://letmoa.run/docs/)**. They are
the same markdown that lives in `docs/` here, so either place works:

| Document | Reference |
|---|---|
| [Overview](docs/overview.md) | Capabilities, interfaces, runtime flow, and storage |
| [Quickstart](docs/quickstart.md) | Requirements, build, authentication, first run, and troubleshooting |
| [Web UI](docs/serve.md) | Serve, panes, mobile use, attachments, voice, and security |
| [CLI Reference](docs/cli.md) | Commands, flags, model aliases, thinking levels, and fast mode |
| [Configuration](docs/configuration.md) | Config files, permissions, sandboxing, models, and MCP |
| [Tools](docs/tools.md) | Built-in tools, custom tools, subagents, and verification |
| [Automation](docs/automation.md) | Inbound HTTP API for webhooks, cron and CI, with callbacks |
| [Project owners](docs/owners.md) | A standing agent per codebase that keeps its book and directs its sessions |
| [Native app](docs/mobile.md) | The iOS ([App Store](https://apps.apple.com/app/id6811558229)) and Android app: pairing, notifications, sharing and, on iOS, saved passwords |
| [Pulse](docs/pulse.md) | The iOS voice companion and the Serve contract behind it |
| [Recipe: Linear](docs/recipes/linear.md) | Assign a Linear issue to Moa and get the result back as a comment |
| [Architecture](docs/architecture.md) | Package map, event bus, and runtime design |
| [Releases](docs/releases.md) | Versioning, release process, and update checks |

## License

Moa is available under the [MIT License](LICENSE).
