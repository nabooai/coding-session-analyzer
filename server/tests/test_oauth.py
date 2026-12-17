"""OAuth 2.1 for the MCP server: discovery, registration, the consent page, the code exchange, and the
single-use upload ticket a connected chat sends with."""
import asyncio
import base64
import hashlib
import http.client
import json
import re
import threading
import urllib.parse
from http.server import ThreadingHTTPServer

import pytest
from sqlalchemy import update

import apiserver
from analyzer import cliauth, db, oauth, orgs, store, tenant

CALLBACK = "https://claude.ai/api/mcp/auth_callback"
VERIFIER = "v" * 43 + "-verifier"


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


def call(base, method, path, body=None, headers=None):
    u = urllib.parse.urlsplit(base)
    c = http.client.HTTPConnection(u.hostname, u.port)
    c.request(method, path, body=body, headers=headers or {})
    r = c.getresponse()
    return r.status, dict(r.getheaders()), r.read()


def browser(token, site="same-origin"):
    return {"Cookie": cliauth.session_cookie(token).split(";")[0], "Sec-Fetch-Site": site,
            "Content-Type": "application/json"}


def challenge(verifier=VERIFIER):
    return base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()


def register(base, uris=(CALLBACK,), name="Claude"):
    status, _, body = call(base, "POST", "/oauth/register", json.dumps({"redirect_uris": list(uris), "client_name": name}),
                           {"Content-Type": "application/json"})
    return status, json.loads(body)


def authorize_url(client_id, **over):
    q = dict(response_type="code", client_id=client_id, redirect_uri=CALLBACK, state="st-1",
             code_challenge=challenge(), code_challenge_method="S256", resource="https://csa.acme.test/mcp")
    q.update(over)
    return "/oauth/authorize?" + urllib.parse.urlencode({k: v for k, v in q.items() if v is not None})


def start(base, client_id, **over):
    status, _, page = call(base, "GET", authorize_url(client_id, **over))
    assert status == 200, page
    return urllib.parse.parse_qs(urllib.parse.urlsplit(
        re.search(rb'href="([^"]+)"', page).group(1).decode().replace("&amp;", "&")).query)["req"][0]


def approve(base, req, session, allow=True):
    status, _, body = call(base, "POST", "/oauth/approve", json.dumps({"req": req, "allow": allow}), browser(session))
    return status, json.loads(body)


def exchange(base, code, client_id, verifier=VERIFIER, redirect_uri=CALLBACK):
    form = urllib.parse.urlencode(dict(grant_type="authorization_code", code=code, client_id=client_id,
                                       redirect_uri=redirect_uri, code_verifier=verifier,
                                       resource="https://csa.acme.test/mcp"))
    status, _, body = call(base, "POST", "/oauth/token", form, {"Content-Type": "application/x-www-form-urlencoded"})
    return status, json.loads(body)


def signed_in_code(base, email="dana@acme.test", role=None):
    session = orgs.mint_token(email, store.DEFAULT_ORG, "web-sso", role=role, verified=True)
    _, client = register(base)
    req = start(base, client["client_id"])
    status, out = approve(base, req, session)
    assert status == 200, out
    q = urllib.parse.parse_qs(urllib.parse.urlsplit(out["redirect"]).query)
    return client["client_id"], q


def test_discovery_names_the_mcp_server_and_this_issuer(server):
    status, headers, body = call(server, "GET", "/.well-known/oauth-protected-resource/mcp")
    assert status == 200
    assert json.loads(body)["resource"] == "https://csa.acme.test/mcp"
    assert json.loads(body)["authorization_servers"] == ["https://csa.acme.test"]
    status, _, body = call(server, "GET", "/.well-known/oauth-authorization-server")
    meta = json.loads(body)
    assert meta["issuer"] == "https://csa.acme.test"
    assert meta["registration_endpoint"] == "https://csa.acme.test/oauth/register"
    assert meta["code_challenge_methods_supported"] == ["S256"]
    assert meta["token_endpoint_auth_methods_supported"] == ["none"]


