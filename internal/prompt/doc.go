// prompt/doc.go — prompt assembly from disk sources on every LLM call.
// Rebuilds the runtime prompt part in order: universal sysprompt,
// transport prompt, host helpers, skills section, AGENTS.md. Prompt templates
// are read from the compile-time embedded prompts filesystem on every build.
// Skills include immutable builtin, global, and project-scoped discovery.
// Dynamic template values are raw content; templates own headings and delimiters.
// Replaces {VARIABLE_NAME} placeholders at build time.
// Layer: prompt construction. Dependencies: internal/skills, internal/platform.
package prompt
