# Daemons

WHAT: Scheduled non-interactive agent runs defined by Markdown files in `{APP_HOME}/daemons/`, executed by a minute-tick scheduler that spawns isolated headless children.
HOW: `blazeai -daemons` owns cron matching, overlap suppression, timeout process-group kills, and journal lines; `blazeai -daemon <file>` runs exactly one turn and leaves a flushed plain-text run log in the daemon's state folder.

## Scope
Definitions are user-level files `{APP_HOME}/daemons/<name>.md`; per-daemon state (session, `meta.json`, `run.lock`, `run-*.log`) lives in `{APP_HOME}/daemons/<name>/`. The scheduler is single-instance per app home (exclusive `scheduler.lock` flock), meant to run as one systemd user unit. Excluded: per-project daemon folders, delivery of results over Telegram, replay of missed ticks, seconds granularity, cron aliases (`@daily`), daemon sessions in console `-c`/`-r` history, multi-host scheduling.

## Requirements

### [X] Definition files
Strict `key: value` frontmatter between `---` lines (no YAML dependency); the trimmed body is the task text. Required: `model`, `schedule`, `timeout`, `dir` (existing absolute directory), `max_context_tokens` (positive integer, the run's compaction threshold). Optional: `persistent` (default `true`), `retain` (default 20, minimum 1). Any other key (including `tools` and `skills`) is an error. `LoadDefinitions` aggregates every per-file error and returns no partial result; models are validated through `cfg.ResolveModelAdapter`. Unknown keys, malformed values, unknown model, missing `dir`, empty body, and duplicate names are errors; nothing is skipped silently.
Rationale: Markdown plus frontmatter matches the existing disk-backed sources (skills, user info), so there is one authoring format and no new parser dependency. Capability restriction was dropped: the only hard boundary for an unattended run is the sudo denial, and a prompt-level restriction is guidance, not a security boundary.
Sources: `internal/daemons/daemons.go`

### [X] Cron schedule
Five fields (minute, hour, day-of-month, month, day-of-week), each `*`, a number, a range, a step, or a comma list of those; matched in local time with day-of-month and day-of-week both restricting. Names, aliases, seconds, and out-of-range values are errors. A run fires at most once per matching minute; ticks missed while the scheduler was down are never replayed.
Rationale: matching an expression against the current minute needs no library or persistent state, and not replaying missed ticks keeps one rule ("a daemon acts on the present") instead of a catch-up policy.
Sources: `internal/daemons/cron.go`

### [X] Scheduler
Startup fails listing all invalid definitions. At each tick it re-reads definitions; on any error it journals `daemons: invalid definitions, keeping previous set: ...` and continues with the previous valid set. A daemon whose previous run is alive at its tick is skipped (journal line, no log). Children spawn as `os.Executable() -daemon <abs path>` in their own process group; at `timeout` the group is SIGKILLed, a `status: timeout` footer is appended (unless the child already wrote one), and logs are pruned. After every non-persistent child exit (timeout included) the scheduler deletes `transient-<child pid>/`, journaling failures. SIGINT/SIGTERM kills all live groups and exits cleanly. The scheduler performs the one catalog sync at startup; `-daemon` children read the validated local catalog. Both modes fail fast when config is missing (no interactive first-run).
Sources: `internal/daemons/scheduler.go`, `main.go`

### [X] Headless single run
A run is one turn plus its wake turns: the user message is `[<tick 2006-01-02 15:04 -07:00>]\n<body>`; the agent uses transport `daemon` (embedded `prompts/transport.daemon.md`: unattended, no questions or approvals, never sudo — the handler always denies sudo), the full tool registry and all skills like the main agent, and `dir` as working folder. Background jobs ([background jobs](../runtime/background-jobs.md)) are allowed: after the turn, the run waits for running jobs and runs a wake turn (`RunWake`) for each pending notification until no job is running or undelivered; the deadline ends the wait as a turn abort. Every exit path calls `StopJobs`, so no job outlives the run. Exit code 0 means a clean run. Manual `-daemon` runs use the same path with tick = now truncated to the minute. A per-daemon `run.lock` (TryLock) prevents a manual and a scheduled run from overlapping; the loser exits non-zero before building an agent.
Sources: `internal/daemons/run.go`, `prompts/transport.daemon.md`

### [X] Run deadline
`timeout` must be greater than 30 s (definition error otherwise). A `-daemon` run sets its turn context deadline and `Agent.Deadline` to `start + timeout − 30 s`: the turn stops on its own (footer `status: failed`, `error: turn aborted`) before the scheduler's SIGKILL at `timeout`, which stays as the backstop. The agent sees the time left in its context marker ([context limits](../sessions/context-limits.md)).
Rationale: the 30 s margin lets the run end cleanly with a complete log instead of being killed mid-write.
Sources: `internal/daemons/daemons.go` (`parseDefinition`), `internal/daemons/run.go` (`RunOnce`)

### [X] Session persistence modes
`persistent: true` resumes the fixed session in the daemon state folder (never project session history) and records its model in `meta.json`; a model change against that record is an explicit error before the agent is built; automatic compaction applies. A persistent run, after model/meta validation and before session load, prunes `session/workers/` to the 50 newest sub-sessions by `session.json` mtime, deleting older ones; a meta mismatch changes nothing. `persistent: false` uses a temporary on-disk session in `transient-<pid>/` (workers, memory files, and compaction work as usual): the run first deletes, under the run lock, leftover `transient-*` folders and any `session/` and `meta.json` from earlier persistent runs, then deletes its own folder before the log footer, joining a deletion failure to the run error. The log header `session:` names the folder in use. Only the run log and files the daemon writes itself remain.
Sources: `internal/daemons/run.go`

### [X] Run logs
`run-<UTC timestamp>-<pid>.log`, written unbuffered and synced per event (header keys, verbatim message, turn events, footer with status, error, duration, token counters), so a killed run still leaves a readable file. After each run logs are pruned to `retain` by timestamped filename, matching only `run-*.log`.
Sources: `internal/daemons/runlog.go`

### [X] Authoring skill
The builtin `daemons-crud` skill authors definitions: it collects schedule, `dir`, model, persistence, timeout, and retain from the user without assuming them, forbids credentials in definitions, and carries the operating procedure (scheduler and single-run behavior, the systemd user unit installation with `daemon-reload`, `enable-linger`, `enable --now`, verification, `reset-failed`, stop/disable, and how to read journal lines and run logs). It never restarts services unless asked.
Sources: `skills/daemons-crud.md`

## Constraints
Daemons run under the user account with no capability restriction: the sudo denial is the only hard boundary; the transport prompt's restrictions are guidance to the model, not enforcement.
