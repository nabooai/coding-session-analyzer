"""OAuth 2.1 for the MCP server: Claude signs a person in to CSA instead of carrying a pasted token.

Discovery (RFC 9728, RFC 8414), registration (RFC 7591), authorization code with PKCE S256, and
revocation (RFC 7009). The access token is an ordinary per-user token with scope 'mcp': the MCP
server accepts it, the HTTP API refuses it, it is always a member, and it idles out and is revoked
like every other token. There is no refresh token: when it lapses Claude signs in again.

A registered client is not stored. Its client_id encodes its name and redirect URIs, and every use
checks those URIs against the allowlist again, so a forged client_id gains nothing over registering.

A chat's hook scripts never see the OAuth token, so the MCP tool `upload_ticket` hands the chat a
single-use ticket for one session id, which /api/ingest takes as its bearer."""
import base64
import hashlib
import html
import json
import logging
import os
import re
import secrets
import urllib.parse

from sqlalchemy import column, delete, func, insert, select, update

from . import cliauth, db, orgs, tenant

log = logging.getLogger("csa.oauth")

_RQ = tenant.OAuthRequest.__table__
_TK = tenant.UploadTicket.__table__

CLAUDE_CALLBACKS = ("https://claude.ai/api/mcp/auth_callback", "https://claude.com/api/mcp/auth_callback")
REQUEST_TTL = 10 * 60
CODE_TTL = 60
TICKET_TTL = 10 * 60
TICKET_PREFIX = "tkt_"
CLIENT_PREFIX = "csa-client-"
_MAX_ROWS = 10000
_SESSION_ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,127}")


def mcp_url(base):
    return (os.environ.get("CSA_MCP_URL") or base + "/mcp").rstrip("/")


def protected_resource(base):
    return {"resource": mcp_url(base), "authorization_servers": [base],
            "bearer_methods_supported": ["header"], "scopes_supported": [orgs.SCOPE_MCP]}


def server_metadata(base):
    return {"issuer": base,
            "authorization_endpoint": base + "/oauth/authorize",
            "token_endpoint": base + "/oauth/token",
            "registration_endpoint": base + "/oauth/register",
            "revocation_endpoint": base + "/oauth/revoke",
            "response_types_supported": ["code"],
            "grant_types_supported": ["authorization_code"],
            "code_challenge_methods_supported": ["S256"],
            "token_endpoint_auth_methods_supported": ["none"],
            "revocation_endpoint_auth_methods_supported": ["none"],
            "scopes_supported": [orgs.SCOPE_MCP],
            "authorization_response_iss_parameter_supported": True}


def _loopback(uri):
    """RFC 8252 loopback: plain http to this computer, any port, no credentials or fragment."""
    try:
        u = urllib.parse.urlsplit(uri)
        port = u.port
    except ValueError:
        return False
    return (u.scheme == "http" and u.hostname in ("localhost", "127.0.0.1", "::1") and port != 0
            and "@" not in u.netloc and not u.fragment)


def valid_redirect(uri):
    return isinstance(uri, str) and len(uri) <= 300 and not re.search(r"[\x00-\x20\x7f]", uri) \
        and (uri in CLAUDE_CALLBACKS or _loopback(uri))


def _same_redirect(registered, given):
    """Exact match, except that a loopback URI may come back on another port (RFC 8252 7.3)."""
    if registered == given:
        return True
    if not (_loopback(registered) and _loopback(given)):
        return False
    a, b = urllib.parse.urlsplit(registered), urllib.parse.urlsplit(given)
    return (a.hostname, a.path, a.query) == (b.hostname, b.path, b.query)


def _b64(data):
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode()


def register(body):
    """(status, body) for RFC 7591 registration. Public clients only: whatever auth method was asked
    for, the answer is none, and PKCE is what protects the code."""
    uris = body.get("redirect_uris")
    if not isinstance(uris, list) or not 1 <= len(uris) <= 5 or not all(valid_redirect(u) for u in uris):
        return 400, {"error": "invalid_redirect_uri",
                     "error_description": "redirect_uris must be Claude's connector callback or a loopback address"}
    name = " ".join(str(body.get("client_name") or "").split())[:60] or "MCP client"
    client_id = CLIENT_PREFIX + _b64(json.dumps({"n": name, "r": uris}, separators=(",", ":")).encode())
    return 201, {"client_id": client_id, "client_name": name, "redirect_uris": uris,
                 "token_endpoint_auth_method": "none", "grant_types": ["authorization_code"],
                 "response_types": ["code"]}


