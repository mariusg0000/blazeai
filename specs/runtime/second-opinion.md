# Second opinion

WHAT: The console `/so` command asks a configured advisor model to review the last exchange; its opinion is stored in the session and binds the main assistant.
HOW: The exchange steps are derived from the stored messages and their opinion marks, so a stopped or failed `/so` resumes at the due step. The advisor gets a projected history with no tools; the main assistant sees each opinion behind a marker applied at prompt-build time.

## Scope
Console `/so` only. Telegram, worker children, `blazeai exec`, and daemons have no advisor. Advisor configuration: [model roles](../providers/model-roles.md); storage of the mark: [storage](../sessions/storage.md); prompt templates: [prompts](../prompts/prompts.md); console dispatch: [console](../console/console.md); compaction: [compaction](../sessions/compaction.md).

## Requirements

### [ ] Admission and exchange steps
Description: `/so` is admitted only when a real user message exists, a visible assistant answer follows it, no opinion has been stored since that answer, and no turn is running. Job notices and stored opinions are not real user messages. The due step is derived from the stored marks: advisor first when no opinion exists; the main followup step when a followup opinion exists without a following main reply; advisor final when that reply exists. A failed or stopped step stores nothing partial, and the next `/so` resumes the due step. The final opinion is shown with the label `Second opinion`; the followup part and the main followup reply are never shown.
Acceptance: each refusal stores nothing and errors relevantly; direct-to-final stores one final opinion; the followup branch stores a followup opinion, an unseen main reply, then a final opinion; abort mid-exchange followed by `/so` completes only the remaining steps.

### [ ] Advisor request projection
Description: Each advisor call uses a separate provider client bound to the configured advisor model and its reasoning level, with no tools and no visible stream. The request is the stored history projected for the advisor: tool calls and results become `[Tool call]`/`[Tool result]` text records under `[Tool activity record, not written by the user]`; reasoning and native replay blocks are dropped; images are included only when the advisor adapter is vision-capable. The system part is the advisor system prompt (see [prompts](../prompts/prompts.md)) closed by `second-opinion-first.md` or `second-opinion-final.md`. Compaction runs before the advisor call when due, and usage is recorded under the advisor model.
Acceptance: the advisor request carries no tool definitions and no reasoning blocks; tool activity appears only as text records; an advisor reply using `<followup>` only becomes a followup opinion, any other reply becomes the final opinion.

### [ ] Stored opinion and main-model markers
Description: An opinion is stored as a user message carrying an `opinion` mark `{model, final, followup}`; its text stays raw. At prompt-build time the main model receives a followup opinion behind `opinion-marker-first.md` (gather read-only, report to the advisor) and a final opinion behind `opinion-marker-final.md` (binding source of truth, only the user overrides). The main followup step reuses the normal turn loop with a muted handler; read-only behavior rests on the marker instruction only, with no code restriction on tools.
Acceptance: the next main turn reads the stored opinion behind the correct marker; messages before the opinion carry no marker; the followup reply is stored in the session without reaching the user.

## Constraints
- Without a configured `advisor_model`, `/so` stops with a relevant error and stores nothing. The advisor is never silently replaced by the main or worker model.
- The advisor never receives the main tool policies or tool definitions; it can act only by writing text, or a `<followup>` request to the main assistant.
