# Provider timeouts

WHAT: A per-model wait budget for provider calls, declared in the user adapter catalog, so slow self-hosted models are not cut off while remote providers keep short failure detection.
HOW: An optional user-adapter field replaces the response-header wait and the stream idle limit for clients of that model; connect (10 s) and TLS (10 s) timeouts and all other defaults are unchanged.

## Scope
User adapter field, its validation, its effect on provider clients, the console status countdown, the first-run minimal adapter, and its skill documentation. Not covered: remote catalog schema (the field is rejected there), worker child timeouts, a runtime toggle.

## Requirements

### [X] User adapter field `idle_timeout_seconds`
A `config/model_adapters.json` entry may declare a positive integer. Omitted keeps the global values (60 s header wait, 180 s stream idle). Negative is a validation error naming the pattern; `0` decodes as omitted. The remote catalog parser rejects the field.
Rationale: a large uncached prompt on a local llama.cpp model can take about 8 minutes of prompt processing with no stream events, beyond the 60 s header wait and 180 s idle limit. Slowness is a property of the model and host, so the budget belongs to the adapter; a global toggle would also lengthen the wait for stuck remote providers.
Sources: `internal/config/config.go`, `internal/config/model_catalog.go`

### [X] Effective provider timeouts
When the resolved definition declares the field, its client uses it for the response-header wait and the stream idle limit in every protocol. Timeout errors name the effective value.
Sources: `internal/provider/provider.go`

### [X] Console countdown
The status-bar countdown for Wait, Think, and Working shows the active model's effective timeout (default 60 s Wait, 180 s Think/Working).
Sources: `internal/console/console.go`

### [X] First-run and skill
The minimal `<name>/*` adapter for a provider absent from the catalog declares `idle_timeout_seconds: 600` (self-hosted models process long prompts normally). The `blazeai-help-config` skill documents the field and when to raise it.
Sources: `firstrun.go`, `skills/blazeai-help-config.md`
