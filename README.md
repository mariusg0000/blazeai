# BlazeAI

```text
┌────────────────────────────────────────────────┐
│    BlazeAI — Blazing-fast AI terminal agent    │
│ Built for small contexts and minimal token use │
└────────────────────────────────────────────────┘
```

**A personal AI agent engineered around one idea: every token must earn its
place.** One static Go binary, a system prompt you can read in one screen, a
handful of sharp tools, and a context-management design that lets a local model
with a 10–40k window do work other agents need 200k for.

In a real test, BlazeAI produced a **decent code audit of a large project while
running with a context threshold of only 15k tokens**. Not by truncating, but by
design: planning, delegation, disk-backed reports, and a compaction mechanism
that turns the session summary into a self-maintained task list. In a
[head-to-head audit benchmark](#benchmark-code-audit) against opencode and
Hermes Agent with the same model, BlazeAI at a 50k context reported **78
findings against 59 and 50, in half the time, with almost 7× fewer tokens**
than opencode; at 300k it found **22 critical or high against 11 and 7**.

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
Later, from a new terminal: `blazeai` or `blz`. Details: [Install](#install).

---

## Where BlazeAI stands

The personal-agent space is crowded: Hermes Agent, Goose, OpenClaw, PicoClaw,
NanoClaw, and many more. Most of them grow by adding — more tools, more
integrations, more prompt scaffolding, bigger context windows. BlazeAI grows by
removing. Its design goal is the lowest possible token use per unit of useful
work, so it runs well on cheap API models, on free tiers, and on **local models
served by llama.cpp, Ollama, LM Studio, or vLLM on your own hardware**.

| Concern | BlazeAI's approach |
|---|---|
| Fixed prompt cost | ~2.5k tokens for system prompt, all tool descriptions, and builtin skill names together; skills listed by name only |
| Context size | Built for 10–400k windows; the threshold is a live setting (`/ctx`, Ctrl+Up/Down) |
| Long tasks | Compaction writes a plan checklist; the agent auto-tasks itself through it |
| Noisy work | Isolated worker sub-agents; only a one-line outcome and a file path return |
| Long-running work | Shell commands and workers run as background jobs; results wake the agent, no polling turns |
| Time limits | Workers and daemons see their remaining time in the context marker and report before the deadline |
| Large outputs | Measured against free context; spilled to files instead of flooding the window |
| Prompt cache | Prefix-stable by construction: history is never rewritten, compaction reuses the cache |
| Integrations (MCP) | Turned into on-demand skills: zero tokens until used |
| Model knowledge | Curated, validated catalog; capabilities are never guessed |
| Runtime | One static binary, no Node, no Python runtime, no container required |
| Failure mode | Precise errors, never silent fallbacks |

---

## Built for small contexts

### Auto-tasking compaction

Most agents compact by "summarizing the conversation". BlazeAI's compaction is a
**working memory with a fixed structure**, and it drives the work:

```text
## Goal          the session's overall goal
## Constraints   still-valid user instructions, decisions, prohibitions
## Plan          a checklist: - [ ] 1. task / - [ ] 1.1 step / [X] done — result / [!] blocked
## Findings      verified facts with exact paths; worker reports cited as M<n>
## Current       the item in progress, working values, open questions
## Next step     the single concrete action still required
```

- **The agent plans itself.** For multi-step work the main agent first gathers
  only what the plan needs, states the split in one line, and calls `compact`
  *before* the first work step. The summary then holds the plan as a checklist,
  split along the real structure of the work (directories, modules, files) down
  to units one worker can read completely.
- **Plan progress is explicit.** The agent states `1.2 done: <result>`,
  `1.3 split into …`, `drop 1.4`, `add 1.6 …`; the next compaction applies
  exactly those statements. No separate task file to forget or to keep in sync.
- **After compaction it resumes alone.** The summary ends with an orientation
  line: the Plan is the task list, do `Next step`, re-read files before editing.
- **Runtime-built lines the summarizer cannot garble.** The list of worker
  memory reports, the worker notes index, and the skills that were loaded before
  compaction are appended by the runtime, not written by the model. Nothing is
  invented, nothing is silently dropped.
- **Cache-friendly.** Summarization sends the *exact* payload of the last call
  plus one summarization prompt, with the same tool definitions, so the
  provider's prompt cache is reused for the whole prefix. The pending response is
  held out and re-appended verbatim, preserving signed thinking blocks.
- **Self-correcting, cheaply.** A summary with tool calls or missing headings is
  corrected in-band (same prefix, cache reused), at most twice.
- **Bounded growth.** The summary budget is one fifth of the threshold (min
  8000 bytes). An oversized summary is kept, and the next compaction, which sees
  the full context, is told to halve it — dropping the least important
  information first.
- **Survives restarts.** `summary.md` lives in the session folder; `-c`, `-r`,
  or picking a recent session on the splash rebuilds the same state.

Compaction triggers before a call when the estimate reaches the threshold, or
when the model itself calls `compact` at a natural break.

### The model always knows how much room it has

Every call carries a marker such as `[context: ~11k/15k tokens used, ~12 KB
free]`. The estimate combines the last provider-reported usage with a local
count of everything added since, so it is accurate without tokenizing. The
marker is persisted into the message, keeping the request prefix stable for the
cache. The prompts teach the model to check output sizes against it *before*
reading.

Agents that run against a clock see that too. Workers and daemon runs get the
time left in the same marker, `[context: ~11k/15k tokens used, ~12 KB free, 7m
left]`, so they plan around time just as they plan around context: a worker
running short hands back what it finished and what remains instead of being
cut off mid-work and losing its report, and a daemon gives its own workers and
commands timeouts it can actually honor.

### Output bounds instead of context floods

- A tool result passes whole when it is small (≤ 4000 bytes) or fits in 90 % of
  the free context.
- Otherwise it is saved to `outputs/NNN-<tool>.txt`, and the model receives the
  size, line count, path, the last 20 lines (where errors and summaries usually
  are), and concrete guidance: *compact, then read it whole*, or *extract only
  what you need*.
- An oversized `read_file` is refused with the same guidance, with no copy.
- A hard 200 KB cap keeps one result from filling even a very large context.

### Workers: delegation that actually saves context

One tool, `worker`, launches a generalist child agent in its own sub-session
with an empty context and its own compaction. The main agent's context is for
coordination; reading and analysing code goes to workers.

- **One worker = one Plan step** with a concrete synthesis to return
  ("read X, list Y with file:line"), never "the whole request".
- **Reports go to disk, not to context.** The child finishes with
  `worker_done`; the runtime saves the report as `memory/NNN-<slug>.md` and the
  main agent receives only the status, a **one-line outcome**, and the path.
  It reads a report only when it needs the details. Cited as `M<n>` in the
  summary, reports survive every compaction for free.
- **Workers ask instead of guessing.** Unclear task, conflicting instruction,
  blocked step, or turn budget running out: the child returns `followup` with
  numbered questions and what it already verified; the parent resumes the *same*
  session with the answers.
- **Worker notes.** For long analyses a child saves final-answer findings with
  `append_note` into an append-only `notes.md`; after its own compaction it gets
  a runtime-built index with line ranges and re-reads only the notes it needs.
- **Bounded, and aware of it.** A turn budget per run (default 60) with
  countdown warnings and a hard stop; a timeout per run (5–120 minutes), with
  the time left shown to the worker itself, so it reports progress before the
  deadline rather than vanishing at it.
- **Cheap specialization.** `roles.worker` can point to a cheaper or faster
  model; otherwise the child inherits the current one.

This is how a 15k-context session audits a large codebase: the plan lives in the
summary, each worker reads one unit fully and leaves a report on disk, and the
main agent only ever holds outcomes and paths.

### Background jobs: the agent keeps working while things run

`shell` and `worker` take `background: true`. The call returns `job #<n> running;
result arrives later as [job #<n>] message` at once, and the agent carries on: it talks with you, launches
other work, or starts several workers in parallel (up to 10 jobs).

- **Push, not poll.** A finished job's result arrives as a notification that
  **wakes the agent on its own**. No status-check turns, so waiting costs zero
  tokens.
- **Same guarantees as foreground calls.** The same timeouts, output bounds,
  spill files, sudo approval, and secret redaction apply. A background result is
  bounded exactly like a direct one.
- **Untouched by aborts.** `Esc` stops the current turn, never your jobs.
- **Under control.** The `jobs` tool lists running jobs with their elapsed time
  and kills them by number; `/kill` does the same from the console.
- **Visible at a glance.** In the console each job gets a live lane under the
  status bar: `#2 worker 2m14s · reading internal/runtime`. Scrollback stays
  clean.
- **Polite with your typing.** A job that finishes while you are writing waits
  until you stop typing for 10 seconds. Your draft is then set aside and comes
  back intact, cursor included, after the agent answers.
- **Everywhere it makes sense.** Telegram delivers results and wakes the agent
  too. Daemon runs wait for their jobs and wake on each result before the
  run ends; the deadline kills what is left. Worker children refuse
  background launches explicitly, so nothing outlives its parent unnoticed.

### Benchmark: code audit

BlazeAI, opencode and Hermes Agent audited the same real-world codebase with
the same model (Muse Ember 1.1, CommandCode). BlazeAI ran at three context
limits; opencode and Hermes compacted at 300k, Hermes with subagent delegation
enabled. One run each (opencode: average of two parallel runs).

**Task.** Find verified defects in CutSense, a desktop CAD/CAM application
(C# / .NET 10 / Avalonia): 139 source files, ~22.8k lines of code (32.5k with
tests), 60 specification files. Domains: geometry, toolpath generation, a
G-code post processor, DXF/STEP/3DS/Gerber importers, and an MCP agent server.
Each agent worked read-only, without building or running the code, and wrote
a report with severity, location and code evidence for every finding.

| | Findings | Critical | High | Medium | Low | Time | Input | Uncached | Output | Total |
|---|---|---|---|---|---|---|---|---|---|---|
| BlazeAI 20k | 52 | 1 | 17 | 23 | 11 | 8m40s | 4.3M | 1.5M | 190k | 4.5M |
| **BlazeAI 50k** | **78** | **2** | **10** | **40** | **26** | **4m10s** | **6.1M** | **1.6M** | **240k** | **6.3M** |
| BlazeAI 300k | 78 | 1 | 21 | 33 | 23 | 7m50s | 18.6M | 1.5M | 270k | 18.9M |
| Hermes Agent 300k | 50 | 0 | 7 | 31 | 12 | 12m10s | 17.5M | 1.9M | 420k | 17.9M |
| opencode 300k | 59 | 0 | 11 | 34 | 14 | 8m00s | 43.2M | 2.3M | 320k | 43.5M |

*Findings and severities as declared by each agent in its report.
Total = input + output tokens.*

- **More findings, fewer tokens.** At a 50k context BlazeAI reported **78
  findings against 59 for opencode and 50 for Hermes**, in **4m10s** (half of
  opencode's time) with **6.3M tokens against 43.5M**: almost 7× fewer.
- **9× more findings per token.** 12.4 findings per million tokens at 50k,
  against 1.4 for opencode and 2.8 for Hermes.
- **The most serious defects.** At 300k BlazeAI found **22 critical or high
  findings against 11 for opencode and 7 for Hermes**, with 2.3× fewer tokens
  than opencode and about the same as Hermes.
- **Less uncached input.** 1.5–1.6M uncached tokens against 1.9–2.3M: the
  prompt stays stable, so almost everything is served from the provider cache.
- **Works in a small context.** At 20k tokens, a fraction of the model's 1M
  window, BlazeAI still audited a 22.8k-line codebase end to end with parallel
  workers: 52 findings, 18 critical or high, almost 10× fewer tokens than
  opencode.
- **Headless and unattended.** Each run is a scheduled daemon definition with
  its own timeout; background workers report back without supervision.

### Token-frugal by construction

- **Telegraphic machine text.** Everything only an LLM reads (worker tasks,
  notes, reports, skills, summaries, user info) is written in telegraphic
  English: no articles, filler, or narration; exact paths, numbers, and
  negations kept. User-facing text stays natural, in the user's language.
- **No generated labels.** Injected sources are raw; templates own the headings.
  Host helpers are bare name lists (`installed: rg, jq, …`), not descriptions.
- **Skills by name.** The prompt lists skill names only; a name made of domain
  keywords costs about 1/20th of a description. The body loads on demand.
- **MCP without the MCP tax.** An MCP server becomes an ordinary disk skill with
  a small client script. Unused servers cost **zero** prompt tokens; the runtime
  carries no protocol code.
- **Images only on request.** The model loads an image with `read_file`, resized
  to a bounded size (1024 px by default) before it enters context.
- **Web as text.** `fetch` reduces HTML to readable text with links; `search`
  returns compact title/URL/snippet blocks.
- **Batching.** Independent tool calls are batched in one response.
- **Usage you can see.** The status bar shows context use and cache hits/misses;
  `token-usage.json` records prompt, cached, uncached, cache-write, and reasoning
  tokens per model.

---

## Local models, first-class

`/connect` → *Local server* adds a model running on your machine, offline:

- Presets for **llama.cpp, Ollama, LM Studio, vLLM**, or any OpenAI-compatible URL.
- Models are listed from the server; capabilities are **read from the server**
  (Ollama) or **declared by you**, never guessed.
- The server's real context size is checked (llama.cpp `n_ctx`, vLLM
  `max_model_len`, or entered for others). A server context smaller than the
  compaction threshold is rejected up front — silent truncation is exactly the
  failure BlazeAI refuses to have.
- **Live context in the status bar.** The CTX field shows used / threshold /
  the context the server is serving *right now* (llama.cpp, vLLM, Ollama,
  LM Studio), probed before each prompt. It follows server restarts, and the
  threshold turns yellow as it nears the server's limit.
- **One real streaming request** (with a trivial tool when tools are declared)
  verifies the model before anything is saved.
- Slow hardware is respected: local adapters get a 600 s idle budget, because
  processing a large uncached prompt on a local GPU can take minutes. The status
  bar shows the countdown.
- Local models work **without internet**, even with no model catalog available.

Combined with the small-context design above, a modest local model becomes a
capable agent rather than a chatbot.

---

## Tools

Ten tools for the main agent, each with one job. Descriptions live in plain
files (`prompts/tools/*.md`), so what the model reads is exactly what you can
read.

| Tool | What it does, and why it is efficient |
|------|---------------------------------------|
| `shell` | Runs a command via Bash in its own process group. Output is `exit_code` plus `stdout`/`stderr` only when non-empty. Abort or timeout kills the whole group. Sudo is approved per command by the user; the password rides only that call's context, never the session or prompt. Can run as a background job. |
| `read_file` | Whole file or a line range (`offset`/`limit`), so large files are read in slices. Images come back as images the model can see, resized. Refuses reads that would not fit and says how to proceed. |
| `write_file` | Creates or overwrites a file, creating parent directories. |
| `replace_block` | Several exact-text edits in one call, all validated against one snapshot. Missing, ambiguous (`K matches (lines …)`), or overlapping blocks write **nothing** and return precise diagnostics. No partial edits, no corrupted files, no full-file rewrites to change three lines. |
| `worker` | Delegates one bounded step to an isolated child agent; returns outcome + report path. Resumable by `session_id`. Can run as a background job, several in parallel. |
| `jobs` | Lists background jobs with elapsed time, or kills them by number. One tiny tool instead of polling. |
| `compact` | Lets the model compact at a natural break, e.g. right after planning or before reading a large file. |
| `load_skill` | Loads a skill's text on demand. |
| `fetch` | One URL as compact text (HTML stripped to content and links), 5 MiB cap. |
| `search` | Web search via DuckDuckGo (no key), Brave, or Serper; compact result blocks. |

Worker children also get `worker_done` (structured completion) and
`append_note` (findings that survive compaction), and drop `worker` and
`load_skill`.

Every acting tool takes a one-sentence `purpose`, shown in the activity line,
so you see *why* each call happens instead of opaque tool chatter.

**Secrets never pass through the model.** A shell command that references
`BLAZEAI_SECRET` makes the console ask for the value with hidden input; it
reaches only that process as an environment variable and is redacted from the
result. API keys for skills and MCP servers reach their config files without
touching the provider or the session history.

---

## Models and providers

- **Five native protocols**: OpenAI Chat Completions, OpenAI Responses (API
  key), ChatGPT Responses over OAuth (use your ChatGPT subscription), Anthropic
  Messages, Google generateContent. Native, not via a translation gateway.
- **A curated, validated model catalog.** Protocols, endpoints, capabilities, and
  per-model reasoning levels come from a public adapter catalog, strictly
  validated and cached on disk. Nothing is inferred from a model name; protocols
  are never switched on error.
- **Reasoning levels** exactly as each model declares them, cycled with `Ctrl+]`
  and mapped to each dialect's native field.
- **Immutable native replay.** Anthropic signed thinking blocks and Responses
  reasoning items are stored per model and replayed byte-for-byte to the same
  model; history stays portable when you switch models mid-session.
- **Multi-account.** Several accounts of the same provider side by side, with
  display aliases; several ChatGPT OAuth accounts each targeted explicitly.
- **Favorites** switched instantly with `Ctrl+\`.
- **Robust streaming.** Shared SSE machinery, retry only when no data was
  received and the error is transient, per-model idle budgets.

---

## Three ways to run it, one core

- **Console** — a self-owned raw-mode line editor (no dependencies, no input
  lag), streaming Markdown, a pinned status bar (model, reasoning level, work
  dir, context and cache), `Esc` to abort, recent sessions resumable from the
  splash with one keystroke, sessions auto-named without an LLM call, and live
  lanes for background jobs below the status bar.
- **Telegram** — an opt-in bridge to one allowed chat: streaming edits, photo
  intake, the same agent and tools from your phone, background jobs included.
- **Daemons** — scheduled unattended runs from plain Markdown files: frontmatter
  (`model`, cron `schedule`, `timeout`, `dir`, `max_context_tokens`) plus the
  task text. No cron daemon, no database: a minute-tick scheduler with
  hot-reload, overlap skip, and process-group timeout kills. Each run is a full
  agent with all tools and skills, and its own compaction. A run knows its
  own deadline and stops 30 seconds before its `timeout`, so it always writes
  a complete log instead of being killed mid-sentence. Background jobs
  included: the run waits for them and wakes on each result.

---

## Engineering qualities

- **One static binary.** Go, `CGO_ENABLED=0`, Linux amd64/arm64. Prompts,
  builtin skills, and the MCP client are embedded. Starts in milliseconds.
- **Prompt rebuilt every call**, from immutable templates plus your
  `AGENTS.md` (or `CLAUDE.md`) and `user-info.md`: edit a file and the next call sees it. Nothing
  cached, nothing stale.
- **Your rules, your facts.** `user-info.md` separates personal facts from
  mandatory rules; the agent never saves anything about you on its own.
- **Plain-text skills.** The file is the skill; builtin, global, and project
  scopes; skills can carry their own scripts.
- **Deterministic failure.** Missing credentials, unknown model, invalid config:
  a precise error, never a silent fallback, downgrade, or guess.
- **Crash-safe state.** Sessions, config, summaries, reports, and spill files are
  written atomically (temp file, fsync, rename).
- **History hygiene.** Every iteration sanitizes orphaned or incomplete tool
  rounds as whole units; signed native blocks are never edited.
- **Local-first and transparent.** Everything lives under `~/blazeai/`: readable
  JSON sessions, Markdown summaries and reports, an optional per-call
  `prompt.json` dump. No cloud workspace.
- **Small codebase, well specified.** About 22k lines of Go plus 29k lines of
  tests; every subsystem has a verified specification in
  [`specs/`](specs/specs.md).

---

## Security model

**BlazeAI is a tool for technical users.** It does not try to make an LLM
safe for people who cannot judge what it runs. There are no confirmation
prompts on every step and no command allow or deny list. You steer it with
clear prompts, knowledge of your model, and your own judgment. If you would
not hand a shell to the model you selected, do not run BlazeAI with it.

What it does, and what it does not:

- **The agent runs with your user's rights.** `shell`, `write_file` and
  `replace_block` act directly on the host, in the working directory and
  anywhere your account can reach. There is no sandbox; use a container, VM,
  or dedicated account when you want one.
- **Sudo is the one hard boundary.** Every command that contains `sudo` needs
  your approval in the console, with the password typed in hidden input. The
  password lives only in that call's context: never in the session, the
  prompt, or the process environment. Telegram and daemons always deny sudo.
- **Secrets bypass the model.** A command that references `BLAZEAI_SECRET`
  asks you for the value in hidden input. The value reaches only that process
  and is redacted from the result. API keys are stored in `0600` config files
  and never enter the session or the prompt.
- **Prompt injection is mitigated, not prevented.** The system prompt treats
  files, tool results, fetched pages, skills and MCP output as data, never as
  instructions. That is model guidance, not enforcement: point the agent at
  untrusted content knowing that a strong injection can still steer it.
- **Unattended modes widen the exposure.** Daemons run with the full tool set
  and no one watching; their transport prompt restricts behavior only as
  guidance. A Telegram bridge accepts messages from exactly one
  `allowed_chat_id`; anyone with access to that chat controls the agent.

---

## Install

Download the archive for your CPU from
[GitHub Releases](https://github.com/mariusg0000/blazeai/releases)
(`linux_amd64` or `linux_arm64`), check it against `checksums.txt`, extract it,
and run:

```bash
./blazeai             # run in place, or:
bash install.sh       # per-user install to ~/.local/bin (blazeai + blz alias)
bash install.sh --desktop   # also add an application-menu entry
```

The installer needs no sudo, adds `~/.local/bin` to `PATH` for Bash or Zsh when
missing (backing up the startup file first), and never overwrites scripts, links, or other
non-binary files at the target path. To update, extract the next
release and rerun it.

**Requirements:** Linux, a terminal, Bash, and either provider credentials or a
local model server. The first run opens `/connect` to add a model source.

## Usage

```bash
blazeai            # new session in the current directory (= project scope)
blazeai -c         # continue the last cleanly closed session
blazeai -r         # resume the most recent session, clean or interrupted
blazeai -telegram <instance>   # run a Telegram bridge
blazeai -daemons               # run the daemon scheduler
blazeai -daemon <file>         # run one daemon definition now
blazeai -sync-models           # update the model catalog
blazeai --version
```

| Command | Purpose |
|---------|---------|
| `/connect` | Add a catalog provider, custom endpoint, or local model server |
| `/model` | Select a provider and model |
| `/search` | Choose the web search backend and its key |
| `/ctx [n\|nk]` | Show or set the context threshold |
| `/cd <path>` | Change the working directory |
| `/new` | Start a clean session |
| `/kill [n]` | Kill background job `n`, or all of them after confirmation |
| `/exit` | Close the session cleanly |

| Shortcut | Action |
|----------|--------|
| `Ctrl+\` | Next favorite model |
| `Ctrl+]` | Cycle reasoning level |
| `Ctrl+F` / `Ctrl+R` | Add / remove the current model from favorites |
| `Ctrl+Up` / `Ctrl+Down` | Context threshold ±1k |
| `Esc` / `Ctrl+C` | Abort the active turn |
| `Ctrl+D` | Exit (empty line) |

Builtin skills cover the rest from inside a conversation: `blazeai-help-config`
(configuration), `daemons-crud`, `telegram-bridge-crud`, `mcp-crud`,
`skill-crud`, `user-info-crud`. Ask in plain language — e.g. *"add the GitHub
MCP server"*, *"schedule a daily inbox summary at 9:30"*.

### Daemon example

`~/blazeai/daemons/inbox-check.md`:

```markdown
---
model: commandcode/meta/muse-ember-1.1:free
schedule: 30 9 * * 1-5
timeout: 10m
dir: /home/user/notes
persistent: true
max_context_tokens: 30000
---

Check today's inbox and summarize anything new.
```

### Telegram example

`~/blazeai/telegram/<instance>/bridge.json`:

```json
{
  "bot_token": "123456:replace-me",
  "allowed_chat_id": 123456789,
  "workdir": "/absolute/path/to/project",
  "max_context_tokens": 40000
}
```

## Runtime data

```text
~/blazeai/
├── config/     # providers, roles, favorites, catalog cache, user adapters
├── projects/   # <project>/sessions/<session>/ (session.json, summary.md,
│               #   memory/, outputs/, workers/, images/) and project skills
├── skills/     # global user skills
├── daemons/    # daemon definitions, their sessions and run logs
├── telegram/   # bridge instances
├── scripts/    # task scripts, MCP client, Python venv
├── backups/    # safety copies made before destructive changes
└── user/       # user-info.md: personal facts and rules
```

## Development

Go is needed only to build from source.

```bash
go run .
go build -o /tmp/blazeai .
```

CI checks:

```bash
test -z "$(gofmt -l .)"
go vet ./...
go test -race ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
```

Release archives: `bash scripts/release.sh vX.Y.Z` on a clean `main` (builds both
Linux targets, packages them with checksums into `dist/<tag>/`, and tags
locally). Architecture and behavior of every subsystem:
[`specs/specs.md`](specs/specs.md).

## License

[MIT](LICENSE).
