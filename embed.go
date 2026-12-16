// embed.go — Go embed directives for builtin assets (prompts, skills, and the MCP client).
// Embeds the prompts/ and skills/ directories and the MCP client script into the
// binary at compile time, making the application a single self-contained executable.
// Layer: application entry. Embedded in package main at project root.

package main

import "embed"

//go:embed prompts/*
var embeddedPrompts embed.FS

//go:embed skills
var embeddedBuiltinSkills embed.FS

//go:embed assets/mcp_client.py
var embeddedMCPClient []byte
