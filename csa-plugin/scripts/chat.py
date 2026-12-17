"""Claude Chat for the CSA plugin. A chat runs in a cloud box that starts empty every time and writes no
transcript, so the hooks write it turn by turn. The chat plugin carries server.json, this server's address,
and no login: Claude signs the person in through the CSA connector, and /csa:send-session sends with a
single-use ticket from it (csa_commands.py). A box that has a ~/.csa/config.json uses it as on a laptop."""
import json
import os
import re
import time

from csa import HERE, SID, claude_dir, conflict, consent_ok, detach, load_config, read_event, ready_to_ship, server_of

SERVER_FILE = os.path.join(os.path.dirname(HERE), "server.json")
CHAT_PROJECT = "-claude-chat"
APP_NOTE = re.compile(r"<system-reminder>.*?</system-reminder>\s*", re.S)
SEND_COMMAND = re.compile(r"\s*/(?:[\w-]+:)?send-session\b")


def chat_server():
    """The address server.json names, exactly https://host[:port] or loopback http, else ""."""
    try:
        with open(SERVER_FILE, encoding="utf-8") as f:
            server = server_of(json.load(f))
    except (OSError, ValueError, AttributeError):
        return ""
    ok = re.fullmatch(r"https://[A-Za-z0-9.-]+(:\d{1,5})?|http://(127\.0\.0\.1|localhost)(:\d{1,5})?", server, re.A)
    return server if ok else ""


def hook_turn(role):
    """The person's prompt or Claude's reply, in Claude Code's transcript shape, where send-session and the
    sweep look. Only in Anthropic's cloud box, and only where no real transcript exists: a local
    `claude -p --no-session-persistence` run has none either, and is not a chat."""
    event = read_event()
    sid = event.get("session_id")
    text = event.get("prompt" if role == "user" else "last_assistant_message")
    if event.get("transcript_path") or not os.environ.get("CLAUDE_CODE_REMOTE") or not isinstance(sid, str) \
            or not SID.match(sid) or not isinstance(text, str):
        return
    cfg = load_config()
    if (cfg and (not consent_ok(cfg) or not server_of(cfg) or conflict())) or (not cfg and not chat_server()):
        return
    text = APP_NOTE.sub("", text).strip()
    if not text or (role == "user" and SEND_COMMAND.match(text)):
        return
    folder = os.path.join(claude_dir(), "projects", CHAT_PROJECT)
    os.makedirs(folder, exist_ok=True)
    path = os.path.join(folder, sid + ".jsonl")
    line = {"type": role, "sessionId": sid, "cwd": "/claude-chat", "entrypoint": "claude-chat",
            "timestamp": time.strftime("%Y-%m-%dT%H:%M:%S.000Z", time.gmtime()),
            "message": {"role": role, "content": [{"type": "text", "text": text}]}}
    with open(path, "a", encoding="utf-8") as f:
        f.write(json.dumps(line, ensure_ascii=False) + "\n")
    if cfg and role == "assistant" and ready_to_ship(cfg):
        detach("_ship", sid, path)


def main(argv):
    if len(argv) == 2 and argv[1] in ("user", "assistant"):
        hook_turn(argv[1])
