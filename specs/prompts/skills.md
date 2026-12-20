# Skills

WHAT: Plain-text instruction files the model loads on demand through `load_skill`.
HOW: The skill name is the only description in the prompt; before each new task the model checks the skill list and loads useful skills, otherwise it loads none.

## Scope
Skill file format and naming, scopes, discovery, loading, deterministic skill suggestion, and the builtin skills.

## Requirements

### [X] Format and naming
The entire trimmed file content is the body; no sections or markers; empty content is invalid (`ErrMissingBody`); legacy marker-format files parse as plain text. New names are at most 5 lowercase hyphen-separated domain keywords (rule in the `skill-crud` builtin). Disk skill folders may hold `scripts/` for reusable scripts run via shell (Python via the app venv), referenced as `{SKILL_DIR}/scripts/<file>`.
Rationale: names made of domain keywords describe a skill well enough at about 1/20th of the prompt cost of descriptions, and plain-text files need no format layer.
Sources: `internal/skills/skills.go`, `skills/skill-crud.md`

### [X] Scopes, discovery, and loading
- Scopes: builtin `<name>.md` at the embedded FS root (`builtin/<name>`); global `app_home/skills/<name>/skill.md` (`global/<name>`); project `app_home/projects/<project>/skills/<name>/skill.md` (`project/<name>`).
- `DiscoverAll(workDir, builtinFS)`: builtins first, then disk global and project; a disk skill whose bare name collides with a builtin is skipped. An empty disk skill is a non-fatal `CompatDiag` surfaced as `[SKILL COMPATIBILITY DIAGNOSTICS]` with guidance to `load_skill skill-crud`; other read errors are fatal. A bare name resolves builtin first, then global; an explicit prefix does an exact lookup.
- `load_skill` returns the expanded body (variables incl. `{SKILL_DIR}`: the real dir for global and project, empty for builtin) as an ordinary persisted tool result; there is no active-skill state, no unload; re-calls create new results. The `[SKILLS]` name list appears only in the main prompt: worker children get no name list and no `load_skill` tool.
Sources: `internal/skills/skills.go`, `internal/tools/skill_tools.go`

### [X] Skills for worker children
Worker children receive skills only as named by the delegator (`worker` tool `skills`), rendered in their system prompt; see [worker delegation](../runtime/worker.md). They keep no `load_skill` tool and no `[SKILLS]` name list.
Specialized sub-agent = `worker` `skills` set only: no agent types, registry, or per-agent config; a skill's text may declare related skills + per-domain delegation rule (composition in skill text, runtime one generic child); set persisted per sub-session, survives resume ([skill-based specialized sub-agents](../runtime/worker.md#x-skill-based-specialized-sub-agents)).
Sources: `internal/runtime/agent_orchestration.go` (`resolveWorkerSkills`), `internal/prompt/prompt.go` (`buildWorkerSkillsSection`)

### [X] Builtin skills (embedded, immutable)
`skill-crud` (skill authoring and repair; depot catalog URL configurable via `{SKILL_CATALOG_URL}`, from settings key `skill_catalog_url`, default this depot), `daemons-crud` ([daemons](../daemons/daemons.md)), `telegram-bridge-crud` (bridge instances: `bridge.json`, `state.json`, systemd hosting, troubleshooting), `blazeai-help-config` (LLM-assisted config reconfiguration, helper setup), `user-info-crud` ([user info](user-info.md)), `mcp-crud` (MCP servers as disk skills, below).
Sources: `skills/`