def client(client_id):
    """{"name", "redirect_uris"} of a client_id this server issued, else None."""
    if not isinstance(client_id, str) or not client_id.startswith(CLIENT_PREFIX) or len(client_id) > 4000:
        return None
    try:
        raw = client_id[len(CLIENT_PREFIX):]
        c = json.loads(base64.urlsafe_b64decode(raw + "=" * (-len(raw) % 4)))
        name, uris = str(c["n"])[:60], c["r"]
    except (ValueError, KeyError, TypeError):
        return None
    if not isinstance(uris, list) or not 1 <= len(uris) <= 5 or not all(valid_redirect(u) for u in uris):
        return None
    return {"name": name, "redirect_uris": uris}


def who_asks(redirect_uri):
    """The app the code goes to, from where it goes rather than the name it gave itself."""
    return "Claude" if redirect_uri in CLAUDE_CALLBACKS else "this app"


def _with_query(uri, params):
    return uri + ("&" if urllib.parse.urlsplit(uri).query else "?") + urllib.parse.urlencode(params)


def _live_request(req):
    return (_RQ.c.req_hash == orgs._hash(req), _RQ.c.approved_at.is_(None),
            _RQ.c.created >= orgs._now(-REQUEST_TTL))


def _prune(con):
    db.run(con, delete(_RQ).where(_RQ.c.created < orgs._now(-REQUEST_TTL - CODE_TTL)))
    db.run(con, delete(_TK).where(_TK.c.created < orgs._now(-TICKET_TTL)))
    waiting = db.run(con, select(func.count()).select_from(_RQ).where(_RQ.c.approved_at.is_(None))).fetchone()[0]
    if waiting >= _MAX_ROWS:                             # a flood of anonymous requests never evicts an approved one
        db.run(con, delete(_RQ).where(_RQ.c.req_hash.in_(
            select(_RQ.c.req_hash).where(_RQ.c.approved_at.is_(None))
            .order_by(_RQ.c.created, column("rowid")).limit(waiting - _MAX_ROWS + 1))))


def authorize(qs, base, base_iss=None):
    """Check an authorization request. -> ("error", sentence) when the client or its redirect is not
    to be trusted, so nothing may be sent there; ("redirect", url) for an error the client should hear;
    ("consent", req) once the request is recorded and waits for the person."""
    get = lambda k: (qs.get(k) or [""])[0]
    c = client(get("client_id"))
    if c is None:
        return "error", "This app is not registered with this CSA server."
    redirect = get("redirect_uri") or (c["redirect_uris"][0] if len(c["redirect_uris"]) == 1 else "")
    if not any(_same_redirect(r, redirect) for r in c["redirect_uris"]):
        return "error", "This app asked to be sent somewhere it did not register."
    state = get("state")[:500]
    fail = lambda code, why: ("redirect", _with_query(redirect, {k: v for k, v in (
        ("error", code), ("error_description", why), ("state", state), ("iss", base)) if v}))
    if get("response_type") != "code":
        return fail("unsupported_response_type", "only the authorization code flow is supported")
    challenge = get("code_challenge")
    if get("code_challenge_method") != "S256" or not re.fullmatch(r"[A-Za-z0-9_-]{43}", challenge):
        return fail("invalid_request", "PKCE with code_challenge_method S256 is required")
    if get("resource") and get("resource").rstrip("/") != mcp_url(base):
        return fail("invalid_target", "this server only issues tokens for its MCP server")
    con = orgs.control_db()
    _prune(con)
    req = secrets.token_urlsafe(24)
    db.run(con, insert(_RQ).values(
        req_hash=orgs._hash(req), client_id=get("client_id"), redirect_uri=redirect, state=state,
        code_challenge=challenge, created=orgs._now(), approved_at=None, email=None, org_id=None,
        code_hash=None, claimed_at=None, token_hash=None))
    con.commit()
    return "consent", req


