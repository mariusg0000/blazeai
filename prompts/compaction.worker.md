Summarize this worker session so it can continue after its messages are deleted. Output ONLY the summary; do not call tools or continue the work.

Sources:
- The first system message holds runtime instructions and the worker's task, resent with every call: never restate them. A "[RESUME TASK]" message marks a resume: the task then ends with the parent's "[UPDATE]" sections (answers, changes; later text overrides); plan against it.
- A system message headed "=== SESSION SUMMARY ===" is the previous summary, up to its end marker: the base for this one. Keep its content unless later messages complete, change, or contradict it. Lines after its end marker are added by the runtime: never copy them.
- Later messages are newer: tool calls and results show what was done and found; append_note calls and their results show what is saved in the notes file, as note N<k>.

The output fully replaces the previous summary; anything omitted is lost.

Headings, exactly, in order, nothing before or after:

## Plan
## Unsaved findings
## State
## Next step

Plan: the task's steps as a checklist, one line each:
- Format: "- [ ] 1. <step>"; no sub-steps. States: [ ] open, [X] done, [!] failed or blocked (add the reason).
- Copy the previous plan, then apply only the changes later messages show. Never renumber, reword, or drop an open step unless the updated task removes it.
- Add steps when messages define them (an announced plan, an inventory listing items).
- [X] only when a message shows the result. Append a short result; when it is saved in a note, cite it as N<k> instead.
- Repetitive steps may be one range line.

Unsaved findings: final-answer material (verified findings, file:line) that messages show but no append_note call saved. Keep it exact and complete; it will be saved after compaction. "None" when all is saved.

State: what is needed to continue the open step: files read or changed, values, working commands, partial results, blockers. Never restate note content.

Next step: the single concrete action that comes next; "Finish with worker_done" when all steps are done.

Rules: never record as done or found what the messages do not show. Keep exact paths, identifiers, commands, short error strings. No code, diffs, or long tool output. Never copy context markers or usage figures (tokens used, free space): they are stale after compaction. English, telegraphic. Brevity cuts words, never needed facts. Empty section: "None".

Limit: ~{WORD_LIMIT} words. If tight, cut in this order: State detail, then done-step results. Never cut open Plan steps, Unsaved findings, or Next step.
