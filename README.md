<div align="center">

<img src=".github/banner.svg" alt="BlazeAI — Blazing-fast AI terminal agent, built for small contexts and minimal token use" width="100%">

[![Release](https://img.shields.io/github/v/release/mariusg0000/blazeai)](https://github.com/mariusg0000/blazeai/releases)
[![CI](https://github.com/mariusg0000/blazeai/actions/workflows/ci.yml/badge.svg)](https://github.com/mariusg0000/blazeai/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)
![Platform](https://img.shields.io/badge/platform-Linux%20amd64%20%7C%20arm64-informational)
[![License](https://img.shields.io/badge/license-MIT-green)](LICENSE)

</div>

**A personal AI agent engineered around one idea: every token must earn its
place.** One static Go binary, a system prompt you can read in one screen, a
handful of sharp tools, and a context-management design that lets a local model
with a 10–40k window do work other agents need 200k for. A separate
[skill depot](https://github.com/mariusg0000/blazeai-skill-depot) offers curated
skills BlazeAI can search and install on request.

In a [head-to-head code audit](#benchmark-code-audit) with the same model,
BlazeAI at a 50k context reported **78 findings against 59 (opencode) and 50
(Hermes Agent), in half the time, with almost 7× fewer tokens**.

## Quickstart

Linux amd64 or arm64, no sudo. Downloads the latest release, verifies its
checksum, and installs to `~/.local/bin`:

```bash
cd "$(mktemp -d)"
v=$(curl -fsSLI -o /dev/null -w '%{url_effective}' https://github.com/mariusg0000/blazeai/releases/latest); v=${v##*/v}
a=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
u=https://github.com/mariusg0000/blazeai/releases/download/v$v
curl -fsSLO "$u/blazeai_${v}_linux_$a.tar.gz" -O "$u/checksums.txt"
sha256sum -c --ignore-missing checksums.txt
tar xzf "blazeai_${v}_linux_$a.tar.gz" && bash install.sh
~/.local/bin/blazeai
```

The first run opens `/connect` to add a provider key or a local model server.
Later, from any terminal: `blazeai` or `blz`.

---

## What makes it different

BlazeAI grows by removing, not adding. Its goal is the lowest token use per
unit of useful work, so it shines on cheap API models, free tiers, and **local
models on your own hardware**.

| | BlazeAI |
|---|---|
| Fixed prompt cost | ~2.5k tokens: system prompt, all tool descriptions, builtin skill names |
| Context size | Built for 10–400k windows; threshold is a live setting (`/ctx`, Ctrl+Up/Down) |
| Long tasks | Compaction writes a plan checklist; the agent works through it on its own |
| Noisy work | Isolated workers; only a one-line outcome and a report path come back |
| Long-running work | Background jobs wake the agent when done: zero polling tokens |
| Prompt cache | Prefix-stable by construction; compaction reuses it, and Responses sends the system prompt as a first developer message, inside the cacheable prefix |
| Integrations (MCP) | On-demand skills: zero tokens until used |
| Specialized sub-agents | Skill-based: no agent registry; skills injected per launch |
| Runtime | One static binary; no Node, Python runtime, or container |

### Auto-tasking compaction

Compaction is a **working memory with a fixed structure** — Goal, Constraints,
Plan checklist, Findings, Current, Next step — and it drives the work. The
agent plans itself, tracks progress explicitly (`1.2 done`, `add 1.6 …`), and
resumes alone after every compaction, reusing the provider cache.
→ [specs/sessions/compaction.md](specs/sessions/compaction.md)

### The model always knows its room

Every call carries a marker like `[context: ~11k/15k tokens used, ~12 KB
free]`; workers and daemons also see `7m left`. The agent sizes reads before
making them and reports before its deadline. Large tool outputs are spilled to
files with their tail and clear guidance, never flooding the window.
→ [specs/sessions/context-limits.md](specs/sessions/context-limits.md)

### Workers that truly save context

One `worker` tool launches an isolated child agent per plan step, on the
configured worker model (`worker_model` in config), or the parent's current model when unset. Reports go to disk; the main agent holds only outcomes
and paths. Workers ask instead of guessing and keep compaction-proof notes.
→ [specs/runtime/worker.md](specs/runtime/worker.md)

### Specialized sub-agents, skill-based too

There are no agent types, definitions, or registry to configure. A worker
becomes a specialist the same way an MCP server becomes a skill: by passing
named skills, whose bodies are injected into the child prompt and survive
resume. Skills compose in plain text — a domain skill declares its related
skills and the delegation rule, and the main agent passes the set per task.
One generic child, specialized per launch; skill bodies cost no standing
prompt tokens, they enter only the child's prompt, only when delegated.
→ [specs/runtime/worker.md](specs/runtime/worker.md#x-skill-based-specialized-sub-agents)

### A second opinion, on demand

`/so` (or `Ctrl+O`) sends the last exchange to a separately configured advisor
model (`advisor_model`) — never a silent fallback to the main model. The advisor
reviews tool-free, can ask the main assistant to gather missing evidence first,
and its final opinion is stored in the session as binding for later turns; a
visible acting turn then applies it. `/so <text>` passes your own request to
the advisor, and an interrupted exchange resumes at the due step.
→ [specs/runtime/second-opinion.md](specs/runtime/second-opinion.md)

### Background jobs

`shell` and `worker` run in the background on request, up to 10 in parallel.
Results arrive as notifications that wake the agent; the console shows a live
lane per job.
→ [specs/runtime/background-jobs.md](specs/runtime/background-jobs.md)

### Token-frugal by construction

Machine-only text (worker tasks, reports, skills, summaries) is telegraphic;
skills are listed by name only; MCP servers become plain skills; images load
on request, resized; web pages arrive as clean text. The status bar shows
context use and cache hits.
→ [specs/prompts/prompts.md](specs/prompts/prompts.md),
[specs/prompts/skills.md](specs/prompts/skills.md)

### Benchmark: code audit

BlazeAI, opencode and Hermes Agent audited the same C#/.NET CAD/CAM codebase
(139 files, ~22.8k lines) with the same model (Muse Ember 1.1), read-only, each
writing a report with severity and evidence per finding.

| | Findings | Critical + High | Time | Total tokens |
|---|---|---|---|---|
| BlazeAI 20k | 52 | 18 | 8m40s | 4.5M |
| **BlazeAI 50k** | **78** | **12** | **4m10s** | **6.3M** |
| BlazeAI 300k | 78 | 22 | 7m50s | 18.9M |
| Hermes Agent 300k | 50 | 7 | 12m10s | 17.9M |
| opencode 300k | 59 | 11 | 8m00s | 43.5M |

- **9× more findings per token** than opencode at 50k.
- **Twice the critical and high findings** at 300k.
- **Even at 20k**, a fraction of the model's 1M window, a complete audit.

---

## Local models, first-class

`/connect` → *Local server* adds **llama.cpp, Ollama, LM Studio, vLLM**, or any
OpenAI-compatible URL. Capabilities are read from the server or declared by
you, the real server context is checked, one streaming request verifies the
model, and the status bar shows the live server context. Works fully offline,
with generous idle budgets for slow hardware.
→ [specs/providers/connect.md](specs/providers/connect.md)

## Models and providers

- **Five native protocols**: OpenAI Chat, OpenAI Responses, ChatGPT over OAuth
  (your subscription), Anthropic Messages, Google generateContent.
- **Curated, validated model catalog**: exact capabilities and reasoning levels
  per model. Every model `/connect` and `/model` offer resolves to a catalog
  adapter, and the ChatGPT client version also comes from the catalog, so it
  can change without a BlazeAI release.
  → [specs/catalog/catalog.md](specs/catalog/catalog.md)
- **Reasoning levels** cycled with `Ctrl+]`; **favorites** with `Ctrl+\`. Your
  model + effort pair and each favorite's persist across restarts.
- **Temporary model stages**: the main agent can switch itself to a saved
  favorite pair for one stage (`model_change`, always stating why), then
  restore your manual pair — the switch is not persisted and does not change
  the model workers inherit. → [specs/tools/tools.md](specs/tools/tools.md)
- **Byte-exact native replay** of signed thinking, with portable history across
  model switches. → [specs/providers/anthropic.md](specs/providers/anthropic.md)
- **Multi-account** with display aliases.
  → [specs/providers/aliases.md](specs/providers/aliases.md)

## Tools

Twelve focused tools for the main agent, described in plain files you can
read (`prompts/tools/*.md`): `shell`, `sudo_shell` (explicit, approval-gated
elevation), `read_file`, `write_file`, `replace_block` (atomic multi-edit),
`worker`, `jobs`, `compact`, `load_skill`, `web_fetch`, `web_search`,
`model_change` (temporary, stated-purpose model stage). Each acting call
states its purpose, so you see *why* it happens.
Secrets typed through `BLAZEAI_SECRET` reach only their process, never the
model. → [specs/tools/tools.md](specs/tools/tools.md),
[specs/tools/web.md](specs/tools/web.md)

## Three ways to run it, one core

- **Console** — fast raw-mode editor, streaming Markdown, pinned status bar,
  one-key session resume, and opt-in `/awake` sleep prevention for long turns
  and background jobs (your inhibitor script; BlazeAI picks no desktop
  backend). → [specs/console/console.md](specs/console/console.md),
  [sleep prevention](specs/console/sleep-prevention.md)
- **Telegram** — the same agent from your phone, photos included; transient
  network failures retry indefinitely instead of restarting the bridge and
  losing the running turn.
  → [specs/telegram/telegram.md](specs/telegram/telegram.md)
- **Daemons** — scheduled unattended runs from plain Markdown files, each a full
  agent that finishes cleanly before its deadline.
  → [specs/daemons/daemons.md](specs/daemons/daemons.md)
- **`blazeai exec`** — one-shot worker runs for external orchestrators.
  → [specs/runtime/exec.md](specs/runtime/exec.md)

## Engineering qualities

- **One static binary**, prompts and builtin skills embedded; starts in
  milliseconds.
- **Self-updating:** a background check at startup installs a newer GitHub
  release (verified download, in-place replacement; soft warning on failure,
  binary untouched).
  → [specs/runtime/auto-update.md](specs/runtime/auto-update.md)
- **Prompt rebuilt every call** from templates, your `AGENTS.md`/`CLAUDE.md`
  and `user-info.md`: edits apply on the next call.
- **Precise errors** on missing or invalid configuration: predictable behavior.
- **Crash-safe state**: every file written atomically.
  → [specs/platform/atomic-writes.md](specs/platform/atomic-writes.md)
- **Local-first and transparent**: readable JSON sessions and Markdown reports
  under `~/blazeai/`. → [specs/sessions/storage.md](specs/sessions/storage.md)
- **Fully specified**: every subsystem has a verified specification in
  [specs/specs.md](specs/specs.md).

## Security model

Built for technical users: the agent acts with your user's rights, with no
per-step confirmations. **Sudo** is explicit, never sniffed from command text:
only the approval-gated `sudo_shell` tool of the console and Telegram main
agents can elevate — workers, `blazeai exec`, and daemons never get it — and
it still needs your approval per command, with the password typed hidden and
kept out of the session; on Telegram it is approved with inline buttons when
the bridge has a `sudo_password` configured. **Secrets and API keys** bypass
the model. Prompts treat files and tool output as data. For isolation, run it
in a container, VM, or dedicated account.
→ [specs/runtime/core.md](specs/runtime/core.md)

---

## Usage

```bash
blazeai            # new session in the current directory
blazeai -c         # continue the last cleanly closed session
blazeai -r         # resume the most recent session
blazeai -telegram <instance>   # run a Telegram bridge
blazeai -daemons               # run the daemon scheduler
blazeai -sync-models           # update the model catalog
```

Console commands: `/connect`, `/model`, `/search`, `/ctx`, `/cd`, `/new`,
`/kill`, `/so`, `/awake`, `/exit`. Shortcuts and details:
[specs/console/console.md](specs/console/console.md).

Configuration, daemons, Telegram bridges, MCP servers, and skills are managed
from inside a conversation by builtin skills — just ask: *"add the GitHub MCP
server"*, *"schedule a daily inbox summary at 9:30"*. Extra skills live in the
[skill depot](https://github.com/mariusg0000/blazeai-skill-depot): search its
catalog first, install on request.
→ [specs/platform/config.md](specs/platform/config.md)

## Development

```bash
go run .
go build -o /tmp/blazeai .
```

CI checks and release packaging: [`.github/workflows/ci.yml`](.github/workflows/ci.yml),
[specs/platform/architecture.md](specs/platform/architecture.md).

## License

[MIT](LICENSE).
