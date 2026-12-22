# worker_done

Finish the task; call it alone, after all other results.

## status (string, required)
done: every step finished, or the parent asked for the report now. followup: unfinished, blocked, or questions.

## outcome (string, optional)
done: required, result in one line.

## answer (string, required)
done: the report. followup: what is done (with verification), what remains, blockers, numbered questions (exact ambiguity, what you checked, options).
