"""POST /api/chat-plugin: the personal plugin for Claude Chat, built for whoever is signed in."""
import http.client
import io
import json
import threading
import urllib.parse
import zipfile
from http.server import ThreadingHTTPServer

import pytest

import apiserver
from analyzer import auth, cliauth, orgs, store


@pytest.fixture()
def server(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)
    monkeypatch.setenv("CSA_AUTH", "org")
    monkeypatch.delenv("CSA_AUTH_TOKEN", raising=False)
    monkeypatch.setenv("CSA_PUBLIC_URL", "https://csa.acme.test")
    srv = ThreadingHTTPServer(("127.0.0.1", 0), apiserver.Handler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    yield "http://127.0.0.1:%d" % srv.server_address[1]
    srv.shutdown()
    srv.server_close()


def post(base, headers):
    u = urllib.parse.urlsplit(base)
    c = http.client.HTTPConnection(u.hostname, u.port)
    c.request("POST", "/api/chat-plugin", body=b"{}", headers=dict({"Content-Type": "application/json"}, **headers))
    r = c.getresponse()
    return r.status, dict(r.getheaders()), r.read()


def browser(token, site="same-origin"):
    return {"Cookie": cliauth.session_cookie(token).split(";")[0], "Sec-Fetch-Site": site}


def test_the_download_carries_this_servers_url_and_a_member_login(server):
    admin = orgs.mint_token("boss@acme.test", store.DEFAULT_ORG, "web", role="admin")
    status, headers, body = post(server, browser(admin))
    assert status == 200, body
    assert headers["Content-Type"] == "application/zip"
    assert headers["Content-Disposition"] == 'attachment; filename="csa-chat-boss.zip"'
    z = zipfile.ZipFile(io.BytesIO(body))
    names = set(z.namelist())
    assert {"login.json", ".claude-plugin/plugin.json", "hooks/hooks.json", "scripts/csa.py", "scripts/chat.py",
            "skills/send-session/SKILL.md"} <= names
    assert not any("__pycache__" in n or n.endswith(".pyc") for n in names)
    login = json.loads(z.read("login.json"))
    assert login["server"] == "https://csa.acme.test", "the public URL, never the Host the request came in on"
    assert login["identity"] == "boss@acme.test"
    assert login["shipping"] == "plugin-manual", "nothing leaves a chat until its owner runs /csa:send-session"
    assert login["consent"]["policy_version"] == cliauth.CONSENT_POLICY
    status, principal = orgs.lookup(login["auth_token"])
    assert status == "ok" and principal["email"] == "boss@acme.test"
    assert principal["role"] == "member", "a token that lives in a chat box never carries admin"
    minted = [t for t in orgs.list_tokens(store.DEFAULT_ORG) if t["hostname"] == orgs.CHAT_HOSTNAME]
    assert len(minted) == 1 and minted[0]["email"] == "boss@acme.test"
    mcp = json.loads(z.read(".mcp.json"))["mcpServers"]["csa"]
    assert mcp == {"type": "http", "url": "https://csa.acme.test/mcp",
                   "headers": {"Authorization": "Bearer " + login["auth_token"]}}
    manifest = json.loads(z.read(".claude-plugin/plugin.json"))
    assert manifest["name"] == "csa" and manifest["defaultEnabled"] is True
    assert "boss@acme.test" in manifest["description"] and "https://csa.acme.test" in manifest["description"]


def test_a_cross_site_request_gets_no_plugin(server):
    member = orgs.mint_token("sam@acme.test", store.DEFAULT_ORG, "web")
    status, _, _ = post(server, browser(member, site="cross-site"))
    assert status == 401
    assert not [t for t in orgs.list_tokens(store.DEFAULT_ORG) if t["hostname"] == orgs.CHAT_HOSTNAME]


def test_no_public_url_means_no_plugin(server, monkeypatch):
    monkeypatch.delenv("CSA_PUBLIC_URL")
    member = orgs.mint_token("sam@acme.test", store.DEFAULT_ORG, "web")
    status, _, body = post(server, dict(browser(member), Host="csa.evil.test"))
    assert status == 421, body
    assert not [t for t in orgs.list_tokens(store.DEFAULT_ORG) if t["hostname"] == orgs.CHAT_HOSTNAME]


def chat_tokens(email):
    return [t for t in orgs.list_tokens(store.DEFAULT_ORG)
            if t["hostname"] == orgs.CHAT_HOSTNAME and t["email"] == email and t["active"]]


def test_only_the_latest_download_works(server):
    member = orgs.mint_token("sam@acme.test", store.DEFAULT_ORG, "web-sso")
    first = json.loads(zipfile.ZipFile(io.BytesIO(post(server, browser(member))[2])).read("login.json"))["auth_token"]
    second = json.loads(zipfile.ZipFile(io.BytesIO(post(server, browser(member))[2])).read("login.json"))["auth_token"]
    assert orgs.lookup(first)[0] == "revoked"
    assert orgs.lookup(second)[0] == "ok"
    assert len(chat_tokens("sam@acme.test")) == 1


def test_a_chat_token_stays_a_member_when_its_owner_is_promoted(server):
    member = orgs.mint_token("sam@acme.test", store.DEFAULT_ORG, "laptop")
    body = post(server, browser(member))[2]
    token = json.loads(zipfile.ZipFile(io.BytesIO(body)).read("login.json"))["auth_token"]
    orgs.mint_token("boss@acme.test", store.DEFAULT_ORG, "laptop", role="admin")
    assert orgs.set_role("sam@acme.test", store.DEFAULT_ORG, "admin") == 1, "the laptop token only"
    assert orgs.lookup(token)[1]["role"] == "member"
    assert orgs.lookup(member)[1]["role"] == "admin"


@pytest.mark.parametrize("who", ["bearer", "service"])
def test_only_a_person_at_the_dashboard_gets_a_plugin(server, who):
    if who == "service":
        token = orgs.mint_service_token(store.DEFAULT_ORG, "sam@acme.test", "ci-runner")
        headers = browser(token)
    else:
        token = orgs.mint_token("sam@acme.test", store.DEFAULT_ORG, "laptop")
        headers = {"Authorization": "Bearer " + token}
    status, _, _ = post(server, headers)
    assert status == 403
    assert chat_tokens("sam@acme.test") == []


def test_signed_out_gets_nothing(server):
    status, _, _ = post(server, {})
    assert status == 401
    assert auth.current_mode() == "org"


def test_the_mcp_address_follows_the_servers_own_setting(server, monkeypatch):
    monkeypatch.setenv("CSA_MCP_URL", "https://mcp.acme.test/mcp")
    member = orgs.mint_token("sam@acme.test", store.DEFAULT_ORG, "web-sso")
    z = zipfile.ZipFile(io.BytesIO(post(server, browser(member))[2]))
    assert json.loads(z.read(".mcp.json"))["mcpServers"]["csa"]["url"] == "https://mcp.acme.test/mcp"
