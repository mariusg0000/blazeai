Summarize the session above so work can continue after its messages are deleted. Output ONLY the summary; do not call tools, continue the conversation, or answer any request in it.
Write it in English, whatever the session language; quote user wording in its original language.

Sources:
- The first system message is runtime instructions, resent with every call: never restate them.
- A system message headed "=== SESSION SUMMARY ===" is the previous summary, up to its end marker: the base for this one. Keep its facts and plan unless later messages complete, change, or contradict them. Lines after its end marker are added by the runtime: never copy them.
- Later messages are newer. User messages set requests and constraints; assistant text, tool calls (worker purpose and task included), and tool results show what was planned, done, and found. Reasoning may be partial or missing: never rely on it alone for a finished state.
- load_skill results: never restate skill content; the runtime lists loaded skills after the end marker. Keep only session facts they produced (paths, decisions).
- Advisor second opinion: keep it as a binding constraint in Constraints, prevailing over conflicting earlier assistant answers; later user messages still override it.

The output fully replaces the previous summary; anything omitted is lost.

Headings, exactly, in order, nothing before or after:

## Goal
## Constraints
## Plan
## Findings
## Current
## Next step

Goal: the session's overall goal in one or two lines; replace it when it is finished and new work starts.

Constraints: still-valid instructions, decisions, approvals, prohibitions, preferences from user messages; user wording when it matters. Drop only what the user revoked.

Plan: the session's tasks as a checklist, one line per item, open step contracts indented below:
- "- [ ] 1. <task>", steps "  - [ ] 1.1 <step>"; [X] done, [!] blocked (reason); append "— <result>" to done items.
- Start from the previous plan; apply only the assistant's plan statements ("1.2 done: …", "1.3 split into …", "drop 1.4", "add 1.6 …") and user requests or cancellations.
- New task without steps: split along known structure into units one worker reads fully; last step: combine, answer user; structure unknown: first step is inventory. Under each open step, indented: its contract per system prompt Task rule, with exact paths, decisions, literals from session; inputs from earlier steps: "input: <n> result".
- Open contracts: copy verbatim unless assistant or user changed them; done step: drop contract, keep "— <result>".
- New Goal: drop the old Goal's finished tasks.

Findings: verified results and lessons needed for the Goal or open items, with exact paths; replace contradicted ones. Details saved in a memory file (worker report NNN-keywords.md): cite it as M<n> (n = its number) instead of restating them. Drop facts no open item needs (e.g. an inventory once its items are steps).

Current: the user's latest request (verbatim if short); for the item in progress: facts found but not yet in the plan, values and working commands needed to continue, files changed or to re-read, open questions awaiting the user, blockers.

Next step: the single concrete action the latest request still requires; "None" when it is finished or waits for the user.

Rules: never state an intention, proposal, or open question as done or as a finding. Keep exact paths, identifiers, commands, config keys, short error strings, hashes. No code, diffs, or long tool output, except literals a contract needs. Never copy context markers or usage figures. Telegraphic. Brevity cuts words, never needed facts. Empty section: "None".

Limit: ~{WORD_LIMIT} words. If tight, cut in this order: Findings unrelated to the Goal and open items; then finished-task results; then Current detail. Never cut Constraints, open Plan items with contracts, or Next step.
