# /so: user request text, visible followup, tool-only gather, acting turn

## Request
User writes `/so xxx yyy`: text after `/so` goes into the last message, clearly marked as user request. No text: as before. Advisor answers followup or final; in both cases one more turn happens where the main LLM does what the advisor said. Prompt must show user and main model both need advice. Advisor followup must be visible to the user. Main at the followup step only runs requested/necessary tools, writes no conclusion; advisor sees all tool calls and results directly.

## Decisions
- Acting turn always runs after the final opinion, even when the opinion confirms everything: <reason> user: "indiferent daca e raspuns final sau followup, se mai face un tur"; rejected: skipping it on pure confirmation.
- Followup branch keeps the internal gather loop (main muted) and ends with advisor final, then the visible acting turn: <reason> the gather reply is raw material for the advisor, not a user answer; rejected: main visibly answering advisor questions with no advisor final.
- User-request text attaches only inside the advisor request projection, never stored in the session and never shown to the main model as history: <reason> storage stays raw; rejected: storing it in the last user message.
- Tool-only gather is guaranteed by projection, not prompt alone: the followup-answer text of the main model never reaches the advisor when tool activity occurred; <reason> models add wrap-up prose despite instructions; rejected: prompt-only.
- No commit/deploy without explicit user request (overrides Workflow commit-per-step in this session; user said "inca nu" earlier, then only "deploy local"): task.md, specs, and code land uncommitted unless user asks.

## Tasks
### [ ] 1. User request text in the advisor request
- Acceptance: `/so <text>` sends the text to the advisor inside a `<user-request>` block in the last real user message of the advisor request; stored session unchanged; `/so` without text behaves as before; no argument is a usage error anymore.
- Specs: console (/so command), runtime/second-opinion (projection), prompts (advisor system user-request rule)

#### [x] 1.1 Runtime: request parameter and projection attach
- Area: `internal/runtime/second_opinion.go` (`RunSecondOpinion`, `askAdvisor`, `advisorRequestMessages`, `lastRealUserIndex`/`realUserMessage`); callers/tests via rg.
- Change: `RunSecondOpinion(ctx, request string)`; empty request = today's behavior. In `advisorRequestMessages(msgs, closing, request)`, when request is non-empty, append `\n\n<user-request>\n<request>\n</user-request>` to the text of the last real user message (opinion-marked and job-notice messages are not real user messages). Stored messages unchanged. Update all callers and existing tests.
- Cases: request "check X" -> advisor request last user message contains the block after its original text, stored message identical to before; empty request -> request identical to today; exchange resumed at final step -> block present in the final call too.
- Fixed: prompt texts are edited separately by the orchestrator; this subtask touches no prompt files.

#### [x] 1.2 Console: `/so <text>` dispatch
- Area: `internal/console/console.go` (`handleCommand` "/so" case, `runSecondOpinion`).
- Change: text after `/so` (trimmed) is the request; no usage error for arguments; empty/whitespace-only = no request. Pass the request through `runSecondOpinion` into `RunSecondOpinion`. Printing of the final opinion unchanged (wrapped at prose width).
- Cases: `/so` -> plain exchange; `/so check the timeouts` -> advisor receives the request; `/so   ` -> plain exchange, no error.

### [ ] 2. Visible followup and tool-only gather
- Acceptance: a fresh followup opinion prints live in the console with its own label, wrapped at prose width, and never re-prints on resume; the muted gather turn runs tools only in its prompt instruction; the advisor final request contains tool calls/results and no prose conclusion of the main model from that turn; status-bar phases advance during the gather turn.
- Specs: console (/so: followup shown), runtime/second-opinion (steps, projection), prompts (marker-first, final closing)

#### [x] 2.1 Runtime: followup emission, derive, projection suppression, phase forwarding
- Area: `internal/runtime/second_opinion.go` (`askAdvisor`, `deriveSecondOpinionStep`, `advisorRequestMessages`, `mutedHandler`, stepMain in `RunSecondOpinion`).
- Change: (a) after storing a followup opinion in `askAdvisor`, emit `a.Handler.OnSystem("advisor followup: " + text)` when Handler is non-nil. (b) In `advisorRequestMessages`, after a followup opinion message (Opinion.Followup && !Final) and until a final opinion or a real user message: track tool activity in this cluster; assistant text is dropped once the cluster has any tool call/result record; assistant text without any tool activity in the cluster stays (bare fact). Tool records always stay. (c) `deriveSecondOpinionStep`: an assistant message after the followup opinion answers it when it has tool calls OR non-empty text without tool calls; abort marker still resets to stepMain. (d) `mutedHandler` gains an optional `StreamPhaseHandler` forward: `OnStreamPhase` forwards when set; stepMain builds it from the previous handler.
- Cases: tool-only gather turn (assistant tool calls + results + empty final text) -> derive = stepFinal, advisor request has records and no main prose; bare-fact text reply -> derive = stepFinal, fact present in advisor request; fresh followup -> exactly one OnSystem emission with the prefix, resumed run emits nothing for the old followup; muted turn phases reach the previous handler; aborted gather -> stepMain again.
- Fixed: `opinion-marker-first.md` (tool-only instruction) and `second-opinion-final.md` (records framing) are edited by the orchestrator, not this subtask.

