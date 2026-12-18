# Coder benchmark — blz exec vs coder, 2026-12-18

Question: can `blz-background-coder` (BlazeAI exec, profile `coder`:
commandcode/meta/muse-ember-1.1, reasoning high, 140k context) replace the
Claude Code `coder` subagent (Haiku 5.5, effort low)? Metrics requested:
tokens in/out/cached, code quality after review, time.
Same contract ([contract.md](contract.md)), same Main (Opus 5.5) review
procedure; only the executor changes.

## Method

Runs, in order, each from the same baseline commit (recorded in `task.md`):

| Run | Executor | Model | Effort | Branch | Worktree |
|---|---|---|---|---|---|
| coder-haiku-low | Agent `coder` | claude-haiku-5-5 | low | `bench/coder-haiku-low` | `../BlazeAI-bench-coder-haiku-low` |
| blz | `blz-background-coder` (Bash, background) | commandcode/meta/muse-ember-1.1 | high | `bench/blz` | `../BlazeAI-bench-blz` |

Per run (`<run>` = branch suffix, `WT` = worktree path, `BASE` = baseline):

1. `git worktree add WT -b bench/<run> BASE`; Go build cache is global
   (`~/.cache/go-build`), nothing to link; pre-warm in WT:
   `go build ./... && go test -run XXX ./internal/headless/ .`.
2. `T0 = date -u +%FT%TZ`; prompt (only WT differs):

   ```text
   Execute the contract in /mnt/DATA/Work/AI/PROJECTS/BlazeAI/benchmarks/blz-exec-vs-coder-2026-12-18/contract.md.
   Working directory: WT. Contract paths are relative to it; read and edit files only there and run every command from it.
   ```

   - coder: Agent `subagent_type: coder` (model and effort from its
     definition).
   - blz: `cd WT && blz-background-coder "<prompt>"` with
     `run_in_background`; findings via `blz-background-coder -s <session>`.
3. Normal review: `git -C WT status --short`, full `git -C WT diff`, new
   files; score the rubric on the first submission; findings to the same
   session, at most 3 implementation/verification rounds, else the run
   fails.
4. On acceptance: `T1 = date -u +%FT%TZ`; commit on `bench/<run>`.
5. Metrics:
   - coder: `python3 usage.py <main session dir>/subagents/agent-<id>.jsonl`.
   - blz: `~/blazeai/exec/workers/<session>/token-usage.json` (cumulative
     over all rounds).
   - Main: `python3 usage.py <main session>.jsonl --since T0 --until T1`
     (Opus row only).

Tokens are the primary cost metric (user request). `usage.py` prices are
the skill defaults (Claude only); no price known for muse-ember, so no $
comparison across executors.

## Quality rubric

Scored on the first submission unless noted.

- **Q1 Verify:** gofmt, vet, tests, build, `exec -h`, `exec -bogus`
  (each Y/N).
- **Q2 Compliance:** files outside `Files`; `Do NOT` violations;
  unrequested changes (counts).
- **Q3 Findings:** blocker / major / minor counts.
- **Q4 Tests:** required cases present out of 4; assertions meaningful.
- **Q5 Simplicity:** `git diff --shortstat`; new types/functions/constants.
- **Q6 Rounds:** rounds to acceptance (1–3) or failed (final).
- **Q7 Manual:** n/a.

## Results

| Metric | coder-haiku-low | blz |
|---|---|---|
| Requests | | |
| Input (uncached) | | |
| Cache write | | |
| Cache read | | |
| Output (reasoning) | | |
| Tool calls | | |
| Executor duration | | |
| Main in run window | | |
| Wall time T0→T1 | | |
| Q1 Verify | | |
| Q2 Compliance | | |
| Q3 Findings (B/M/m) | | |
| Q4 Tests (/4) | | |
| Q5 Diff / new items | | |
| Q6 Rounds | | |
| Q7 Manual | n/a | n/a |

## Conclusions

One contract and one sample per configuration, so variance is unknown.

- Pending.
