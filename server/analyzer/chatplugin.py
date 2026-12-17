"""The personal CSA plugin for Claude Chat: the repo's csa-plugin plus a login.json for one person.

A Chat runs in a cloud box that starts empty every time, so the plugin cannot sign in once and remember it.
It carries the login instead, and lays it down at the start of each chat (csa-plugin/scripts/chat.py).
Downloading it is the consent: the person signed in here and asked for it, so the login records that, in
manual mode, where nothing leaves a chat until they run /csa:send-session."""
import io
import json
import time
import zipfile
from pathlib import Path

from analyzer import cliauth, orgs

PLUGIN_DIR = Path(__file__).resolve().parents[2] / "csa-plugin"
MANUAL = "plugin-manual"


def _login(base_url, email, token, pol):
    now = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    days = pol.get("archive_days") if isinstance(pol.get("archive_days"), int) else 0
    return {"server": base_url, "identity": email, "auth_token": token, "shipping": MANUAL,
            "redaction": {"mode": pol.get("redaction_min") or "secrets"}, "sweep_from": now,
            "server_archive_days": days, "backfill": False,
            "consent": {"policy_version": cliauth.CONSENT_POLICY, "accepted_at": now, "method": "chat-plugin-download",
                        "identity_at_consent": email, "archive_days_at_consent": days}}


def _manifest(raw, base_url, email):
    manifest = json.loads(raw)
    manifest["defaultEnabled"] = True
    manifest["description"] = ("Your personal CSA plugin for %s, signed in as %s. Nothing leaves a chat until you "
                               "run /csa:send-session; secrets are stripped first. Do not share this plugin: it "
                               "carries your login." % (base_url, email))
    return json.dumps(manifest, indent=2) + "\n"


def _mcp(mcp_url, token):
    """CSA's ask, fact and flag tools in the chat, through Claude's own connector, with the same token."""
    return {"mcpServers": {"csa": {"type": "http", "url": mcp_url,
                                   "headers": {"Authorization": "Bearer " + token}}}}


def build(base_url, mcp_url, email, org_id):
    """-> (filename, zip bytes). One live Chat token per person: a new download revokes the last, so a
    lost zip stops working the moment its owner fetches another."""
    pol = cliauth.policy(org_id)
    for t in orgs.list_tokens(org_id):
        if t["active"] and t["hostname"] == orgs.CHAT_HOSTNAME and (t["email"] or "").lower() == email.lower():
            orgs.revoke(t["token_hash"], org_id=org_id)
    token = orgs.mint_token(email, org_id, orgs.CHAT_HOSTNAME, role="member")
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as z:
        for path in sorted(PLUGIN_DIR.rglob("*")):
            arc = path.relative_to(PLUGIN_DIR).as_posix()
            if not path.is_file() or "__pycache__" in path.parts or path.suffix == ".pyc" or arc == "login.json":
                continue
            data = path.read_bytes()
            if arc == ".claude-plugin/plugin.json":
                data = _manifest(data, base_url, email).encode("utf-8")
            z.writestr(arc, data)
        z.writestr("login.json", json.dumps(_login(base_url, email, token, pol), indent=2) + "\n")
        z.writestr(".mcp.json", json.dumps(_mcp(mcp_url, token), indent=2) + "\n")
    return "csa-chat-%s.zip" % email.split("@")[0], buf.getvalue()
