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
| Requests | 6 | 9 |
| Input (uncached) | 12 | 30,064 |
| Cache write | 33,037 | 0 (not reported) |
| Cache read | 122,700 | 61,984 |
| Output (reasoning) | 4,988 (n/a) | 4,620 (1,271) |
| Tool calls | 11 | 10 (progress lines) |
| Executor duration | 25 s | 25 s |
| Main in run window | 5 req, 443,900 cache read, 966 out | 3 req, 284,776 cache read, 833 out |
| Wall time T0→T1 | 33 s | 33 s |
| Q1 Verify | 6/6 Y | 6/6 Y |
| Q2 Compliance | 0 / 0 / 0 | 0 / 0 / 0 |
| Q3 Findings (B/M/m) | 0/0/0 | 0/0/0 |
| Q4 Tests (/4) | 4/4 | 4/4 |
| Q5 Diff / new items | +73 −4; Usage, execUsageFail, Parse unwraps ErrHelp (unneeded) | +73 −6; Usage, execFailWithUsageHint; Parse logic unchanged |
| Q6 Rounds | 1 | 1 |
| Q7 Manual | n/a | n/a |

## Conclusions

One contract and one sample per configuration, so variance is unknown.

- **Quality:** both accepted in round 1 with no findings; identical Usage
  literal and behavior. blz kept `Parse` logic unchanged (the existing `%w`
  wrap already preserves `flag.ErrHelp`); coder added a redundant unwrap.
- **Tokens:** coder 155.7k input total (mostly cache), 5.0k output; blz
  92.0k input (30.1k uncached, 62.0k cached), 4.6k output.
- **Time:** equal, 25 s executor, 33 s T0→T1.
- **Main:** review cost similar; blz needs no subagent transcript, result read
  from the `--- result ---` block.
- **Answer:** on this small task blz-background-coder matches coder Haiku low
  in quality and time; task too small to separate them.
- Caveats: one sample, a small task, blz ran second (Main had already
  reviewed one solution).
- Winner: none delivered (test only); coder profile left at 100k context.

## Round 2 — contract-2 (`exec -list`), BASE2 2748870

| Metric | coder-haiku-low | blz |
|---|---|---|
| Requests | 14 | 15 |
| Input (uncached) | 28 | 52,446 |
| Cache write | 42,442 | 0 (not reported) |
| Cache read | 462,371 | 200,932 |
| Output (reasoning) | 14,336 (n/a) | 12,061 (4,541) |
| Tool calls | 17 | 20 (progress lines) |
| Executor duration | 67 s | 54 s |
| Main in run window | 4 req, 447,180 cache read, 727 out | 3 req, 364,925 cache read, 1,100 out |
| Wall time T0→T1 | 79 s | 62 s |
| Q1 Verify | 6/6 Y | 6/6 Y |
| Q2 Compliance | 0 / 0 / 0 | 0 / 0 / 0 |
| Q3 Findings (B/M/m) | 0/0/1 | 0/0/1 |
| Q4 Tests (/9) | 9/9 | 9/9 |
| Q5 Diff / new items | +316 −9; readSessions, ListSessions, sessionState, sessionTask, const | +322 −15; rankedSessions, ListSessions, sessionState, sessionTask, 2 struct fields |
| Q6 Rounds | 1 | 1 |
| Commit | 70cec86 | b8d9ecb |

- coder minor: `bufio.Scanner` 64 KB line limit makes the whole list fail on a
  very long first prompt line (self-reported).
- blz minor: redundant `sessionEntry.hasSession`/`name` (derivable from zero
  mtime / path); test expected times computed with `Format` instead of literals.
- Both: identical behavior, shared ranking without retention change, probe
  lock released, nothing created on disk.

Round 2 conclusion: equal quality; blz faster (62 s vs 79 s), fewer total
input tokens (253k vs 505k) but 52k uncached vs ~0, similar output.

## Round 3 — blz with 48k context (contract-2)

Session e938fc: 15 requests, 260,808 input (55,268 uncached, 205,540 cached), 11,225 output (3,611 reasoning); 47 s executor, 51 s T0→T1; Verify pass, 9/9 tests. Compaction not triggered: largest prompt ~27k < 48k threshold.

## Round 4 — blz with 20k context (contract-2)

Session ea10de: 16 requests, 182,595 input (33,655 uncached, 148,940 cached), 11,055 output (3,181 reasoning); 48 s executor, 56 s T0→T1; Verify pass, 9/9 tests, 0 findings (minor: redundant hasSession, as in round 2 blz). One compaction mid-edit (after the retention.go edit, summary.md 6 KB); work resumed correctly, cost one extra re-read of main.go.

## Round 5 — contract-3 (read-only exec workers, 30 files), BASE3 8cc9f2e, blz 48k

| Metric | coder-haiku-low | blz 48k |
|---|---|---|
| Requests | 20 | 13 |
| Input (uncached) | 40 | 40,252 |
| Cache write | 107,996 | 0 (not reported) |
| Cache read | 1,406,508 | 296,432 |
| Input total | 1,514,544 | 336,684 |
| Output (reasoning) | 26,541 (n/a) | 8,914 (2,551) |
| Tool calls | 63 | 12 (batched shell/python edits) |
| Executor duration | 132 s | 49 s |
| Q1 Verify | 4/4 Y | 4/4 Y |
| Q2 Compliance | 2 test doubles outside Files (allowed, reported) | same |
| Q3 Findings (B/M/m) | 0/0/1 (no doc on ReadOnly methods) | 0/0/1 (script-generated boilerplate docs, "the s *ShellTool tool") |
| Q4 Tests (/18) | 18/18 | 18/18 (workerToolNames test uses real tools) |
| Diff | 30 files, +225 −10 | 30 files, +280 −11 |
| Q6 Rounds | 1 | 1 |
| Commit | e9abfd4 | see bench3/blz48k |

No compaction in the blz run (13 requests, batched edits kept the context small).
Conclusion: equal correctness; blz 2.7x faster, ~4.5x fewer input tokens, ~3x fewer output tokens; uncached input 40k vs ~0.

## Round 6 — contract-3, blz 48k with per-file edit hint

Prompt addition: "Edit files with the replace_block and write_file tools, one file at a time; do not edit files through shell scripts (python, sed, heredocs)."

Session 0ea4aa: 58 requests, 1,514,181 input (150,489 uncached, 1,363,692 cached), 18,304 output (2,906 reasoning); 66 tool calls (34 replace_block, 12 read_file, 15 shell); 1 compaction; 122 s executor. Verify 4/4, tests 18/18, 0/0/1 (unneeded ReadOnly override on countingWorker, which embeds tools.Tool). 31 files, +278 −11.

Versus round 5 blz (batched python edits): 4.5x input, 3.7x uncached input, 2x output, 2.5x time; same correctness. Versus coder Haiku low: same total input and time, but 150k uncached vs ~0.
