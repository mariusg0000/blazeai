# Context limits

WHAT: Keep each turn inside the configured context budget: estimate usage, tell the model how much room is left, and bound large tool outputs.
HOW: A baseline from the last reported usage plus a local character estimate drives the compaction trigger, a context marker, and the per-result output bound; large results spill to files.

## Scope
Usage estimate, context marker, tool-output bound, per-transport thresholds.

## Requirements

### [X] Estimate and context marker
After each response with usage the runtime keeps a baseline in memory (prompt tokens, sent payload, tool definitions, session message count). Before each call the estimate is baseline tokens + ceil(chars/3) of messages added since (text, text parts, reasoning, tool-call names and arguments; images excluded). No baseline (new or resumed session, after compaction, model change, reset, shorter session) means no estimate. When an estimate exists and no compaction ran, `\n\n[context: ~Nk/Mk tokens used, ~F KB free]` is appended and persisted to the last message if it is user or tool; F = max(0, threshold − estimate) × 3 bytes, rounded to the nearest KB.
Rationale: reported usage lags one call (it excludes the previous answer), and persisting the marker keeps the request prefix stable for prompt caching.
Sources: `internal/runtime/runtime.go` (`appendContextMarker`)

### [X] Time left in the context marker
An agent with a deadline (`Agent.Deadline`, zero = none) gets `, <T> left` in the context marker: `[context: ~Nk/Mk tokens used, ~F KB free, <T> left]`. With a deadline the marker is written before every model call, also without an estimate or after compaction, then as `[context: <T> left]`; same placement rule (last message user or tool, persisted). T = time until the deadline: whole minutes rounded down (`7m`) from 60 s, whole seconds below (`40s`), `0s` once past. Deadlines: every worker child (foreground, background, resume) gets `start + its own overall timeout`, never its parent's; a daemon run, see [daemons](../daemons/daemons.md). Console and Telegram main agents have none: marker unchanged. `worker.md` tells workers to finish with `worker_done` status `followup` when time is short; `transport.daemon.md` tells daemons to keep worker and shell timeouts below it.
Rationale: a worker or daemon killed at its timeout loses its report; knowing the remaining time lets it report progress first.
Sources: `internal/runtime/runtime.go` (`writeContextMarker`, `formatTimeLeft`), `internal/runtime/agent_orchestration.go` (`runChild`), `prompts/worker.md`, `prompts/transport.daemon.md`

### [X] Current time in the context marker
Every agent appends `now:YYYY-MM-DD HH:MM` (host local time, no zone) as the last marker part: `[context: ~Nk/Mk tokens used, ~F KB free, <T> left, now:2026-12-18 19:17]`, or `[context: now:...]` when it is the only part. Sent on the agent's first placed marker, then only when more than 5 minutes passed since the last one sent, and on the first marker after a successful compaction. The last-sent time lives in memory only (a new process or child sends it again) and advances only when the marker is placed and saved. No prompt explains it.
Rationale: the model sees session age, gaps between tool calls, and idle time between user messages at near-zero token cost; sparse sending keeps markers short.
Sources: `internal/runtime/runtime.go` (`writeContextMarker`, `compact`)

### [X] Output bound
After each tool call (not `worker_done`) plain-string results are bounded, in bytes: free = max(0, threshold − estimate) × 3 (no estimate: threshold × 3), total = threshold × 3, max = 200000.
- A result passes unchanged when at most 4000 bytes or at most min(max, 90% of free).
- Otherwise it is refused, with guidance chosen by whether it fits after compaction (at most min(max, 90% of total)): fits → call `compact`, then read it whole, or extract what is needed; does not fit → "Too large to read whole, even after compaction", extract what is needed.
- `read_file` refusal: `file too large for the free context: …` with size, lines, free KB, path, and the guidance (no copy).
- Other tools: the full result goes to `<session>/outputs/NNN-<tool>.txt` (0600) and the model gets `output too large: <N> KB, <L> lines, saved to <path>. Last lines:`, the last 20 lines (at most the final 1500 bytes), and the guidance.
- Image and structured content passes unchanged. Transports show a `LARGE` warning with only the size (`⚠️ N KB → saved to file` / `not read`), never an error; the worker delegation hint appears only for agents with `worker`. The prompts (`prompts/sysprompt.md`, `prompts/worker.md`) tell the model to locate first, then read only the needed ranges, within the free space in the marker.
Rationale: a fixed 16 KB cap spilled results that fit easily in large contexts, costing extra calls to read them back; whole results are read when they fit and compaction follows later. The 200 KB cap stops one result from filling a very large context; the tail usually holds errors or a summary. The after-compaction check ignores the prompt and summary size, so a "compact, then read" advice can still be refused after compaction near the limit.
Sources: `internal/runtime/output_bound.go`, `prompts/sysprompt.md`, `prompts/worker.md`

### [X] Per-transport thresholds
Console, Telegram, and daemons can run different models, so each supplies its own required positive threshold; workers inherit it ([compaction](compaction.md)). Console `/ctx [n|nk]` and Telegram `/ctx` change it live.
Sources: `internal/console/console.go`, `internal/telegram/commands.go`
