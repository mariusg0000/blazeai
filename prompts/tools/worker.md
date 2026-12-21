# worker

Launch a worker sub-agent.

## purpose (string, required)
Why this call is needed.

## task (string, required)
Worker task.

## session_id (string, optional)
Worker session id: resume it; omit for a new worker.

## timeout (integer, optional)
5-120 min, default 20.

## background (boolean, optional)
true: run as background job.

## skills (array, optional)
Skill names from [SKILLS] the worker needs; only those. Resume: adds new ones.

## name (string, required)
Pass a worker name from [WORKERS]. Single clear role word, capital first letter; no length validation.
`Generalist`: builtin worker, no definition file, standard worker prompt, empty rules, inherits model/effort; call `skills` still load.
Other name: definition file {APP_HOME}/workers/<name>.md.
Definition skills union with call skills; definition body replaces worker rules.
required_skills gate: launch fails before launch when a required skill is not loaded in delegating session.
model/effort/max_turns/max_context_tokens: definition values when set, inherit snapshot/config defaults when unset.