def test_discovery_is_a_404_outside_org_mode(server, monkeypatch):
    monkeypatch.setenv("CSA_AUTH", "token")
    monkeypatch.setenv("CSA_AUTH_TOKEN", "s" * 40)
    status, headers, _ = call(server, "GET", "/.well-known/oauth-authorization-server")
    assert status == 404 and headers["Content-Type"] == "application/json"


@pytest.mark.parametrize("uri", [
    "https://claude.ai.evil.test/api/mcp/auth_callback",
    "https://claude.ai/api/mcp/auth_callback/../../evil",
    "http://claude.ai/api/mcp/auth_callback",
    "http://localhost.evil.test/callback",
    "http://127.0.0.1@evil.test/callback",
    "http://user@localhost/callback",
    "http://127.0.0.1.nip.io/callback",
    "https://localhost/callback",
    "http://localhost:99999/callback",
    "http://localhost/callback#frag",
    "javascript:alert(1)",
    "http://localhost/call\r\nback",
    " http://localhost/callback",
])
def test_registration_refuses_a_redirect_off_the_allowlist(server, uri):
    status, out = register(server, (uri,))
    assert status == 400 and out["error"] == "invalid_redirect_uri"


def test_registration_accepts_claude_and_a_loopback_callback(server):
    status, out = register(server, (CALLBACK, "http://localhost:33418/callback"), name="Claude")
    assert status == 201 and out["token_endpoint_auth_method"] == "none"
    assert oauth.client(out["client_id"])["redirect_uris"] == [CALLBACK, "http://localhost:33418/callback"]


def test_a_forged_client_id_with_a_foreign_redirect_is_not_a_client():
    forged = oauth.CLIENT_PREFIX + base64.urlsafe_b64encode(
        json.dumps({"n": "x", "r": ["https://evil.test/cb"]}).encode()).decode().rstrip("=")
    assert oauth.client(forged) is None


def test_the_whole_flow_mints_a_member_token_for_the_mcp_server_only(server):
    client_id, q = signed_in_code(server, email="boss@acme.test", role="admin")
    assert q["state"] == ["st-1"] and q["iss"] == ["https://csa.acme.test"]
    status, out = exchange(server, q["code"][0], client_id)
    assert status == 200, out
    assert out["token_type"] == "Bearer" and "refresh_token" not in out
    found, principal = orgs.lookup(out["access_token"])
    assert found == "ok" and principal["email"] == "boss@acme.test"
    assert principal["scope"] == "mcp" and principal["role"] == "member", "an admin's connector is still a member"
    row = [t for t in orgs.list_tokens(store.DEFAULT_ORG) if t["scope"] == "mcp"]
    assert [t["hostname"] for t in row] == ["oauth:Claude"]
    status, _, body = call(server, "GET", "/api/facts", headers={"Authorization": "Bearer " + out["access_token"]})
    assert status == 401 and b"MCP server only" in body


def test_promotion_never_reaches_a_connector_token(server):
    client_id, q = signed_in_code(server, email="dana@acme.test")
    token = exchange(server, q["code"][0], client_id)[1]["access_token"]
    orgs.set_role("dana@acme.test", store.DEFAULT_ORG, "admin")
    assert orgs.lookup(token)[1]["role"] == "member"


def test_a_replayed_code_revokes_the_token_it_issued(server):
    client_id, q = signed_in_code(server)
    first = exchange(server, q["code"][0], client_id)[1]["access_token"]
    status, out = exchange(server, q["code"][0], client_id)
    assert status == 400 and out["error"] == "invalid_grant"
    assert orgs.lookup(first)[0] == "revoked"


def test_a_wrong_verifier_fails_and_spends_the_code(server):
    client_id, q = signed_in_code(server)
    status, out = exchange(server, q["code"][0], client_id, verifier="w" * 50)
    assert status == 400 and "code_verifier" in out["error_description"]
    status, _ = exchange(server, q["code"][0], client_id)
    assert status == 400, "a code guessed at once cannot be retried with the right verifier"


def test_a_code_for_another_redirect_or_client_fails(server):
    client_id, q = signed_in_code(server)
    status, out = exchange(server, q["code"][0], client_id, redirect_uri="http://localhost:1/cb")
    assert status == 400 and out["error"] == "invalid_grant"
    _, other = register(server, name="Other")
    client_id, q = signed_in_code(server)
    assert exchange(server, q["code"][0], other["client_id"])[0] == 400


