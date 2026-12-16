# worker_done

Finish the task; call it alone, after all other results. done: answer is saved as a report named from outcome; followup: answer goes to the parent, who resumes you.

## status (string, required)
done: every task step finished, or the parent asked for the report now. followup: task unfinished (turn budget, blocker) or questions; no report.

## outcome (string, optional)
done: result in one line.

## answer (string, required)
done: the report. followup: what is done (with verification), what remains, blockers, numbered questions.
