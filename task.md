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
- Round 2 (user: "fa un test cu o sarcina mai mare"): contract-2.md, `exec -list`, BASE2 = commit adding contract-2.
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
- [X] 4. Run coder-haiku-low on contract-2 — round 1, 70cec86
- [X] 5. Run blz on contract-2 — round 1, b8d9ecb
- [X] 6. Report round 2 — sent, waiting for the user
- [ ] 7. Clean up worktrees and bench branches (no delivery)

## Coder sessions
- coder-haiku-low: a9dbb116d869323b1
- blz: session 2f427d

## Run log
- coder-haiku-low: T0 2026-12-18T13:15:32Z, T1 2026-12-18T13:16:05Z, rounds 1, commit 6487b34
- blz: T0 2026-12-18T13:16:12Z, T1 2026-12-18T13:16:45Z, rounds 1, commit da3fe6b

## Current
Task: 7
Subtask: 7
Stage: implement
Coder session: none
Next action: wait for the user; then remove all bench worktrees and branches.

## Issues
- none

## Run log 2
- BASE2: 2748870
- coder-haiku-low: agent a95026ecc671e13d4, T0 2026-12-18T13:18:32Z
- coder-haiku-low: T1 2026-12-18T13:19:51Z, round 1 accepted, commit 70cec86 (minor: bufio.Scanner 64KB line limit fails whole list)
- blz: T0 2026-12-18T13:19:52Z
- blz: session 98a095, T1 2026-12-18T13:20:54Z, round 1, commit b8d9ecb
- blz48k: session e938fc, T0 2026-12-18T13:22:51Z, T1 2026-12-18T13:23:42Z, round 1, no compaction (max prompt ~27k < 48k)
- blz20k: session ea10de, T0 2026-12-18T13:24:09Z, T1 2026-12-18T13:25:05Z, round 1, 1 compaction

## Round 5 — contract-3 (read-only exec workers, ~28 files), blz profile 48k
- BASE3: 8cc9f2e
- coder-haiku-low: agent a5eeb99e0b192fc9c, T0 2026-12-18T13:27:46Z
