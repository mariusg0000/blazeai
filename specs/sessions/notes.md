# Worker session notes

WHAT: An append-only `notes.md` per worker session keeps final-answer findings across compactions, written through the `append_note` tool.
HOW: The runtime owns the path (`<session folder>/notes.md`); the model supplies only a title and text. Compaction and resume append an index of the notes to the synthetic summary block, so the model can read only the notes it needs by line range.

## Scope
Worker children only; the main agent has no notes (they would grow over a long session and be re-read after each compaction). No size limit on the file: the context-bounded output rule already covers large reads.

## Requirements

### [X] `append_note` tool
Worker-child only. Required `text` and a one-line `title` (no `purpose`; the activity line is `Note: <title>`). It appends `## N<k> <title>`, the trimmed text, and a blank line to `<session folder>/notes.md` (created if missing, never overwritten; k = existing headers + 1) and returns `ok N<k> lines <a>–<b> (<N> KB total)` (no path; the compaction index carries it). Empty or multi-line titles and text containing a header line are rejected before the file is touched. The header pattern `tools.NoteHeaderPattern` is shared with compaction.
Rationale: the runtime knows the session folder, so the model cannot misplace or overwrite notes, and there is no shell quoting. The append-only file keeps a note's line range stable.
Sources: `internal/tools/append_note_tool.go`

### [X] Notes index in the summary block
When `notes.md` is a regular file, the synthetic block (compaction and resume) ends, after the memory files line, with `Notes file <path>: N1 L<a>–<b> <title>; …` (a = header line, b = last non-empty line of the note). A notes file without headers is an error. The index is never in `summary.md`.
Rationale: the summarizer may drop or garble references; a runtime-built index cannot, and re-reading every note after each compaction would spend the context.
Sources: `internal/compaction/compaction.go`

### [X] Worker results and prompt rules
A failed worker's error adds `Saved notes: <path>` before the resume hint (`formatChildError`); a successful result adds `notes: <path>` after `report:` (done) or after the status line (followup, completed with warning). The worker prompt tells the child to note only final-answer material with a short title, to note before compacting, to read only the needed notes by line range (`read_file` offset/limit) after compaction, and the whole file for the final answer.
Sources: `internal/runtime/agent_orchestration.go`, `prompts/worker.md`