def test_a_flood_of_requests_never_evicts_an_approved_code(server, monkeypatch):
    monkeypatch.setattr(oauth, "_MAX_ROWS", 3)
    client_id, q = signed_in_code(server)
    for _ in range(5):
        start(server, client_id)
    assert exchange(server, q["code"][0], client_id)[0] == 200


def test_an_expired_code_fails(server):
    client_id, q = signed_in_code(server)
    con = orgs.control_db()
    db.run(con, update(tenant.OAuthRequest.__table__).values(approved_at=orgs._now(-oauth.CODE_TTL - 5)))
    con.commit()
    assert exchange(server, q["code"][0], client_id)[1]["error_description"] == "the code expired"


def test_an_unknown_client_or_redirect_gets_a_page_and_no_redirect(server):
    status, headers, page = call(server, "GET", authorize_url("csa-client-garbage"))
    assert status == 400 and "Location" not in headers and b"not registered" in page
    _, client = register(server)
    status, headers, page = call(server, "GET", authorize_url(client["client_id"], redirect_uri="http://localhost:9/x"))
    assert status == 400 and "Location" not in headers


def test_missing_pkce_or_a_foreign_resource_is_told_to_the_client(server):
    _, client = register(server)
    status, headers, _ = call(server, "GET", authorize_url(client["client_id"], code_challenge=None))
    assert status == 302
    q = urllib.parse.parse_qs(urllib.parse.urlsplit(headers["Location"]).query)
    assert q["error"] == ["invalid_request"] and q["state"] == ["st-1"]
    assert headers["Location"].startswith(CALLBACK + "?")
    status, headers, _ = call(server, "GET", authorize_url(client["client_id"], code_challenge_method="plain"))
    assert status == 302 and "invalid_request" in headers["Location"]
    status, headers, _ = call(server, "GET", authorize_url(client["client_id"], resource="https://evil.test/mcp"))
    assert status == 302 and "invalid_target" in headers["Location"]


def test_the_consent_page_names_the_person_and_escapes_what_the_client_said(server):
    session = orgs.mint_token("dana@acme.test", store.DEFAULT_ORG, "web-sso", verified=True)
    _, client = register(server, name='<script>alert(1)</script>')
    req = start(server, client["client_id"])
    status, headers, page = call(server, "GET", "/oauth/consent?req=" + req, headers=browser(session))
    assert status == 200 and headers["Content-Security-Policy"] == "frame-ancestors 'none'"
    assert b"dana@acme.test" in page and b"Connect Claude to CSA" in page
    assert b"<script>alert(1)" not in page and b"&lt;script&gt;alert(1)" in page
    status, _, page = call(server, "GET", "/oauth/consent?req=" + req)
    assert status == 200 and b"Sign in" in page and b"dana@acme.test" not in page


def test_approve_needs_this_site_and_a_session(server):
    session = orgs.mint_token("dana@acme.test", store.DEFAULT_ORG, "web-sso", verified=True)
    _, client = register(server)
    req = start(server, client["client_id"])
    status, _, _ = call(server, "POST", "/oauth/approve", json.dumps({"req": req, "allow": True}),
                        browser(session, site="cross-site"))
    assert status == 401
    status, _, _ = call(server, "POST", "/oauth/approve", json.dumps({"req": req, "allow": True}),
                        {"Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"})
    assert status == 401
    status, out = approve(server, req, session, allow=False)
    assert status == 200 and "error=access_denied" in out["redirect"] and "code=" not in out["redirect"]
    assert approve(server, req, session)[0] == 410, "an answered request cannot be approved after all"


def test_revoke_ends_a_connector_token_and_nothing_else(server):
    client_id, q = signed_in_code(server)
    token = exchange(server, q["code"][0], client_id)[1]["access_token"]
    laptop = orgs.mint_token("dana@acme.test", store.DEFAULT_ORG, "dana-mbp")
    for t in (token, laptop):
        status, _, _ = call(server, "POST", "/oauth/revoke", urllib.parse.urlencode({"token": t}),
                            {"Content-Type": "application/x-www-form-urlencoded"})
        assert status == 200
    assert orgs.lookup(token)[0] == "revoked" and orgs.lookup(laptop)[0] == "ok"


