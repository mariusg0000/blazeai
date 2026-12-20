# Daemons CRUD

Create/change daemons only on explicit user request. Never infer pattern.

Daemon = one Markdown file `{APP_HOME}/daemons/<name>.md`: strict `key: value` frontmatter between `---` lines, then task body. Scheduler `blazeai -daemons`: run due definitions each minute; each run = headless child `blazeai -daemon <file>`.

Create: ask, never assume; stop on any missing answer; no defaults beyond stated.
1. Run purpose + timing. `schedule`: cron subset, five fields (minute, hour, day-of-month, month, day-of-week); each `*`, number, range `a-b`, step `*/k` or `a-b/k`, comma list thereof. No names, no `@daily`-style aliases, no seconds field. Local time.
2. `dir`: absolute path, existing directory; never guess.
3. `model`: `provider/model` id in validated catalog, provider configured; never invent.
4. `persistent`: default `true` = session kept/resumed; later runs remember earlier. `false` = fresh empty session each run, cheaper, remembers nothing; temporary session folder deleted at run end.
5. `timeout`: Go duration (e.g. `10m`), size to task; expiry: scheduler kills run's whole process group.
6. `retain`: run logs kept, default `20`, minimum `1`; set only when 20 wrong.
7. `max_context_tokens`: required positive integer, prompt-token compaction threshold, size to model context window (e.g. `100000`); ask when unsure.

Runs always: all tools + skills; no capability fields. Sudo always denied; never depend on sudo.

Definition rules:
- Body fully self-contained: nobody at run time; no questions back/approvals/sudo. All needed instructions in body.
- No credentials in body/frontmatter: body + results persist in session history/run logs when persistent.
- Required keys: `model`, `schedule`, `timeout`, `dir`, `max_context_tokens`. Optional: `persistent` (default `true`), `retain` (default `20`). Unknown keys = errors.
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
1. Read back, re-check: required keys present, no unknown keys, schedule in cron subset, `dir` absolute + existing, model in catalog.
2. Summarize: schedule in words, timeout, persistence, run log location `{APP_HOME}/daemons/<name>/run-*.log`.
3. Offer immediate manual test: `blazeai -daemon {APP_HOME}/daemons/<name>.md` (scheduled path, tick = now). Never restart/relaunch runs unless user asks.

Scheduler (`blazeai -daemons`; one per app home, second start fails on `scheduler.lock`):
- Startup: create `{APP_HOME}/daemons/` if missing; sync catalog once; load + validate all definitions. Any invalid one (parse error/unknown model/bad `dir`) = exit listing all offenders; nothing runs until all fixed.
- Each local minute boundary: re-read all definitions. Valid edit: next tick, no restart. Invalid edit: journal report; previous valid set keeps running; bad edit never fires until fixed. Downtime minutes never replayed.
- Due, previous alive: skip (one journal line, no log). Else spawn same executable as `blazeai -daemon <abs path>`: own process group, stdout/stderr to scheduler's (journal).
- At `timeout`: SIGKILL child group, reap, timeout footer to log, prune logs. SIGINT/SIGTERM: kill live groups, reap, exit 0; no orphans.

One run (`blazeai -daemon <file>`):
- Take `run.lock` (TryLock): manual/scheduled same daemon never overlap; loser exits non-zero before building agent or writing log.
- Validate model; persistent only: check `meta.json`; last-run session, different model = error naming both; change nothing.
- Persistent: resume fixed session `{APP_HOME}/daemons/<name>/session/` (not project history; absent console `-c`/`-r`); automatic compaction applies. Non-persistent: temporary session `{APP_HOME}/daemons/<name>/transient-<pid>/` (workers + reports included); delete at run end; scheduler deletes after timeout kill; next run deletes leftovers. Remain: only run log + daemon-written files.
- Exactly one turn. User message `[<tick>]\n<body>`, tick local `2006-01-02 15:04 -07:00`. Sudo denied, no prompt. Exit 0 = clean turn.
- Child: footer on clean/error exit. Scheduler: only after timeout kill. Then prune `run-*.log` to `retain` (newest kept; nothing else deleted).

Systemd user unit (one scheduler all daemons; binary `%h/.local/bin/blazeai`, dev PC: wrapper script, works as-is):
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
`Restart=on-failure`: respawn on crash, not clean stop. No PATH/environment setup needed (user units: `HOME`; `ExecStart` absolute via `%h`).
2. `systemctl --user daemon-reload`
3. `loginctl enable-linger $USER` (without it, scheduler dies at logout)
4. `systemctl --user enable --now blazeai-daemons`
5. Verify: `systemctl --user status blazeai-daemons --no-pager` active; `journalctl --user -u blazeai-daemons -n 20 --no-pager` shows `daemons: started with N daemon(s)`.

Day-to-day, only on user request:
- After fixing definition failed at startup validation: unit `failed` (start limit hit) → `systemctl --user reset-failed blazeai-daemons`, then `systemctl --user restart blazeai-daemons`. Valid edits: no restart.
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

Run log (record of work): `{APP_HOME}/daemons/<name>/run-<UTC timestamp>-<pid>.log`, plain text, flushed per line (killed run still readable):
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
- Failed non-persistent run: session none left; log holds full turn.

Troubleshooting:
- Not firing: unit inactive; startup validation failed (journal lists files; unit maybe `failed`, see Day-to-day); schedule/local-time mismatch; previous active (`skipped` line). Post-downtime: next matching minute.
- Run failed: footer `error:` = cause (wrapped chain); last tool call in turn section.
- Timed out: footer `status: timeout`; turn section shows stuck point. Raise `timeout` if task legitimately needs longer.
- Model mismatch (persistent): definition `model` differs from `meta.json`. Reset: delete `{APP_HOME}/daemons/<name>/session/` + `meta.json` (history lost; logs kept); next run fresh. Never edit `meta.json` to fake match.
- `already running`: same-daemon run holds `run.lock`; pid from journal `started` line; never delete lock under live process.

Related:
- BlazeAI config (providers, keys, models, default model, compaction, flags, console commands) → `blazeai-help-config`
- disk skills → `skill-crud`
- Telegram bridge → `telegram-bridge-crud`
- explicitly dictated personal facts or standing rules → `user-info-crud`
