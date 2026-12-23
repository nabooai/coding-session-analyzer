"""The CSA plugin for Claude Chat: the repo's csa-plugin plus this server's address. The same zip for
everyone, with no secret in it.

Claude signs the person in through the CSA connector the zip declares (OAuth, analyzer/oauth.py). A chat's
hooks never see that sign-in, so /csa:send-session asks the connector for a single-use upload ticket and
sends with it (csa-plugin/scripts/csa_commands.py). server.json pins where it sends, so a ticket relayed by
the model cannot carry a transcript anywhere else."""
import io
import json
import zipfile
from pathlib import Path

PLUGIN_DIR = Path(__file__).resolve().parents[2] / "csa-plugin"


def _manifest(raw, base_url):
    manifest = json.loads(raw)
    manifest["defaultEnabled"] = True
    manifest["description"] = ("CSA for %s. Connect the CSA connector and sign in, then /csa:send-session sends a "
                               "chat to your team's memory. Nothing leaves a chat until you run it; secrets are "
                               "stripped first." % base_url)
    return json.dumps(manifest, indent=2) + "\n"


def _entry(name):
    """Fixed time and mode, so every download of one server's plugin is the same bytes."""
    info = zipfile.ZipInfo(name, (2026, 1, 1, 0, 0, 0))
    info.external_attr, info.compress_type = 0o644 << 16, zipfile.ZIP_DEFLATED
    return info


def build(base_url, mcp_url):
    """-> zip bytes."""
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as z:
        for path in sorted(PLUGIN_DIR.rglob("*")):
            arc = path.relative_to(PLUGIN_DIR).as_posix()
            if not path.is_file() or "__pycache__" in path.parts or path.suffix == ".pyc":
                continue
            data = path.read_bytes()
            if arc == ".claude-plugin/plugin.json":
                data = _manifest(data, base_url).encode("utf-8")
            z.writestr(_entry(arc), data)
        z.writestr(_entry("server.json"), json.dumps({"server": base_url}, indent=2) + "\n")
        z.writestr(_entry(".mcp.json"), json.dumps({"mcpServers": {"csa": {"type": "http", "url": mcp_url}}},
                                                   indent=2) + "\n")
    return buf.getvalue()
