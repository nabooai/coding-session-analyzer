---
description: Send one session to the CSA server through the same redaction. The human running this is the decision to send.
disable-model-invocation: true
allowed-tools: Bash(python3 -I -S -B ${CLAUDE_PLUGIN_ROOT}/scripts/csa.py send-session:*)
---

The user ran `/csa:send-session` with: $ARGUMENTS

If they asked which sessions there are, or wrote `list`, run `python3 -I -S -B ${CLAUDE_PLUGIN_ROOT}/scripts/csa.py send-session --list`, show it, and stop.

Otherwise run this one command. If they named a session id use it; otherwise use `${CLAUDE_SESSION_ID}`.

```
python3 -I -S -B ${CLAUDE_PLUGIN_ROOT}/scripts/csa.py send-session --session <id>
```

If its output starts with `NEEDS_TICKET`, this is a Claude chat signed in through the CSA connector:

1. Call the CSA connector's `upload_ticket` tool with that session id.
2. If there is no such tool, or it says the connector is not connected, tell the user: "CSA is not connected yet. Open Settings, Connectors, CSA, click Connect, sign in and Allow, then run /csa:send-session again." Stop.
3. Run the same command again, adding `--ticket <ticket> --redaction <redaction_min>` from the tool's reply.
4. Only if that output starts with `Sent `, add one line: "Sent as <email>", from the tool's reply.

Show the command's output verbatim, then stop. Never run this unless the user invoked this command in this message.