def pending(req):
    """(client name, redirect_uri) of a request still waiting for the person, else None."""
    row = db.run(orgs.control_db(), select(_RQ.c.client_id, _RQ.c.redirect_uri)
                 .where(*_live_request(req or ""))).fetchone()
    if row is None:
        return None
    c = client(row[0])
    return (c["name"], row[1]) if c else None


def decide(req, identity, allow, base):
    """The person's answer on the consent page. -> the URL to send the browser to, or None when the
    request is no longer waiting. `identity` is the signed-in (email, org_id) and only matters on allow."""
    con = orgs.control_db()
    row = db.run(con, select(_RQ.c.redirect_uri, _RQ.c.state).where(*_live_request(req or ""))).fetchone()
    if row is None:
        return None
    redirect, state = row
    if not allow:
        db.run(con, delete(_RQ).where(_RQ.c.req_hash == orgs._hash(req)))
        con.commit()
        return _with_query(redirect, {k: v for k, v in (("error", "access_denied"), ("state", state),
                                                        ("iss", base)) if v})
    code = secrets.token_urlsafe(32)
    done = db.run(con, update(_RQ).values(approved_at=orgs._now(), email=identity[0], org_id=identity[1],
                                          code_hash=orgs._hash(code)).where(*_live_request(req)))
    con.commit()
    if done.rowcount != 1:
        return None
    log.info("oauth: %s approved a sign-in for %s", identity[0], who_asks(redirect))
    return _with_query(redirect, {k: v for k, v in (("code", code), ("state", state), ("iss", base)) if v})


def _token_error(code, why):
    return 400, {"error": code, "error_description": why}


def exchange(form, base):
    """(status, body) for the token endpoint. A code works once, within CODE_TTL of the approval, for
    the client, redirect and PKCE verifier it was issued to; a second use revokes the token the first
    one minted."""
    get = lambda k: (form.get(k) or [""])[0]
    if get("grant_type") != "authorization_code":
        return _token_error("unsupported_grant_type", "only authorization_code is supported")
    con = orgs.control_db()
    ch = orgs._hash(get("code"))
    row = db.run(con, select(_RQ.c.client_id, _RQ.c.redirect_uri, _RQ.c.code_challenge, _RQ.c.email,
                             _RQ.c.org_id, _RQ.c.claimed_at, _RQ.c.token_hash, _RQ.c.approved_at)
                 .where(_RQ.c.code_hash == ch)).fetchone() if get("code") else None
    if row is None:
        return _token_error("invalid_grant", "unknown or expired code")
    client_id, redirect, challenge, email, org_id, claimed_at, token_hash, approved_at = row
    if claimed_at:
        if token_hash:
            orgs.revoke(token_hash, con=con)
            con.commit()
            log.warning("oauth: a code was replayed; revoked the token it issued to %s", email)
        return _token_error("invalid_grant", "this code was already used")
    won = db.run(con, update(_RQ).values(claimed_at=orgs._now())
                 .where(_RQ.c.code_hash == ch, _RQ.c.claimed_at.is_(None))).rowcount == 1
    con.commit()
    if not won:
        return _token_error("invalid_grant", "this code was already used")
    verifier = get("code_verifier")
    if approved_at < orgs._now(-CODE_TTL):
        return _token_error("invalid_grant", "the code expired")
    if get("client_id") != client_id or get("redirect_uri") != redirect:
        return _token_error("invalid_grant", "client_id or redirect_uri does not match the authorization")
    if not re.fullmatch(r"[A-Za-z0-9._~-]{43,128}", verifier) \
            or _b64(hashlib.sha256(verifier.encode()).digest()) != challenge:
        return _token_error("invalid_grant", "code_verifier does not match the code_challenge")
    if get("resource") and get("resource").rstrip("/") != mcp_url(base):
        return _token_error("invalid_target", "this server only issues tokens for its MCP server")
    try:
        token = orgs.mint_token(email, org_id, "oauth:" + (client(client_id) or {}).get("name", "MCP client"),
                                con=con, scope=orgs.SCOPE_MCP)
    except ValueError as e:
        log.warning("oauth: mint refused for %s: %s", email, e)
        return _token_error("invalid_grant", "this person can no longer sign in here")
    db.run(con, update(_RQ).values(token_hash=orgs._hash(token)).where(_RQ.c.code_hash == ch))
    con.commit()
    log.info("oauth: issued an MCP token to %s", email)
    return 200, {"access_token": token, "token_type": "Bearer", "scope": orgs.SCOPE_MCP}


