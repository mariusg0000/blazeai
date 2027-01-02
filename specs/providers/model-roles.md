# Default model

WHAT: Which configured model each internal LLM call uses.
HOW: Single required `default_model` serves the main agent and compaction (same client and model); optional `worker_model`/`worker_reasoning` configure ALL worker children, unset fields inherit the parent's manual model and reasoning level at launch; `blazeai exec` uses the worker config as base (profile `model`/`reasoning` override). Named worker definitions can override model and effort.

## Scope
Default model configuration and the client each LLM call uses. Reasoning levels: [reasoning levels](reasoning-levels.md).

## Requirements

### [X] Single default model; compaction uses the main client
`default_model` is required. The runtime builds one main provider client; compaction always uses it with the same model and reasoning level, including after model switches. Optional `worker_model` and `worker_reasoning` in config apply to ALL worker children (interactive `worker` tool and `blazeai exec`); each unset field inherits the parent's manual model or reasoning level at launch. `worker_reasoning` without `worker_model` is allowed and normalized at spawn against the inherited model; with `worker_model` it must be one of that model's declared reasoning levels. `blazeai exec` base is the worker config (`worker_model` else `default_model`; `worker_reasoning` else empty); a named worker definition can override the base pair. See [worker inheritance](../runtime/worker.md#x-inherit-the-manual-selection). Config rejects unknown fields.
Rationale: one model and one reasoning level for the agent and its compaction is simpler than a separate summarization model; a single configured worker model covers every child without per-task routing, and exec follows the same worker config unless a profile overrides it.
Sources: `internal/config/config.go`, `internal/runtime/runtime.go`, `internal/compaction/compaction.go`, `internal/runtime/agent_orchestration.go`, `internal/runtime/model_change.go`, `internal/headless/profile.go`

### [X] Advisor calls use their own client
The optional `advisor_model`/`advisor_reasoning` pair (validation: [config](../platform/config.md)) binds a separate provider client used only for advisor calls; main turns, compaction, and workers keep their existing models. Advisor usage is recorded under the advisor model. No other call inherits the advisor model, and no call falls back to it.
Sources: `internal/runtime/second_opinion.go` (`askAdvisor`), `internal/config/config.go`
