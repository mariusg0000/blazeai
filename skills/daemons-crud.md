# Daemons CRUD

Create or change daemons only on explicit user request, never from an inferred pattern.

Daemon = one Markdown file `{APP_HOME}/daemons/<name>.md`: strict `key: value` frontmatter between `---` lines, then task body. Scheduler `blazeai -daemons` runs due definitions each minute; each run = headless child `blazeai -daemon <file>`.

Create: ask, never assume; stop on any missing answer; no defaults beyond those stated here.
1. What the run does and when. `schedule`: cron subset, five fields (minute, hour, day-of-month, month, day-of-week), each `*`, number, range `a-b`, step `*/k` or `a-b/k`, or comma list of those. No names, no `@daily`-style aliases, no seconds field. Local time.
2. `dir`: absolute path of an existing directory; never guess.
3. `model`: `provider/model` id present in the validated catalog, provider configured; never invent.
4. `persistent`: default `true` = session kept and resumed, later runs remember earlier ones. `false` = fresh empty session each run, cheaper, remembers nothing; temporary session folder deleted when the run ends.
5. `timeout`: Go duration (e.g. `10m`) sized to the task; at expiry the scheduler kills the run's whole process group.
6. `retain`: run logs kept, default `20`, minimum `1`; set only when 20 is wrong.
7. `max_context_tokens`: required positive integer, prompt-token compaction threshold, sized to the model's context window (e.g. `100000`); ask when unsure.

Runs always have all tools and skills; no capability fields. Sudo always denied; a run must never depend on it.

Definition rules:
- Body fully self-contained: nobody present at run time; no questions back, approvals, or sudo. Every needed instruction goes in the body.
- No credentials in body or frontmatter: body and results persist in session history and run logs when persistent.
- Required keys: `model`, `schedule`, `timeout`, `dir`, `max_context_tokens`. Optional: `persistent` (default `true`), `retain` (default `20`). Unknown keys are errors.
- File name: max 4 lowercase hyphenated keywords.

Example:
```markdown
---
model: provider/model-name
schedule: 30 9 * * 1-5
timeout: 10m
dir: /absolute/path/to/workdir
persistent: true
max_context_tokens: 100000
---

Check the inbox and summarize anything new.
```

After writing:
1. Read back, re-check: required keys present, no unknown keys, schedule in cron subset, `dir` absolute and existing, model in catalog.
2. Summarize: schedule in words, timeout, persistence, run log location `{APP_HOME}/daemons/<name>/run-*.log`.
3. Offer immediate manual test: `blazeai -daemon {APP_HOME}/daemons/<name>.md` (same path as scheduled run, tick = now). Never restart or relaunch runs unless the user asks.

Scheduler (`blazeai -daemons`; one per app home, a second start fails on `scheduler.lock`):
- Startup: creates `{APP_HOME}/daemons/` if missing, syncs model catalog once, loads and validates all definitions. Any invalid one (parse error, unknown model, bad `dir`) = exit listing every offender; nothing runs until all are fixed.
- Each local minute boundary: re-reads all definitions. Valid edit applies from next tick, no restart. Invalid edit: reported in journal, previous valid set keeps running, bad edit never fires until fixed. Minutes missed while down are never replayed.
- Due daemon whose previous run is alive: skipped (one journal line, no log file). Otherwise spawns same executable as `blazeai -daemon <abs path>` in its own process group, stdout/stderr to the scheduler's (journal).
- At `timeout`: SIGKILL child's process group, reap, append timeout footer to run log, prune logs. SIGINT/SIGTERM: kill all live groups, reap, exit 0; no orphans.

One run (`blazeai -daemon <file>`):
- Takes daemon's `run.lock` (TryLock): manual and scheduled runs of the same daemon never overlap; loser exits non-zero before building an agent or writing a log.
- Validates model; persistent only: checks `meta.json`; session last run with a different model = error naming both, nothing changed.
- Persistent: resumes fixed session `{APP_HOME}/daemons/<name>/session/` (not project history, so absent from console `-c`/`-r`); automatic compaction applies. Non-persistent: temporary session `{APP_HOME}/daemons/<name>/transient-<pid>/` (workers and reports included), deleted at run end; scheduler deletes it after timeout kill; next run deletes leftovers. Only run log and files the daemon writes remain.
- Exactly one turn. User message `[<tick>]\n<body>`, tick as local `2006-01-02 15:04 -07:00`. Sudo denied without prompt. Exit 0 = clean turn.
- Child writes log footer on clean/error exit; scheduler writes it only after timeout kill. Then `run-*.log` pruned to `retain` (newest kept; nothing else deleted).

