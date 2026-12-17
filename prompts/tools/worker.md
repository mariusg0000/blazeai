# worker

Run one worker child agent, to keep noisy or lengthy tool work (exploratory reads, repetitive commands, bulky outputs) out of the main context. The result starts with the worker session id, then the status. done: a one-line outcome and the report path (a memory file). followup: inline; the worker is unfinished or has questions. Resume the same session_id with answers and an instruction: continue, or report now.

## purpose (string, required)
purpose = why this call is needed.

## task (string, required)
The child sees only this text: no conversation, skills, project instructions (AGENTS.md/CLAUDE.md), or sudo. State exactly what to do (files with exact paths, changes, how to verify), the limits (files it may or may not change, forbidden actions, when to stop and report), and what to return.

## session_id (string, optional)
Session id from a previous result: resumes that worker with its history. The task is then added to the original one: send only answers, changes, and continue or report now; later text overrides. Omit to start a new worker.

## timeout (integer, optional)
Default 20 minutes; set it between 5 and 120 minutes.

## background (boolean, optional)
true: run as background job #n; returns at once, the result arrives later as a message.
