# Benchmark: blz-background-coder vs coder subagent
Status: active

## Request
Test `blz-background-coder` (BlazeAI exec, profile `coder`) against the
current `coder` subagent (Haiku 5.5, effort low) with the coder-benchmark
skill. Metrics: tokens in/out/cached, code quality after review, time.

## Scope
- One task (`blazeai exec` help + usage hint), one sample per executor.
- Winner is not delivered to `main`; bench branches deleted after the report.
- No global Claude rules written (user: "inca nu scrie nimic global").
- No specs design (not delivered), no manual check.

## Decisions
- Runs: coder-haiku-low, then blz; sequential.
- Task proposed by Main (user: "You propose").
- Tokens are the cost metric; no $ for muse-ember (no price known).

## Benchmark
- Dir: `benchmarks/blz-exec-vs-coder-2026-12-18/`
- Baseline commit (BASE): d4001f6
- Main transcript: `/home/marius/.local/share/ccam/profiles/marius_01/projects/-mnt-DATA-Work-AI-PROJECTS-BlazeAI/dd4f50b3-423c-4d41-a3ac-5fd649e3cdc2.jsonl`

## Tasks
- [X] 0. Planning — contract, results, BASE d4001f6
- [X] 1. Run coder-haiku-low — accepted round 1, 6487b34
- [X] 2. Run blz — accepted round 1, da3fe6b
- [X] 3. Report — sent, waiting for the user
- [ ] 4. Clean up worktrees and bench branches (no delivery)

## Coder sessions
- coder-haiku-low: a9dbb116d869323b1
- blz: session 2f427d

## Run log
- coder-haiku-low: T0 2026-12-18T13:15:32Z, T1 2026-12-18T13:16:05Z, rounds 1, commit 6487b34
- blz: T0 2026-12-18T13:16:12Z, T1 2026-12-18T13:16:45Z, rounds 1, commit da3fe6b

## Current
Task: 4
Subtask: 4
Stage: implement
Coder session: none
Next action: wait for the user; then remove worktrees and bench branches.

## Issues
- none