def connection():
    return orgs._hash(orgs.mint_token("dana@acme.test", store.DEFAULT_ORG, "oauth:Claude", scope="mcp"))


def test_a_ticket_dies_with_the_connection_that_asked_for_it(server):
    token = orgs.mint_token("dana@acme.test", store.DEFAULT_ORG, "oauth:Claude", scope="mcp")
    ticket = oauth.issue_ticket("dana@acme.test", store.DEFAULT_ORG, "chat-1", orgs._hash(token))
    orgs.revoke(token)
    assert oauth.use_ticket(ticket, "chat-1") is None


def test_a_connector_token_is_no_dashboard_session(server):
    token = orgs.mint_token("dana@acme.test", store.DEFAULT_ORG, "oauth:Claude", scope="mcp")
    _, client = register(server)
    req = start(server, client["client_id"])
    status, _ = approve(server, req, token)
    assert status == 401, "an MCP token must not approve sign-ins, or anything a browser session may"
    status, _, body = call(server, "POST", "/api/cli-auth/new", json.dumps({"hostname": "x"}),
                           {"Content-Type": "application/json"})
    pairing = json.loads(body)
    status, _, body = call(server, "POST", "/api/cli-auth/approve",
                           json.dumps({"nonce": pairing["nonce"], "code": pairing["code"]}), browser(token))
    assert status != 200 or not json.loads(body).get("ok"), body


def test_a_code_redeemed_twice_at_once_mints_one_token(server, monkeypatch):
    client_id, q = signed_in_code(server)
    real = oauth.orgs.mint_token
    first = []

    def racing_mint(*a, **kw):
        token = real(*a, **kw)
        if not first:
            first.append(token)
            first.append(oauth.exchange(urllib.parse.parse_qs(urllib.parse.urlencode(dict(
                grant_type="authorization_code", code=q["code"][0], client_id=client_id,
                redirect_uri=CALLBACK, code_verifier=VERIFIER))), "https://csa.acme.test"))
        return token
    monkeypatch.setattr(oauth.orgs, "mint_token", racing_mint)
    assert exchange(server, q["code"][0], client_id)[0] == 200
    assert first[1][0] == 400, "the second redemption, started while the first was minting, is refused"


def test_a_ticket_sends_one_session_once_as_its_person(server, monkeypatch):
    sent = []
    monkeypatch.setattr(apiserver, "ingest_session",
                        lambda sid, content, owner, **kw: sent.append((sid, owner, kw["org_id"])) or {"ok": True})
    ticket = oauth.issue_ticket("dana@acme.test", store.DEFAULT_ORG, "chat-1", connection())
    body = json.dumps({"session_id": "chat-1", "content": "{}", "owner": "boss@acme.test"})
    hdrs = {"Authorization": "Bearer " + ticket, "Content-Type": "application/json"}
    assert call(server, "POST", "/api/ingest", body, hdrs)[0] == 200
    assert sent == [("chat-1", "dana@acme.test", store.DEFAULT_ORG)], "the ticket's person, never the body's owner"
    status, _, out = call(server, "POST", "/api/ingest", body, hdrs)
    assert status == 401 and b"Ask for a new one" in out
    other = oauth.issue_ticket("dana@acme.test", store.DEFAULT_ORG, "chat-1", connection())
    assert call(server, "POST", "/api/ingest", json.dumps({"session_id": "chat-2"}),
                dict(hdrs, **{"Authorization": "Bearer " + other}))[0] == 401
    assert oauth.use_ticket(other, "chat-1") is None, "a refused attempt still spends the ticket"
    assert len(sent) == 1


def test_a_ticket_needs_a_whole_session_id(server):
    for bad in ("sess-1\n", "../x", "a/b", ""):
        with pytest.raises(ValueError):
            oauth.issue_ticket("dana@acme.test", store.DEFAULT_ORG, bad, connection())


