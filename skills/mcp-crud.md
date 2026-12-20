# MCP CRUD

## Related skills — load before use
- `skill-crud`

Mandatory first: `load_skill skill-crud`; its format, name, location, and content rules apply and are not repeated here.

Turns one MCP server into one disk skill that calls it through the Python client below. Create, change, or remove only on explicit user request.

Skill layout:
- `<name>/skill.md`: usage instructions.
- `<name>/scripts/client.py`: copy of `{APP_HOME}/scripts/mcp_client.py` (installed by BlazeAI); never write or edit it.
- `<name>/scripts/server.json`: connection, mode 0600; the only place for credentials.

server.json, exactly one form:
- stdio: `{"transport": "stdio", "command": "npx", "args": ["-y", "package"], "env": {"API_KEY": "..."}}`; `args`, `env` optional.
- Streamable HTTP: `{"transport": "http", "url": "https://host/mcp", "headers": {"Authorization": "Bearer ..."}}`; `headers` optional.
Unsupported: legacy SSE-only servers, OAuth login; say so and stop.

Create:
1. Ask: which server, its exact command or URL, required credentials. Never guess a package, URL, or variable name.
2. Python: `{APP_HOME}/scripts/venv/bin/python`, >= 3.10; venv created only with user approval; `pip install "mcp>=2"` there if missing or older (client uses the 2.x API). Failure: report, stop.
3. `cp {APP_HOME}/scripts/mcp_client.py <skill-dir>/scripts/client.py`; write `server.json` with credential fields empty; `chmod 600` server.json.
4. Each credential: one shell call that reads `$BLAZEAI_SECRET` (user types it hidden; it reaches only that process; output shows `[secret]`) and sets the field, e.g. `{APP_HOME}/scripts/venv/bin/python -c 'import json,os,sys;p=sys.argv[1];d=json.load(open(p));d["env"]["API_KEY"]=os.environ["BLAZEAI_SECRET"];json.dump(d,open(p,"w"),indent=2)' <skill-dir>/scripts/server.json`. Never ask for a credential in chat, never print it. Declined: ask the user.
5. `client.py tools`: read the tool list once.
6. Write `skill.md`: trigger (service, user's words); call `\{APP_HOME\}/scripts/venv/bin/python \{SKILL_DIR\}/scripts/client.py call <tool> '<json-object>'`; only the tools the user needs, one line each: name, purpose, args with types, optional marked; other tools: `client.py tools`; pitfalls below that apply.
7. Verify: one read-only call. Failure: fix or report; never leave a broken skill.

Change: read skill.md first; rerun `tools` when the server changed; credential rotation per step 4; client update: repeat the step 3 `cp`.
Remove: confirm the exact folder with the user, delete it.

Pitfalls:
- Every call starts a fresh server session: no state between calls; stateful servers (browser, login sessions) do not work.
- `npx`/`uvx` servers start slowly, first run downloads: raise the shell timeout.
- Client errors exit 1 with `error: <reason>`; a tool error is reported the same way.
