<p align="center">
  <img src="server/ui/public/favicon.svg" alt="CSA" width="56">
</p>

<h1 align="center">CSA · Coding Session Analyzer</h1>

<p align="center"><b>Team memory for Claude Code.</b><br>
Your team's finished coding sessions become searchable, evidence-backed facts, recalled into the next session.</p>

<p align="center">
  <a href="https://github.com/nabooai/coding-session-analyzer/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/nabooai/coding-session-analyzer/actions/workflows/ci.yml/badge.svg"></a>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-blue.svg"></a>
  <a href="https://github.com/nabooai/coding-session-analyzer/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/nabooai/coding-session-analyzer"></a>
  <a href="https://nabooai.github.io/coding-session-analyzer/"><img alt="Docs" src="https://img.shields.io/badge/docs-read-informational"></a>
  <a href="#self-hosted-and-private"><img alt="Self-hosted" src="https://img.shields.io/badge/self--hosted-yes-success"></a>
</p>

<p align="center">
  <a href="#quickstart">Quickstart</a> ·
  <a href="https://nabooai.github.io/coding-session-analyzer/">Docs</a> ·
  <a href="docs/architecture.md">Architecture</a> ·
  <a href="https://github.com/nabooai/coding-session-analyzer/blob/master/SECURITY.md">Security</a> ·
  <a href="https://github.com/nabooai/coding-session-analyzer/issues">Issues</a>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/how-it-works-dark.gif">
    <img src="docs/assets/readme/how-it-works-light.gif" width="1080" alt="CSA wordmark and harness marks. Pi and Claude Code are in color. Codex, Cursor, and GitHub Copilot are marked next. A Claude Code session and a Pi session drop into a knowledge graph, and a key becomes [REDACTED:openai_key]. A decision and a gotcha pop out as colored nodes, with a ticket, a service, and a file. An ask, why retry 429s, lights the FTS5 hit and the one-hop fixes relation back to Mara Okafor's session. Illustrative.">
  </picture>
</p>

<p align="center"><sub>Illustrative. Sessions from the harnesses CSA reads settle into a graph. A later ask lights the keyword hit and the relation.</sub></p>

## Why

The best engineering decisions on your team are made inside AI coding sessions, and they vanish when the
session ends. Next week someone asks "why did we pick this?", a teammate's agent re-debugs a gotcha that was
already solved, and the answer is buried in a transcript nobody will open. CSA keeps what each session
learned, shows the quote that proves it, and puts it in front of the next person.

## What you get

- **Searchable team knowledge.** An LLM reads each finished session and keeps typed facts (decision, gotcha,
  constraint, todo, preference), each with the quote that proves it, who shipped it, the project and the date.
  Search matches exact identifiers, paths and errors (SQLite FTS5 / BM25).
- **Recall in the next session.** A prompt hook adds matching facts to a teammate's Claude Code prompt, with no
  model call. The hook is deliberately strict, so a miss is normal; the MCP tools `ask`, `fact` and `flag`
  search more widely on request.
- **You choose what is shared.** Nothing ships until you consent. Pick projects with `/csa:scope`, preview the
  exact payload with `/csa:preview`, delete a session and everything mined from it with `/csa:forget`. Only
  sessions started after consent ship; history is never uploaded unless you send it.

## Quickstart

Needs Docker (Engine 24+, Compose v2.20+), macOS or Linux, Claude Code, Python 3.9+, and an Anthropic or OpenAI
API key when you want extraction to run.

**1. Start the server.** The guided installer asks for a workspace name, admin email, URL and model, then starts
CSA and prints a sign-in link. It is safe to rerun.

```sh
curl -fsSL https://raw.githubusercontent.com/nabooai/coding-session-analyzer/master/install.sh | sh
```

**2. Connect Claude Code.** Run the three commands the installer prints (the plugin installs disabled, so you can
read it first), then in Claude Code run `/csa:connect http://localhost:8766` and click **Authorize**.

```sh
claude plugin marketplace add nabooai/coding-session-analyzer#plugin-v0.2.0 --sparse .claude-plugin csa-plugin
claude plugin install csa@csa
claude plugin enable csa@csa
```

**3. See it work.** Finish a session that contains a concrete decision, open `http://localhost:8766` and search for
an exact word from it.

Rather have Claude do it? Paste this into Claude Code:

```text
Install CSA by following https://github.com/nabooai/coding-session-analyzer/blob/master/INSTALL.md.
Use the "server + Claude Code plugin" path. Explain each command before running it. Ask before using my
model credentials, uploading existing sessions, changing project-sharing scope, or enabling automatic sharing.
```