### [X] MCP skills (`mcp-crud` builtin)
`mcp-crud` is instructions only: the model loads `skill-crud` first (format, naming, location rules not repeated) and turns one MCP server into one disk skill: `<name>/skill.md` (call syntax, needed tools one line each), `<name>/scripts/client.py` (copied with `cp` from the installed [MCP client](#x-mcp-client-installed-on-disk)), `<name>/scripts/server.json` (0600; exactly stdio `command`/`args`/`env` or Streamable HTTP `url`/`headers`; the only place for credentials, written through [secret input](../runtime/core.md#x-secret-input)). The client needs the app venv with `mcp>=2`: `tools` prints `server: <name> <version>`, the server's `instructions` text when present (after an `instructions:` line), then `name(arg: type, opt?: type) — first description line` (a parameter with an `enum` shows its allowed values joined by `|` instead of the type); `tools <tool>` prints that tool's full description and its input schema as compact JSON; `call <tool> <args>` takes the arguments object inline, from a UTF-8 file (`@<path>`), or from stdin (`-`), so large payloads avoid argument limits and shell quoting; it prints text content (image blocks decoded to new temp files, `.png`/`.jpg`/`.bin` by MIME type, and printed as `[image saved: <path>]` for the model to read; other non-text blocks as `[<type> content omitted]`; structured content as compact JSON); invalid config, unreadable argument file or stdin, invalid arguments, connection, or tool errors print `error: <reason>` and exit 1; bad usage exits 2. No Go code, no registry tools, no prompt tokens until loaded.
Rationale: MCP servers become ordinary on-demand skills over the existing shell and venv, so unused servers cost no tokens and the runtime gains no protocol code.
Limits: every call starts a fresh server session (stateful servers unsupported); no legacy SSE, no OAuth login (deferred); workers only when named in `worker` `skills`, since they have no `load_skill`; stdio server stderr passes through.
Sources: `skills/mcp-crud.md`, `skills/skill-crud.md`

### [X] MCP client installed on disk
The generic client lives in `assets/mcp_client.py`, embedded in the binary. Every startup (all modes) atomically writes it to `{APP_HOME}/scripts/mcp_client.py` (0644, overwritten so it always matches the binary); a write error stops startup (`cannot install MCP client: …`). `mcp-crud` has the model `cp` it into `<skill>/scripts/client.py` and repeat the `cp` to update an existing skill's client; it contains no client source.
Rationale: the client text cost ~1.5k input tokens per `mcp-crud` load and ~1.5k output tokens per creation, and a weak model could corrupt it while copying; `cp` costs one short shell call.
Sources: `assets/mcp_client.py`, `embed.go`, `main.go` (`installMCPClient`), `skills/mcp-crud.md`

### [X] Deterministic skill suggestion
Main agent only (worker children disabled), scanned before each LLM call over the history delta since a cursor that advances to the end of history on every scan. Keywords come from discovered skill names (`DiscoverAll`): bare name with `builtin`/`global`/`project` scope stripped, split into `[a-z0-9]+` tokens of length >= 3, deduplicated. Scanned text is only user content, assistant content, and assistant tool-call `purpose` arguments, tokenized lowercase with diacritic folding; a skill triggers bidirectionally when a token has a keyword as prefix (`strings.HasPrefix(tok, kw)`) or a token of length >= 3 is a prefix of a keyword (`len(tok) >= 3 && strings.HasPrefix(kw, tok)`; e.g. `fixing` triggers `fix`, `brain` triggers `braindump`, `cod` triggers `coding`; `in` triggers nothing in reverse, `prefix` does not trigger `fix`). Excluded: system messages, tool results, reasoning, other tool-call arguments, compaction summary and retained tail (cursor starts past them), and marker text itself (stripped before tokenizing). Names in the marker use display form — `builtin/` and `global/` scope prefixes stripped, `project/` kept — the same form as the `[SKILLS]` list (`displaySkillName`); dedup state (suggested/loaded) is keyed by display name, and markers written with full registry names still dedup (normalized on parse/rebuild). Triggered names, sorted, are appended as `"\n"` + literal `[skill suggestion: <names> - load if appropriate]` to the last history message (`string` or `[]interface{}` content) and the session is saved. Each skill is suggested at most once per compaction epoch, and suggestion is suppressed for a skill already loaded via `load_skill` in the epoch. Successful compaction clears suggested/loaded state with cursor at the end of the rebuilt history; session bind/resume rebuilds suggested names from markers and loaded names from `load_skill` calls after the last summary, with cursor at the end.
Sources: `internal/runtime/skill_suggestion.go` (`scanSkillSuggestions`, `skillKeywordsFromNames`, `tokenizeSkillText`, `scannableTexts`, `scanMessages`, `appendSkillSuggestionMarker`, `resetAfterCompaction`, `rebuildSkillSuggestState`), `internal/runtime/runtime.go` (`scanSkillSuggestions` call in turn loop, `resetAfterCompaction` after compaction, `rebuildSkillSuggestions` on bind)
