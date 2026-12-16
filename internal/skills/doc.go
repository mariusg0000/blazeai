// skills/doc.go — skill discovery, parsing, validation, and scoping.
// Discovers skills from builtin (embedded), global (app_home/skills/), and project
// (app_home/projects/<project>/skills/) sources. Skill files are plain text:
// the entire (trimmed) file content is the body. Resolves names across scopes.
// Layer: skill management. Dependencies: internal/platform.
package skills
