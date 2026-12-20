# MCP CRUD

## Related skills — load before use
- `skill-crud`

Mandatory first: `load_skill skill-crud`; format, name, location, content rules apply, not repeated here.

Turns one MCP server into one disk skill calling it via Python client below. Create/change/remove only on explicit user request.

Skill layout:
- `<name>/skill.md`: usage instructions.
- `<name>/scripts/client.py`: copy of `{APP_HOME}/scripts/mcp_client.py` (installed by BlazeAI); never write/edit it.
- `<name>/scripts/server.json`: connection, mode 0600; only place for credentials.

server.json, exactly one form:
- stdio: `{"transport": "stdio", "command": "npx", "args": ["-y", "package"], "env": {"API_KEY": "..."}}`; `args`, `env` optional.
- Streamable HTTP: `{"transport": "http", "url": "https://host/mcp", "headers": {"Authorization": "Bearer ..."}}`; `headers` optional.
Unsupported: legacy SSE-only servers, OAuth login; say so, stop.

Create:
1. Ask: which server, exact command or URL, required credentials. Never guess package, URL, or variable name.
2. Python: `{APP_HOME}/scripts/venv/bin/python`, >= 3.10; venv only with user approval; `pip install "mcp>=2"` there if missing/older (client uses 2.x API). Failure: report, stop.
3. `cp {APP_HOME}/scripts/mcp_client.py <skill-dir>/scripts/client.py`; write `server.json`, credential fields empty; `chmod 600` server.json.
4. Each credential: one shell call reading `$BLAZEAI_SECRET` (user types it hidden; it reaches only that process; output shows `[secret]`) and sets the field, e.g. `{APP_HOME}/scripts/venv/bin/python -c 'import json,os,sys;p=sys.argv[1];d=json.load(open(p));d["env"]["API_KEY"]=os.environ["BLAZEAI_SECRET"];json.dump(d,open(p,"w"),indent=2)' <skill-dir>/scripts/server.json`. Never ask credential in chat, never print it. Declined: ask user.
5. `client.py tools`: read tool list once.
6. Write `skill.md`: call `\{APP_HOME\}/scripts/venv/bin/python \{SKILL_DIR\}/scripts/client.py call <tool> '<json-object>'`; only tools user needs, one line each: name, purpose, args with types, optional marked; other tools: `client.py tools`; pitfalls below that apply.
7. Verify: one read-only call. Failure: fix or report; never leave broken skill.

Change: read skill.md first; rerun `tools` when server changed; credential rotation per step 4; client update: repeat step 3 `cp`.
Remove: confirm exact folder with user, delete it.

Pitfalls:
- Every call starts fresh server session: no state between calls; stateful servers (browser, login sessions) do not work.
- `npx`/`uvx` servers start slowly, first run downloads: raise shell timeout.
- Client errors exit 1 with `error: <reason>`; tool error reported same way.