def revoke(form):
    """RFC 7009: revokes an MCP token presented to it, and answers 200 whatever it was."""
    token = (form.get("token") or [""])[0]
    status, p = orgs.lookup(token)
    if status == "ok" and p.get("scope") == orgs.SCOPE_MCP:
        orgs.revoke(token)
    return 200, {}


def issue_ticket(email, org_id, session_id, token_hash):
    """A ticket that sends `session_id` to /api/ingest once, as `email`, within TICKET_TTL, while the
    connection `token_hash` that asked for it is still live."""
    if not _SESSION_ID.fullmatch(session_id or ""):
        raise ValueError("session_id must be the chat's session id")
    if not email:
        raise ValueError("an upload ticket needs a signed-in person")
    con = orgs.control_db()
    _prune(con)
    ticket = TICKET_PREFIX + secrets.token_urlsafe(32)
    db.run(con, insert(_TK).values(ticket_hash=orgs._hash(ticket), email=email, org_id=org_id,
                                   session_id=session_id, token_hash=token_hash, created=orgs._now(),
                                   used_at=None))
    con.commit()
    return ticket


def use_ticket(ticket, session_id):
    """(email, org_id) the ticket sends as, spending it, else None: unknown, used, expired or another
    session's ticket all look alike."""
    if not (ticket or "").startswith(TICKET_PREFIX):
        return None
    con = orgs.control_db()
    live = (_TK.c.ticket_hash == orgs._hash(ticket), _TK.c.used_at.is_(None),
            _TK.c.session_id == (session_id or ""), _TK.c.created >= orgs._now(-TICKET_TTL))
    spent = db.run(con, update(_TK).values(used_at=orgs._now())
                   .where(_TK.c.ticket_hash == orgs._hash(ticket), _TK.c.used_at.is_(None))).rowcount == 1
    row = db.run(con, select(_TK.c.email, _TK.c.org_id, _TK.c.token_hash)
                 .where(*live[:1], *live[2:])).fetchone() if spent else None
    if row and orgs.lookup_hash(row[2], con=con) != "ok":
        row = None
    con.commit()
    return (row[0], row[1]) if row else None


def bounce(to):
    """A page on this origin that only navigates on: the browser arrives at /oauth/authorize from
    Claude, cross-site, without the Strict session cookie, and the next hop from here carries it."""
    return ("""<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Connecting to CSA</title>
<noscript><meta http-equiv="refresh" content="0;url=%s"></noscript></head>
<body><p><a href="%s">Continue</a></p>
<script>location.replace(%s);</script></body></html>
""" % (html.escape(to, quote=True), html.escape(to, quote=True), cliauth._js_string(to))).encode()


_STYLE = cliauth.PAGE_TOKENS + """
  * { box-sizing: border-box; }
  body { font: 15px/1.55 var(--sans); background: var(--paper); color: var(--ink); margin: 0;
         padding: 3rem 1.25rem; display: flex; justify-content: center; }
  .card { background: var(--card); border: 1px solid var(--line); border-radius: var(--radius);
          box-shadow: 0 1px 2px #0000000f, 0 8px 24px #00000014; max-width: 30rem; width: 100%;
          padding: 1.75rem 1.85rem 2rem; }
  .eyebrow { font: 600 .72rem/1 var(--sans); text-transform: uppercase; letter-spacing: .08em;
             color: var(--muted); margin: 0 0 .6rem; }
  h1 { font: 600 1.5rem/1.25 var(--serif); margin: 0 0 .4rem; letter-spacing: -.01em; }
  .sub { color: var(--muted); margin: 0 0 1.4rem; }
  h2 { font-size: .8rem; text-transform: uppercase; letter-spacing: .06em; color: var(--muted); margin: 1.1rem 0 .3rem; }
  ul { margin: 0; padding-left: 1.1rem; } li { margin: .25rem 0; }
  .row { display: flex; gap: .6rem; margin-top: 1.6rem; }
  button, a.btn { flex: 1; font: 600 .95rem/1 var(--sans); padding: .8rem 1rem; border-radius: 8px;
                  cursor: pointer; text-align: center; text-decoration: none; }
  #allow, a.btn { background: var(--accent); color: var(--on-accent); border: 1px solid var(--accent); }
  #deny { background: transparent; color: var(--ink); border: 1px solid var(--line); }
  button:focus-visible, a:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
  small { color: var(--muted); display: block; margin-top: 1rem; }
  code { font-family: var(--mono); font-size: .92em; }
  #msg { color: var(--bad); margin-top: 1rem; min-height: 1.2em; }
"""