def test_an_expired_ticket_is_refused(server):
    ticket = oauth.issue_ticket("dana@acme.test", store.DEFAULT_ORG, "chat-1", connection())
    con = orgs.control_db()
    db.run(con, update(tenant.UploadTicket.__table__).values(created=orgs._now(-oauth.TICKET_TTL - 5)))
    con.commit()
    assert oauth.use_ticket(ticket, "chat-1") is None


def test_a_ticket_is_no_bearer(server):
    ticket = oauth.issue_ticket("dana@acme.test", store.DEFAULT_ORG, "chat-1", connection())
    assert call(server, "GET", "/api/facts", headers={"Authorization": "Bearer " + ticket})[0] == 401
    assert call(server, "POST", "/api/ask", json.dumps({"q": "x"}),
                {"Authorization": "Bearer " + ticket, "Content-Type": "application/json"})[0] == 401


@pytest.fixture()
def mcp_srv(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)
    monkeypatch.setenv("CSA_AUTH", "org")
    monkeypatch.delenv("CSA_AUTH_TOKEN", raising=False)
    monkeypatch.delenv("CSA_MCP_URL", raising=False)
    monkeypatch.setenv("CSA_PUBLIC_URL", "https://csa.acme.test")
    import mcp_server
    return mcp_server


def through_gate(mcp_server, path, headers=None):
    seen, sent = [], []

    async def app(scope, receive, send):
        seen.append(scope)

    async def send(msg):
        sent.append(msg)

    scope = {"type": "http", "path": path, "headers": [(k.lower().encode(), v.encode())
                                                       for k, v in (headers or {}).items()]}
    asyncio.run(mcp_server._AuthGate(app)(scope, None, send))
    return seen, sent


def test_the_mcp_401_points_at_discovery(mcp_srv):
    seen, sent = through_gate(mcp_srv, "/mcp")
    assert not seen and sent[0]["status"] == 401
    assert dict(sent[0]["headers"])[b"www-authenticate"] == \
        b'Bearer resource_metadata="https://csa.acme.test/.well-known/oauth-protected-resource/mcp"'
    seen, sent = through_gate(mcp_srv, "/.well-known/oauth-protected-resource/mcp")
    assert not seen and sent[0]["status"] == 200
    assert json.loads(sent[1]["body"])["resource"] == "https://csa.acme.test/mcp"


def test_the_mcp_server_takes_a_connector_token_and_knows_its_person(mcp_srv):
    token = orgs.mint_token("dana@acme.test", store.DEFAULT_ORG, "oauth:Claude", scope="mcp")
    seen, _ = through_gate(mcp_srv, "/mcp", {"Authorization": "Bearer " + token})
    assert seen and seen[0]["state"]["csa_principal"]["email"] == "dana@acme.test"
    assert seen[0]["state"]["csa_token_hash"] == orgs._hash(token)


class _State:
    def __init__(self, principal, token_hash):
        self.csa_principal, self.csa_token_hash = principal, token_hash


class _Req:
    def __init__(self, principal, token_hash):
        self.headers = {}
        self.state = _State(principal, token_hash)


class _Ctx:
    def __init__(self, principal, token_hash):
        self.request_context = type("RC", (), {"request": _Req(principal, token_hash)})()


def test_upload_ticket_is_for_a_signed_in_person_only(mcp_srv):
    out = json.loads(mcp_srv.upload_ticket("chat-9", _Ctx({"email": "dana@acme.test", "org_id": "default"},
                                                          connection())))
    assert out["ok"] and out["email"] == "dana@acme.test" and out["redaction_min"] in ("secrets", "privacy", "strict")
    assert "archive_days" in out
    assert oauth.use_ticket(out["ticket"], "chat-9") == ("dana@acme.test", "default")
    out = json.loads(mcp_srv.upload_ticket("chat-9", _Ctx({"email": None, "org_id": "default"}, connection())))
    assert not out["ok"]
    out = json.loads(mcp_srv.upload_ticket("../etc", _Ctx({"email": "dana@acme.test", "org_id": "default"},
                                                          connection())))
    assert not out["ok"]
