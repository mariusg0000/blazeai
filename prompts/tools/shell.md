# shell

Run a command in the host shell; returns exit_code, stdout, stderr.

## purpose (string, required)
purpose = why this call is needed.

## command (string, required)
Shell command.

## timeout (integer, optional)
Default 60 seconds; set it between 30 and 600 seconds.

## background (boolean, optional)
true: run as background job #n; returns at once, the result arrives later as a message.
