# worker

Launch or resume a worker.

## purpose (string, required)

## task (string, required)

## session_id (string, optional)
Resume this session.

## timeout (integer, optional)
Minutes, 5-120, default 20.

## background (boolean, optional)
Run as background job.

## skills (array, optional)
Names from [SKILLS] the worker needs; resume: adds.

## name (string, required)
Name from [WORKERS] that fits the task; none fits: `Generalist`. Resume: same name.
