# Linux-only support

WHAT: BlazeAI supports Linux only.
HOW: A single `platform.OS` value, a Linux shell chain, and Linux-only build and release targets; no other OS is accepted and no fallback exists.

## Scope
Supported operating system, shell chain, build and release targets.

## Requirements

### [X] Runtime is Linux-only
`platform.Detect()` returns `Linux` when `runtime.GOOS == "linux"`, else `ErrUnsupportedOS`. The shell chain is `bash` then `sh`; an unknown value is rejected. `OSInfo()` reads `/etc/os-release` `PRETTY_NAME`, falling back to `Linux`. The shell process-group helper builds under `//go:build linux`.
Rationale: no other OS is developed, deployed, or tested, so any other branch would be an untestable answer.
Sources: `internal/platform/platform.go`, `internal/tools/shell_process_linux.go`

### [X] Build, release, and docs are Linux-only
`scripts/release.sh` builds `linux/amd64` and `linux/arm64` tar.gz archives only; README and builtin skills describe Linux only.
Sources: `scripts/release.sh`, `README.md`
