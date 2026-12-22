# Connector CRUD

## Related skills — load before use
- `skill-crud`

## Related skills — load when a step names it
- `mcp-crud`

One external system = one disk skill `<system>-connector` whose script performs the requested operations; `skill-crud` format, location, secrets, content rules apply. Create, change, or remove only on explicit user request.

Name: `<system>` = 1-2 keywords, the word the user types for that system (`bank-connector`).

Skill layout:
- `<name>/skill.md`: operations and usage.
- `<name>/scripts/`: one script, one subcommand per operation.
- `<name>/scripts/config.json`: address, paths, credentials; mode 0600; only place for credentials.

Access method: the first one that covers the needed operations and works on this machine; combine methods when one does not cover all:
1. MCP server from the system's vendor: load `mcp-crud`, follow it instead of this skill. Third-party MCP server: only if the user chooses it.
2. Official API.
3. CLI.
4. Import and export files.
5. Database: read-only access.

Create:
1. Ask: system, access methods with documentation (URL, file, command), needed operations, required credentials. Endpoints, commands, file formats: only from documentation or observed output; missing: ask.
2. Tell user the chosen method and the operation list, each marked read or write. The list covers the user's goal from start to finish; name every part no operation covers.
3. Write `config.json`, credential fields empty; `chmod 600`; fill each credential by one shell call reading `$BLAZEAI_SECRET`.
4. Write the script; Python: standard library unless insufficient, extra packages only with user approval.
   - Delegated to a worker: pass `connector-crud` and `skill-crud` in its `skills`.
   - Only requested operations. Output: only fields the user needs; lists: `--limit` and total count.
   - Timeout on every request and command. Failure: exit 1, `error: <reason>` with the system's own message, never credentials. Never repeat a failed write automatically.
   - Write operation: without `--confirm` prints exactly what would change and changes nothing; with `--confirm` executes.
5. Write `skill.md`: call `\{APP_HOME\}/scripts/venv/bin/python \{SKILL_DIR\}/scripts/<file> <operation> <args>`; one line per operation: name, read or write, args with types, output; system limits and pitfalls. With write operations add: `Write operation: run without --confirm, show the user the output, run with --confirm only after the user agrees.`
6. Verify: one read call; write operations: only without `--confirm`, real execution only with user approval. Failure: fix or report; never leave broken skill.

Change: read `skill.md` and the script first; new operation: steps 4-6; credential rotation: step 3.
Remove: confirm exact folder with user, delete it.
