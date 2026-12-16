# MCP client installed on disk
Status: completed

## Request
Session analysis showed the model rewrote the whole `client.py` from the
`mcp-crud` text. Proposal accepted ("da, fa asa"): BlazeAI writes the embedded
client to `{APP_HOME}/scripts/mcp_client.py` at startup; `mcp-crud` uses `cp`.

## Scope
Embedded client asset, startup install, `mcp-crud` text update. Not: changes
to client behavior, existing disk skills, shared client across skills.
Acceptance: `specs/prompts/skills.md` → "MCP client installed on disk".

## Decisions
- Client source in `assets/mcp_client.py`, own embed var; not under `skills/`
  (builtin skills dir holds skill files only).
- Written every startup, all modes, overwrite (always matches binary); write
  error stops startup (no fallback rule).
- Each skill keeps its own copy (earlier decision); `cp` also refreshes it.

## Tasks
- [X] 1. Install embedded MCP client, update mcp-crud — delivered, spec [X]
  - [X] 1.1 Asset, embed, startup install, tests — this commit

## Contracts
### 1.1 Asset, embed, startup install, tests
Goal: the binary embeds the MCP client and writes it to
`{APP_HOME}/scripts/mcp_client.py` at every startup.
Files: `assets/mcp_client.py` (new), `embed.go`, `main.go`, `main_test.go`
Steps:
1. Create `assets/mcp_client.py` with exactly the content of the ```python
   block under `client.py:` in `skills/mcp-crud.md` (byte-identical, ending
   with its final newline). Do not edit `skills/mcp-crud.md`.
2. `embed.go`: embed the file (e.g. `//go:embed assets/mcp_client.py` into a
   `[]byte`).
3. `main.go`: right after `platform.Bootstrap()` succeeds, for all modes,
   write the bytes to `<AppHome>/scripts/mcp_client.py` with
   `internal/atomicfile` (mode 0644), overwriting. Error →
   `cannot install MCP client: <err>` returned (startup stops). Small helper
   taking the app home path, so it is testable.
4. Doc comment WHAT/HOW on the helper.
Tests:
- Helper on a temp home with `scripts/`: file created, bytes equal the
  embedded asset, mode 0644.
- Stale content present: replaced by the embedded bytes.
- `scripts` path is a regular file (cannot write): error returned.
Do NOT: change client behavior, `skills/`, platform subfolders, other startup
steps.
Verify: `go build ./... && go vet . && go test . ./internal/...`; also report
the `cmp` result between the asset and the python block extracted from
`skills/mcp-crud.md`.
Stop if: the app home path is not available at that point in `main.go`;
atomicfile cannot set the mode.

## Current
Task: 1
Subtask: 1.1
Stage: close
Coder session: ac6b4e9df60ad08df
Next action: none; plan completed.

## Issues
- none