Systemd user unit (one scheduler for all daemons; binary `%h/.local/bin/blazeai`, dev PC: wrapper script, works as-is):
1. Write `~/.config/systemd/user/blazeai-daemons.service`:
```ini
[Unit]
Description=BlazeAI daemon scheduler
After=network-online.target

[Service]
ExecStart=%h/.local/bin/blazeai -daemons
Restart=on-failure

[Install]
WantedBy=default.target
```
`Restart=on-failure`: respawns after crashes, not after clean stop. No PATH or environment setup needed (user units have `HOME`; `ExecStart` absolute via `%h`).
2. `systemctl --user daemon-reload`
3. `loginctl enable-linger $USER` (without it the scheduler dies at logout)
4. `systemctl --user enable --now blazeai-daemons`
5. Verify: `systemctl --user status blazeai-daemons --no-pager` active; `journalctl --user -u blazeai-daemons -n 20 --no-pager` shows `daemons: started with N daemon(s)`.

Day-to-day, only on user request:
- After fixing a definition that failed startup validation: unit `failed` (start limit hit) → `systemctl --user reset-failed blazeai-daemons`, then `systemctl --user restart blazeai-daemons`. Valid edits need no restart.
- `systemctl --user stop|disable blazeai-daemons` (disable persists across reboots). Remove: delete unit file, `systemctl --user daemon-reload`.

Journal (scheduler events, one line each; no scheduler log files): `journalctl --user -u blazeai-daemons --no-pager` (`-f`, `-n 50`, `--since today`). Lines:
```text
daemons: started with 2 daemon(s)
daemons: inbox-check started pid=153088
daemons: inbox-check finished exit=0 duration=42.1s
daemons: report skipped, previous run still active
daemons: invalid definitions, keeping previous set: <file>: <error>
daemons: shutting down
```
`finished exit=-1` = child killed (timeout or shutdown). Children's stderr also lands here.

Run log (record of the work): `{APP_HOME}/daemons/<name>/run-<UTC timestamp>-<pid>.log`, plain text, flushed per line (killed run still readable):
```text
daemon, file, tick, started, model, persistent, timeout, dir, session (or none), pid: one `key: value` line each
--- message ---
[<tick>]
<body verbatim>
--- turn ---
assistant text (verbatim, as streamed)
tool: shell git status --short
result: shell: ...
usage: prompt=1234 cached=0 uncached=1234
sudo: denied: sudo apt update
--- footer ---
status: ok|failed|timeout
error: <when present>
duration: 42s
tokens: prompt=1234 cached=0 uncached=1234
exit: 0
```
Read footer first, then `--- turn ---`. Commands:
- Latest: `ls -t {APP_HOME}/daemons/<name>/run-*.log | head -1`
- All outcomes: `grep -H '^status:' {APP_HOME}/daemons/<name>/run-*.log`
- Failures: `grep -l '^status: \(failed\|timeout\)' {APP_HOME}/daemons/<name>/run-*.log`
- Tool calls: `grep '^tool:' <log>`
- Failed non-persistent run: no session left, but log holds the full turn.

Troubleshooting:
- Not firing: unit inactive; startup validation failed (journal lists files; unit may be `failed`, see Day-to-day); schedule does not match local time; previous run still active (`skipped` line). After downtime it fires at the next matching minute.
- Run failed: footer `error:` names cause (wrapped chain); check last tool call in turn section.
- Timed out: footer `status: timeout`; turn section shows where it stuck. Raise `timeout` if the task legitimately needs longer.
- Model mismatch (persistent): definition `model` differs from `meta.json`. Reset: delete `{APP_HOME}/daemons/<name>/session/` and `meta.json` (history lost, run logs kept); next run starts fresh. Never edit `meta.json` to fake a match.
- `already running`: another run of the same daemon holds `run.lock`; check pid from journal `started` line; never delete the lock under a live process.

Related:
- BlazeAI config (providers, keys, models, default model, compaction, flags, console commands) → `blazeai-help-config`
- disk skills → `skill-crud`
- Telegram bridge → `telegram-bridge-crud`
- explicitly dictated personal facts or standing rules → `user-info-crud`
