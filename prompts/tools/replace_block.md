# replace_block

Replace exact text blocks in one file. All blocks are checked against the current content; if any is missing, ambiguous, or overlapping, nothing is written.

## purpose (string, required)
purpose = why this call is needed.

## file_path (string, required)
Target file.

## blocks (array, required)
All edits for this file, in one call.

## blocks[].old_block (string, required)
Exact current text, matching once (whitespace, indentation, newlines included).

## blocks[].new_block (string, required)
Replacement; empty deletes.
