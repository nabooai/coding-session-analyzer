"""GET /install/chat-plugin.zip: one CSA plugin for Claude Chat, the same bytes for everyone, no secret inside."""
import http.client
import io
import json
import threading
import urllib.parse
import zipfile
from http.server import ThreadingHTTPServer

import pytest

import apiserver
from analyzer import orgs, store


@pytest.fixture()
def server(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)
    monkeypatch.setenv("CSA_AUTH", "org")
    monkeypatch.delenv("CSA_AUTH_TOKEN", raising=False)
    monkeypatch.delenv("CSA_MCP_URL", raising=False)
    monkeypatch.setenv("CSA_PUBLIC_URL", "https://csa.acme.test")
    srv = ThreadingHTTPServer(("127.0.0.1", 0), apiserver.Handler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    yield "http://127.0.0.1:%d" % srv.server_address[1]
    srv.shutdown()
    srv.server_close()


def get(base, headers=None):
    u = urllib.parse.urlsplit(base)
    c = http.client.HTTPConnection(u.hostname, u.port)
    c.request("GET", "/install/chat-plugin.zip", headers=headers or {})
    r = c.getresponse()
    return r.status, dict(r.getheaders()), r.read()


def test_the_plugin_names_this_server_and_signs_in_through_its_connector(server):
    status, headers, body = get(server)
    assert status == 200 and headers["Content-Type"] == "application/zip"
    z = zipfile.ZipFile(io.BytesIO(body))
    names = set(z.namelist())
    assert {"server.json", ".mcp.json", ".claude-plugin/plugin.json", "hooks/hooks.json", "scripts/csa.py",
            "scripts/chat.py", "skills/send-session/SKILL.md"} <= names
    assert "login.json" not in names
    assert not any("__pycache__" in n or n.endswith(".pyc") for n in names)
    assert json.loads(z.read("server.json")) == {"server": "https://csa.acme.test"}, "the public URL, never the Host"
    assert json.loads(z.read(".mcp.json")) == {"mcpServers": {"csa": {"type": "http", "url": "https://csa.acme.test/mcp"}}}


def test_the_plugin_holds_no_credential_and_mints_none(server):
    before = orgs.list_tokens(store.DEFAULT_ORG)
    _, _, body = get(server)
    z = zipfile.ZipFile(io.BytesIO(body))
    for name in ("server.json", ".mcp.json", ".claude-plugin/plugin.json"):
        assert b"csa_" not in z.read(name) and b"Authorization" not in z.read(name)
    assert orgs.list_tokens(store.DEFAULT_ORG) == before


def test_every_download_is_the_same_bytes(server):
    assert get(server)[2] == get(server)[2]


def test_the_mcp_address_follows_the_servers_own_setting(server, monkeypatch):
    monkeypatch.setenv("CSA_MCP_URL", "https://mcp.acme.test/mcp")
    z = zipfile.ZipFile(io.BytesIO(get(server)[2]))
    assert json.loads(z.read(".mcp.json"))["mcpServers"]["csa"]["url"] == "https://mcp.acme.test/mcp"


def test_without_a_public_url_there_is_no_plugin(server, monkeypatch):
    monkeypatch.delenv("CSA_PUBLIC_URL")
    assert get(server, {"Host": "csa.evil.test"})[0] == 421


def test_without_oauth_there_is_no_plugin(server, monkeypatch):
    monkeypatch.setenv("CSA_AUTH", "token")
    monkeypatch.setenv("CSA_AUTH_TOKEN", "s" * 40)
    assert get(server)[0] == 404


def test_the_personal_plugin_route_is_gone(server):
    u = urllib.parse.urlsplit(server)
    c = http.client.HTTPConnection(u.hostname, u.port)
    c.request("POST", "/api/chat-plugin", body=b"{}", headers={"Content-Type": "application/json"})
    assert c.getresponse().status in (401, 404)
