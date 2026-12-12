# Privacy and sharing

CSA is built so sharing stays a choice you make. Secret redaction runs on the laptop before a session is sent, nothing leaves until you consent, and the corpus lives on the server you run.

## The data stays on your server

You host CSA. Facts, settings, and any transcript a workspace chooses to keep are SQLite files on that machine: `data/analyzer.db` for the default workspace, and `data/orgs/<org>/analyzer.db` for each additional workspace. They stay on the machine you administer.

The supported install is a single node. Each database file has one writer. It is not a replicated database. Backups are snapshots on the same disk unless you copy them off the machine. Anyone with a shell on the server, or with access to the Docker socket, can read those files.

Workspace admins set transcript retention, the model provider, members, and tokens. Publish those choices before you ask people to authorize. Teammates read the team's facts. A retained transcript is readable by its owner and by a workspace admin of that workspace. Retention is off unless an admin turns it on, and then the text kept is the redacted transcript, not the original.

## Nothing is sent until you consent

The plugin installs disabled. It sends nothing until you enable it, run `/csa:connect`, and authorize in the browser.

In **automatic mode**, after that consent:

1. A locally redacted prompt goes to your CSA server for recall. That lookup stays on the server. It does not call the model.
2. A locally redacted completed session goes to the server for extraction.

In **manual mode**, prompts and sessions stay on the machine until you explicitly send a session with `/csa:send-session`.

Sessions that started before you consented stay local. The plugin does not backfill older history unless you ask it to, and it sends no product telemetry. A connected user's identity comes from the server token, not from an email the client supplies.

## Redaction runs locally first

Every transcript is redacted on the laptop before it is sent, and again on the server before it is stored. The default mode, `secrets`, strips common key and token formats and leaves emails, names, and prose in place. The `privacy` mode also strips emails, connection strings, bearer tokens, and internal hostnames. Two local files add terms of your own, one per line: `~/.csa/redact.deny` strips a term, and `~/.csa/redact.allow` keeps an exact match. A workspace admin can set a floor (`min_redaction`, plus workspace deny and allow lists) that no laptop can go below.

This is regular-expression matching, not a judgment about what is sensitive. It misses coworker names, project codenames, and secrets written as ordinary sentences. A redacted transcript is not safe to share on its own. Project scope and `/csa:preview` are the controls to rely on. The patterns and their limits are in [redaction](https://github.com/nabooai/coding-session-analyzer/blob/master/docs/redaction.md).

## What you can inspect and undo

- Inspect the exact payload, without sending it, with `/csa:preview`.
- Restrict projects with `/csa:scope only ...` or `/csa:scope ignore ...`.
- Review the local send ledger with `/csa:sent`.
- Delete a session and the knowledge derived from it with `/csa:forget`, while connected.
- Revoke the per-user credential with `/csa:disconnect`.

## What the model provider receives

Model calls leave the server only through the endpoint configured for the workspace, using that endpoint's key. Three kinds of text can be sent there: the redacted transcript, at extraction; the extracted facts, at judging; and the question plus the facts that matched it, in ask, route, and search. A prompt-hook recall is not one of those calls. Any other outbound call is one an admin configured, such as the identity provider, a trace collector, a workspace-request webhook, or a GitHub member lookup, or it is a DNS lookup for one of those hosts. The measured list is in [egress](https://github.com/nabooai/coding-session-analyzer/blob/master/docs/public-release/egress.md).
