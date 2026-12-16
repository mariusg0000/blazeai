# Atomic state writes

WHAT: Selected persistent state files are replaced atomically so a process killed mid-write never leaves truncated or unparseable content.
HOW: One helper writes a temp file in the destination directory, fsyncs, applies the destination permissions, and renames over the destination. Errors propagate unchanged: no fallback, retry, backup file, or silent recovery.

## Scope
The atomic write helper and the state files that use it.

## Requirements

### [X] Atomic write helper
`atomicfile.Write(path, data, perm)`: `os.CreateTemp` in the destination directory (`<base>.*.tmp`, same filesystem) → write → `Sync` → `Chmod(perm)` (explicit, not subject to umask) → `Close` → `os.Rename`. The temp file is removed on every error return. Each failing step returns an error naming `path`. A reader sees either the complete previous or the complete new content.
Sources: `internal/atomicfile/atomicfile.go`

### [X] Covered call sites
`session.json` (0600), `config.json` and `model_adapters.json` (0600), compaction `summary.md` (0644), daemon `meta.json` (0600), Telegram `bridge.json` (0600), spilled tool outputs `outputs/NNN-<tool>.txt` (0600), worker memory reports and sub-session `task.md` (0644).
Sources: `internal/session/session.go`, `internal/config/config.go`, `internal/compaction/compaction.go`, `internal/daemons/run.go`, `internal/telegram/config.go`, `internal/runtime/output_bound.go`, `internal/runtime/agent_orchestration.go`

## Constraints
- Not converted (own semantics): the catalog cache writer (temp + flock + chmod + rename, no fsync) and Telegram `State.SaveTo` (validates, temp + rename, no fsync); `token-usage.json` is temp + rename without fsync. These are atomic for process death, not power loss.
- The helper replaces the destination: an existing symlink is replaced by a regular file, not followed. A read-only parent directory fails even when the destination is writable. Permissions are reset to `perm` on every overwrite.
- Parent directory is not fsynced; power-loss durability is out of scope.
- A SIGKILL between temp write and rename can leave a stray `*.tmp`; loaders open exact filenames and never read it, and nothing cleans it up.
- A real SIGKILL cannot be simulated in-process; the property is tested with a concurrent-reader test (`TestWriteIsAtomicUnderConcurrentReads`) plus the POSIX rename guarantee.