def _shell(title, inner):
    return ("""<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title>
<style>%s</style></head><body><main class="card">%s</main></body></html>
""" % (html.escape(title), _STYLE, inner)).encode()


def error_page(sentence):
    return _shell("Not connected", '<p class="eyebrow">CSA</p><h1>Not connected</h1><p class="sub">%s</p>'
                  % html.escape(sentence))


def consent_page(req, name, redirect, email, workspace, sso_cfg, archive_days=None):
    """Who is asking, as whom, and what it may do. Without a session, only the way to sign in."""
    app = who_asks(redirect)
    host = urllib.parse.urlsplit(redirect).hostname or ""
    if not email:
        here = "/oauth/consent?" + urllib.parse.urlencode({"req": req})
        how = ('<a class="btn" href="%s">Sign in with %s</a>' % (
            html.escape(cliauth.sso_start_url(here), quote=True), html.escape(sso_cfg.display_name))
            if sso_cfg is not None else
            '<a class="btn" href="/" target="_blank" rel="noopener">Open CSA to sign in</a>')
        how += "" if sso_cfg is not None else "</div><small>Sign in to CSA in the new tab, then come back and reload this page.</small><div>"
        return _shell("Sign in to connect", """<p class="eyebrow">CSA</p><h1>Sign in to connect %s</h1>
<p class="sub">Sign in to CSA first. Then this page asks you to allow it.</p>
<div class="row">%s</div>""" % (html.escape(app), how))
    return _shell("Connect %s to CSA" % app, """<p class="eyebrow">%s</p>
<h1>Connect %s to CSA</h1>
<p class="sub">%s acts as <strong>%s</strong>, whatever email your Claude account uses.</p>
<p>Asking: <strong>%s</strong> at <code>%s</code></p>
<h2>It can, as you</h2>
<ul><li>Search your team's memory</li><li>Flag and read facts</li>
<li>Send chats to your team's memory</li></ul>
<h2>It cannot</h2>
<ul><li>Change workspace settings or act as an admin</li><li>Use the rest of CSA's API</li></ul>
<p>%s</p>
<div class="row"><button id="deny" type="button">Cancel</button><button id="allow" type="button">Allow</button></div>
<p id="msg" role="status"></p>
<small>Not you? Sign out of CSA in this browser and start again. To disconnect later, remove CSA from Claude's connectors, or ask a workspace admin to revoke it from Team.</small>
<script>
const req = %s;
async function answer(allow) {
  document.getElementById('allow').disabled = document.getElementById('deny').disabled = true;
  const r = await fetch('/oauth/approve', {method: 'POST', headers: {'Content-Type': 'application/json'},
                                          body: JSON.stringify({req: req, allow: allow})});
  const j = await r.json().catch(() => ({}));
  if (r.ok && j.redirect) { location.assign(j.redirect); return; }
  document.getElementById('msg').textContent = j.error || 'This request expired. Start again from Claude.';
}
document.getElementById('allow').onclick = () => answer(true);
document.getElementById('deny').onclick = () => answer(false);
</script>""" % (html.escape(" · ".join(x for x in ("CSA", workspace) if x)), html.escape(app), html.escape(app[:1].upper() + app[1:]),
                html.escape(email), html.escape(name), html.escape(host),
                html.escape(cliauth.retention_sentence(archive_days)), cliauth._js_string(req)))
