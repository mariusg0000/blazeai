# Second opinion

WHAT: The console `/so` command asks a configured advisor model to review the last exchange; its opinion is stored in the session and binds the main assistant.
HOW: The exchange steps are derived from the stored messages and their opinion marks, so a stopped or failed `/so` resumes at the due step. The advisor gets a projected history with no tools; the main assistant sees each opinion behind a marker applied at prompt-build time.

## Scope
Console `/so` only. Telegram, worker children, `blazeai exec`, and daemons have no advisor. Advisor configuration: [model roles](../providers/model-roles.md); storage of the mark: [storage](../sessions/storage.md); prompt templates: [prompts](../prompts/prompts.md); console dispatch: [console](../console/console.md); compaction: [compaction](../sessions/compaction.md).

## Requirements

### [X] Admission and exchange steps
`/so` is admitted only when a real user message exists, a visible assistant answer follows it, no final opinion has been given for it, and no turn is running. Job notices and stored opinions are not real user messages. The due step is derived from the stored marks after the last real user message: advisor first when no opinion exists; the main followup step when a followup opinion exists without a following main reply (an abort marker after that reply makes it unanswered again); advisor final when that reply exists. A failed or stopped step stores nothing partial, and the next `/so` resumes at the due step. The final opinion is shown with the label `Second opinion`; the followup part and the main followup reply are never shown.
Rationale: deriving the step from stored marks instead of in-memory exchange state makes resume after abort or failure a property of the stored session, with no separate exchange record to keep in sync.
Sources: `internal/runtime/second_opinion.go` (`RunSecondOpinion`, `deriveSecondOpinionStep`, `realUserMessage`), `internal/console/console.go` (`runSecondOpinion`)

### [X] Advisor request projection
Each advisor call uses a separate provider client bound to the configured advisor model and its reasoning level, with no tools and a discarded stream. Compaction runs before the call when due, under the same trigger as a main turn, and usage is recorded under the advisor model. The request is the stored history projected for the advisor: tool calls and results become `[Tool call]`/`[Tool result]` text records in user messages under one `[Tool activity record, not written by the user]` header per merged message; consecutive same-role messages merge; reasoning and native replay blocks are dropped. BlazeAI adapters declare no vision capability, so image parts are stripped and text parts stay. The system part is the advisor system prompt (see [prompts](../prompts/prompts.md)) and the request is closed by `second-opinion-first.md` or `second-opinion-final.md`. An advisor reply with a non-empty `<followup>` tag becomes a followup opinion holding only the tag contents; any other reply becomes the final opinion with tags stripped. An empty reply is an error and stores nothing.
Sources: `internal/runtime/second_opinion.go` (`askAdvisor`, `advisorRequestMessages`, `convertFollowup`, `messageText`), `prompts/advisor-system.md`, `prompts/second-opinion-first.md`, `prompts/second-opinion-final.md`

### [X] Stored opinion and main-model markers
An opinion is stored as a raw user message carrying an `opinion` mark `{model, final, followup}`. At prompt-build time the main model receives a followup opinion behind `opinion-marker-first.md` while no final opinion follows it, and every other opinion behind `opinion-marker-final.md`; messages before the opinion carry no marker and the stored text stays raw. The main followup step reuses the normal turn loop with a muted handler, so its reply is stored but never shown; its read-only behavior rests on the marker instruction only, with no code restriction on tools.
Rationale: the marker follows the mark state at build time, so a completed exchange reads to the main model as one binding verdict instead of a stale information request.
Sources: `internal/session/session.go` (`OpinionMark`), `internal/prompt/prompt.go` (`projectOpinions`), `internal/runtime/second_opinion.go` (`mutedHandler`), `prompts/opinion-marker-first.md`, `prompts/opinion-marker-final.md`

## Constraints
- Without a configured `advisor_model`, `/so` stops with a relevant error and stores nothing. The advisor is never silently replaced by the main or worker model.
- The advisor never receives the main tool policies or tool definitions; it can act only by writing text, or a `<followup>` request to the main assistant.
