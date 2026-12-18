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
- [ ] 1. Run coder-haiku-low (depends on 0)
- [ ] 2. Run blz (depends on 0)
- [ ] 3. Report; stop and wait for the user
- [ ] 4. Clean up worktrees and bench branches (no delivery)

## Coder sessions
- coder-haiku-low: none
- blz: none

## Run log
- coder-haiku-low: T0 -, T1 -, rounds -, commit -
- blz: T0 -, T1 -, rounds -, commit -

## Current
Task: 1
Subtask: 1
Stage: implement
Coder session: none
Next action: run 1 (coder-haiku-low): worktree from d4001f6, pre-warm, T0, launch coder.

## Issues
- none
