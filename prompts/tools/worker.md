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

## name (string, optional)
Optional named worker definition from workers/<name>.md: its skills union with skills, its model/effort/max_turns override the defaults, its body replaces the worker rules, and its required_skills must already be loaded in this session.
