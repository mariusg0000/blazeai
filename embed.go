// embed.go — Go embed directives for builtin assets (prompts, skills, and the MCP client).
// Embeds the prompts/ and skills/ directories and the MCP client script into the
// binary at compile time, making the application a single self-contained executable.
// Layer: application entry. Embedded in package main at project root.

package main

import "embed"

//go:embed prompts/compaction.main.md prompts/compaction.oversized.md prompts/compaction.worker.md prompts/readme.md prompts/sysprompt.md prompts/transport.console.md prompts/transport.daemon.md prompts/transport.telegram.md prompts/worker.md prompts/advisor-system.md prompts/opinion-marker-final.md prompts/opinion-marker-first.md prompts/opinion-marker-act.md prompts/second-opinion-final.md prompts/second-opinion-first.md
//go:embed prompts/tools/append_note.md prompts/tools/compact.md prompts/tools/jobs.md prompts/tools/load_skill.md prompts/tools/model_change.md prompts/tools/read_file.md prompts/tools/replace_block.md prompts/tools/shell.md prompts/tools/sudo_shell.md prompts/tools/web_fetch.md prompts/tools/web_search.md prompts/tools/worker.md prompts/tools/worker_done.md prompts/tools/write_file.md
var embeddedPrompts embed.FS

//go:embed skills
var embeddedBuiltinSkills embed.FS

//go:embed assets/mcp_client.py
var embeddedMCPClient []byte