No registry access, or you want Bedrock/Vertex? See [the quickstart](docs/quickstart.md) to build the image from
source, [Kubernetes](docs/public-release/install-kubernetes.md), or [the offline bundle](docs/public-release/bundle.md).

### Claude Desktop and claude.ai

Pick the route that matches how you work. Both send to your own CSA server.

| You work in | Route | Steps |
|---|---|---|
| Claude Code, Desktop's Code tab, Cowork | the binary | `curl -sSL <your-csa>/install \| sh`, then `csa-client cowork pick` to choose which Claude accounts' Cowork sessions to send |
| Claude chat (Desktop or claude.ai, paid plans) | the chat plugin | the five steps below |

1. On your CSA site, open **Connect a machine** and click **Download Chat plugin**. Everyone gets the same zip:
   it carries your server's address and no secret.
2. In Claude, open **Plugins**, then **Add**, then **Upload plugin**, and pick the zip.
3. Open **Settings**, **Connectors**, **CSA**. Click **Connect**, sign in to CSA, and click **Allow**.
4. In **Settings**, **Capabilities**, add your CSA server's domain to the allowed domains.
5. Start a new chat. Type `/csa:send-session` to send it, and allow `upload_ticket` if Claude asks.

<p align="center">
  <img src="docs/assets/readme/chat-send-session.png" alt="A Claude chat: /send-session runs the CSA plugin and prints the session id with ok=true" width="760">
</p>

Nothing leaves a chat until you type the command, and secrets are stripped first.

To search your team's memory from any Claude (claude.ai, Desktop or Claude Code), add CSA as a connector
with just its address, `<your-csa>/mcp`. Claude opens a CSA sign-in page; you sign in and click **Allow**.
No token to copy. The connection can search, flag facts and send chats as you, never act as an admin. In Claude
Code: `claude mcp add --transport http csa <your-csa>/mcp`, then `/mcp` to sign in.

## How it works

```text
 Claude Code ──hooks──▶ client / plugin ──────────▶ your CSA server (one container, three processes)
 (SessionEnd,           consent · project scope      api   auth · ingest · recall · web UI
  UserPromptSubmit)     secret redaction             etl   LLM extracts facts + quotes → SQLite (FTS5)
        ▲                                            mcp   ask · fact · flag
        └──── matching facts added to your next prompt ◀──┘
```

The laptop holds no model, key or database. Details: [architecture](docs/architecture.md).

<p align="center">
  <img src="docs/assets/readme/discover.png" alt="CSA search: a query for &quot;rate limit&quot; returns decisions from teammates' sessions, each with its quote, author and project (synthetic data)" width="760">
</p>

## Self-hosted and private

- You run the server. Laptops talk only to it; it talks only to the model provider you configure
  (Anthropic, OpenAI, Azure OpenAI, an OpenAI-compatible endpoint, or Bedrock/Vertex on a self-built image) and
  your identity provider. Every outbound connection is listed in [egress](docs/public-release/egress.md).
- Transcripts are redacted on the laptop and again on the server. The default mode strips keys and tokens only.
  Redaction is pattern matching, not a guarantee: read [redaction](docs/redaction.md) before rolling out to a team.
- The plugin sends no telemetry. Members read the team's facts; transcripts are kept only if the workspace turns
  retention on, and then only the owner and an admin can read them
  ([data at rest](docs/public-release/data-at-rest.md)).

## Status

Early and moving. Claude Code is the supported source today, including Claude Desktop's Code tab, Cowork and Claude
chat on paid plans; Codex, Cursor and GitHub Copilot are not supported
yet. It is built for one team on one server: a single container with SQLite on one volume, no managed cloud.
Sign-in works through OpenID Connect (Okta, Entra, Keycloak, Google Workspace) or invite links. Next up is
better handling of facts that later turn out to be superseded
([design notes](research/fact-core-v2.md)). Running a trial? Start with the [pilot guide](docs/pilot.md).

## Docs

[Quickstart](docs/quickstart.md) · [Install the server](docs/public-release/install-server.md) ·
[Single sign-on](docs/sso.md) · [Administer workspaces](docs/public-release/org-admin.md) ·
[Ask API](docs/ask-api.md) · [Contributing](CONTRIBUTING.md) · [Security policy](https://github.com/nabooai/coding-session-analyzer/blob/master/SECURITY.md)

## License

[Apache-2.0](LICENSE).
