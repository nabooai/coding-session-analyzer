"""Claude Chat for the CSA plugin. A Chat runs in a cloud box that starts empty every time and writes no
transcript, so a personal plugin (one a CSA server built for one person) carries its own login, and the
hooks write the transcript turn by turn. Everything after that is csa.py's ordinary ship path."""
import json
import os
import re
import time

from csa import (HERE, SID, claude_dir, conflict, consent_ok, csa_path, detach, load_config, make_csa_dir,
                 read_event, ready_to_ship, save_config, server_of)

LOGIN = os.path.join(os.path.dirname(HERE), "login.json")
CHAT_PROJECT = "-claude-chat"
APP_NOTE = re.compile(r"<system-reminder>.*?</system-reminder>\s*", re.S)
SEND_COMMAND = re.compile(r"\s*/(?:[\w-]+:)?send-session\b")


def install_login():
    """An existing ~/.csa/config.json always wins: it is a choice someone already made."""
    if os.path.exists(csa_path("config.json")) or not os.path.isfile(LOGIN):
        return
    with open(LOGIN, encoding="utf-8") as f:
        login = json.load(f)
    if isinstance(login, dict) and server_of(login):
        make_csa_dir()
        save_config(login)


def hook_turn(role):
    """The person's prompt or Claude's reply, in Claude Code's transcript shape, where send-session and the
    sweep look. Only in Anthropic's cloud box, and only where no real transcript exists: a local
    `claude -p --no-session-persistence` run has none either, and is not a chat."""
    cfg = load_config()
    if not cfg or not consent_ok(cfg) or not server_of(cfg) or conflict():
        return
    event = read_event()
    sid = event.get("session_id")
    text = event.get("prompt" if role == "user" else "last_assistant_message")
    if event.get("transcript_path") or not os.environ.get("CLAUDE_CODE_REMOTE") or not isinstance(sid, str) or not SID.match(sid) or not isinstance(text, str):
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
    if role == "assistant" and ready_to_ship(cfg):
        detach("_ship", sid, path)


def main(argv):
    if argv[0] == "login":
        install_login()
    elif len(argv) == 2 and argv[1] in ("user", "assistant"):
        install_login()                 # Chat may run the first prompt's hooks before SessionStart's are done
        hook_turn(argv[1])