#### [x] 2.2 Console: render advisor followup notices
- Area: `internal/console/console.go` (`OnSystem`, beside the existing job-notice prefix detection).
- Change: a message with prefix `advisor followup: ` prints as `Advisor followup: <text>`, split on `\n`, each line via `writeProse(line, true)` under the existing output lock (first line carries the label); never the yellow `!` system styling, never raw full-width lines.
- Cases: multi-line followup at a small TerminalWidth -> every printed line <= prose width, label on first line, full text in order.

### [x] 3. Acting turn after the final opinion
- Acceptance: after the final opinion prints, one visible main turn applies it (streamed normally, with its own phases); it runs also when the opinion confirms everything; aborted acting turn leaves the stored opinion intact and the exchange done; ordinary later turns keep `opinion-marker-final.md` unchanged.
- Specs: console (/so flow), runtime/second-opinion (acting step), prompts (new marker-act file, builder selection)

#### [x] 3.1 Prompt builder: acting marker selection
- Area: `internal/prompt/prompt.go` (`projectOpinions`, Builder fields), `embed.go` (check the prompts embed pattern covers a new file).
- Change: add exported Builder field `ActOnOpinion bool` (no locking; Agent serializes use like the rest of session state). In `projectOpinions`, when the field is true, the final opinion at the last-final index gets `opinion-marker-act.md` instead of `opinion-marker-final.md`; all other selection unchanged. The prompt file itself is created by the orchestrator.
- Cases: field false -> markers unchanged everywhere; field true -> only the last final opinion carries the act marker, earlier opinions keep marker-final/first rules.

#### [x] 3.2 Runtime: acting turn entry
- Area: `internal/runtime/second_opinion.go` (new entry beside `RunSecondOpinion`), `internal/runtime/jobs.go` (`runTurnLoop` wake path used by `RunWake`).
- Change: `RunOpinionAct(ctx)`: error when Handler nil, when a turn is running, or when no final opinion exists for the last real user message (derive != stepDone because of a final); sets `Builder.ActOnOpinion` for the exchange of this call only (cleared by defer), holds `turnRunning` like `RunSecondOpinion`, runs one visible turn via `runTurnLoop(ctx, "", true)` with the real handler (no muted swap, no jobs suspended side effect of RunWake).
- Cases: final opinion present -> main reply streamed/stored as a normal assistant message behind the act marker, field cleared after; no final opinion -> relevant error, nothing stored, field untouched; abort -> error returned, stored opinion unchanged, derive stays done.

#### [x] 3.3 Console: print opinion, then act
- Area: `internal/console/console.go` (`handleCommand` "/so" case, `runSecondOpinion`).
- Change: after printing the final opinion, run the acting turn through the same abort/spinner path as a turn (`runAgentRun` with the Agent's `RunOpinionAct`, SIGINT registered like in `runSecondOpinion`). Acting-turn error returns from the command after the opinion already printed.
- Cases: success -> opinion block then streamed main reply; abort during act -> no further print, error surfaces, opinion stays printed/stored.

## Fixed prompt texts (orchestrator edits these files directly, literal)
- `prompts/advisor-system.md`: dual audience (opinion for the user to read; main assistant applies it in the turn right after it is shown, so corrections are written apply-ready); `<user-request>` rule (verdict answers it directly, including questions beyond reviewing the main answer).
- `prompts/second-opinion-first.md`: followup items phrased so the user, who reads them too, sees each item's purpose; tag-only constraint unchanged.
- `prompts/second-opinion-final.md`: tool records are the evidence gathered at the advisor's request; integrate their results; the main assistant wrote no conclusions to rely on.
- `prompts/opinion-marker-first.md`: run only the tools needed to obtain the asked information (requested or strictly necessary), read-only; no conclusions, explanations, or summaries; no text outside tool calls, end with empty text; bare fact text allowed only when no tool can obtain it.
- `prompts/opinion-marker-act.md` (new): apply the advisor opinion above now in this answer (correct/complete/redo with tools as needed); do not restate or quote it; on full confirmation say briefly that the answer stands.
