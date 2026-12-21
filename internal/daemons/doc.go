// Package daemons runs scheduled, unattended agent turns.
//
// WHAT: Parses daemon definition files ({APP_HOME}/daemons/*.md: strict
// frontmatter plus a task body), matches their cron-subset schedules, runs the
// minute-tick scheduler (-daemons), and executes one headless turn per run
// (-daemon <file>) with a flushed plain-text run log.
// HOW:  The scheduler spawns each due definition as a child process in its own
// process group, skips overlapping runs, and SIGTERMs the group on timeout
// (SIGKILL after a grace period). Runs
// always deny sudo and keep a persistent or a transient session per definition.
package daemons
