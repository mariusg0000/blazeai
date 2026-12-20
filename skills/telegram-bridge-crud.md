# Telegram Bridge CRUD

Create, change, or remove instances only on explicit user request, never from an inferred pattern.

Instance = folder `{APP_HOME}/telegram/<instance>/`: `bridge.json` (static config), `state.json` (selected model, maintained by bridge), `session/` (fixed session). One process `blazeai -telegram <instance>` = one bot = one chat = one agent.

Create: ask, never assume; stop on any missing answer; no defaults beyond those stated here.
1. Instance name = folder name: max 4 lowercase hyphenated keywords; no path separators.
2. `workdir`: absolute path of an existing directory; never guess.
3. `bot_token`: user gets it from BotFather (`/newbot`). Secret: store only in `bridge.json` (mode 0600); never echo in chat, summaries, logs.
4. `allowed_chat_id`: numeric, from user (positive = user chat, negative = group); via `@userinfobot` or from an update after messaging the bot; never guess.
5. `selected_model`: `provider/model` id present in the validated catalog, provider configured; never invent.
6. `max_context_tokens`: positive integer, prompt-token compaction threshold, sized to the model's context window; later `/ctx` bounded 10000-400000.
7. `sudo_password` (optional): enables sudo approval buttons; never typed in chat. When present, `bridge.json` must be mode 0600; validated at startup.

Files:
- `bridge.json`: exactly `bot_token`, `allowed_chat_id`, `workdir`, `max_context_tokens`, all required; plus optional `sudo_password`. Missing or invalid field stops startup naming it. `sudo_password` present requires mode 0600 and startup validation. Example: `{"bot_token": "123456:replace-me", "allowed_chat_id": 123456789, "workdir": "/absolute/path/to/workdir", "max_context_tokens": 100000}`
- `state.json`: `{"selected_model": "provider/model-name"}`; must exist before first start (missing = startup error); bridge maintains it afterward (`/model` persists there).
- Both read at startup: never edit while the bridge runs; state edits get overwritten.

After writing:
1. Read both back, check without printing token: JSON parses, 4 fields present, workdir is a directory, chat id non-zero, model resolves in catalog.
2. Summarize: instance, workdir, model, chat id; never token.
3. Offer test: foreground `blazeai -telegram <instance>` (blocks terminal; Ctrl+C stops) or systemd unit; then message bot `/help`, then plain text.

Behavior:
- Startup: config → state → session → agent → publish bot commands → polling. Invalid file exits naming it; nothing runs until all are fixed.
- Outbound long-poll, 30s timeout; pending updates drained at startup; transient errors retry after 2s; auth/token failure terminates. No inbound port.
- One turn at a time; input during a turn gets `Busy` and is dropped; `/stop` cancels the turn.
- Bridge-local commands, never sent to model: `/help`, `/start`; `/model` (staged provider → model selection or direct id; persists state.json); `/ctx [n|nk]` (10000-400000; saves bridge.json before applying); `/new` resets conversation; `/exit` closes session, bridge stays online. `@botname` suffix accepted.
- Photos: largest variant downloaded (20 MB cap) to session images folder; turn carries its path for read_file. Other media ignored.
- Sudo: without `sudo_password`, sudo requests fail in bridge. With it (0600, validated at startup), sudo command shown with Yes/No/Always buttons; password from `bridge.json`, never chat. Always = session only; cleared by `/new`, `/exit`.
- Startup model = state.json `selected_model` (overrides config default); change via `/model`, not config.

Systemd user unit, one per instance; binary `%h/.local/bin/blazeai` (dev PC: wrapper script, works as-is):
1. Write `~/.config/systemd/user/blazeai-telegram@.service`:
```ini
[Unit]
Description=BlazeAI telegram bridge (%i)
After=network-online.target

[Service]
ExecStart=%h/.local/bin/blazeai -telegram %i
Restart=on-failure

[Install]
WantedBy=default.target
```
`Restart=on-failure`: respawns after crashes, not after clean stop.
2. `systemctl --user daemon-reload`
3. `loginctl enable-linger $USER` (runs without login session)
4. `systemctl --user enable --now blazeai-telegram@<instance>`
5. Verify: `systemctl --user status blazeai-telegram@<instance> --no-pager` active; message bot `/help`.

Day-to-day, only on user request:
- `systemctl --user restart|stop|disable blazeai-telegram@<instance>`. Remove unit: disable, delete unit file, daemon-reload.
- Token rotation: revoke old token in BotFather, edit bridge.json while stopped, restart unit.
- Remove instance: stop unit, confirm exact folder with user, delete `{APP_HOME}/telegram/<instance>/` (token, state, session inside).

Logs: no log files; foreground terminal or journal: `journalctl --user -u blazeai-telegram@<instance> --no-pager` (`-f` follows); startup errors name file/field.

Troubleshooting:
- Exits at once: error names file/field; fix while stopped, restart.
- Bot silent: wrong `allowed_chat_id` (only that chat answered); bot blocked or not started in chat; process down (check unit); token revoked (auth failure terminates; put new BotFather token in bridge.json).

Related:
- BlazeAI config (providers, keys, models, default model, compaction, flags, console commands) → `blazeai-help-config`
- scheduled or headless tasks, daemons → `daemons-crud`
- disk skills → `skill-crud`
- explicitly dictated personal facts or standing rules → `user-info-crud`
