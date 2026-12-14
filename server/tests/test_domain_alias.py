"""A Workspace that renamed its domain: the old domain is an alias, and its addresses are the same people."""
import pytest

from analyzer import cliauth, orgs, store


@pytest.fixture()
def con(monkeypatch, tmp_path):
    monkeypatch.chdir(tmp_path)
    c = orgs.control_db(":memory:")
    orgs.create_org("Acme", org_id="acme", domain="acme.io", con=c)
    yield c
    c.close()


def test_fold_email():
    assert orgs.fold_email("Sam@Acme-Old.com", "acme.io", "acme-old.com") == "Sam@acme.io"
    assert orgs.fold_email("sam@elsewhere.com", "acme.io", "acme-old.com") == "sam@elsewhere.com"
    assert orgs.fold_email("sam@acme-old.com.evil.com", "acme.io", "acme-old.com") == "sam@acme-old.com.evil.com"
    assert orgs.fold_email("sam@acme-old.com", None, "acme-old.com") == "sam@acme-old.com"
    assert orgs.fold_email("no-at-sign", "acme.io", "acme-old.com") == "no-at-sign"


def test_a_token_minted_before_the_alias_speaks_as_the_new_domain(con):
    token = orgs.mint_token("sam@acme-old.com", "acme", hostname="laptop", con=con)
    assert orgs.lookup(token, con=con)[1]["email"] == "sam@acme-old.com"
    orgs.add_domain_alias("acme", "acme-old.com", con=con)
    assert orgs.lookup(token, con=con)[1]["email"] == "sam@acme.io"


def test_a_new_mint_stores_the_folded_address_and_inherits_the_role(con):
    orgs.add_domain_alias("acme", "acme-old.com", con=con)
    orgs.mint_token("sam@acme.io", "acme", con=con, role="admin")
    orgs.mint_token("sam@acme-old.com", "acme", hostname="laptop", con=con, verified=True)
    assert [(t["email"], t["role"]) for t in orgs.list_tokens("acme", con=con)] == \
        [("sam@acme.io", "admin"), ("sam@acme.io", "admin")]


def test_an_alias_claim_lands_in_the_org_and_nothing_else_does(con):
    orgs.add_domain_alias("acme", "acme-old.com", con=con)
    assert orgs.org_for_identity("sam@acme-old.com", "acme-old.com", con=con) == "acme"
    assert orgs.org_for_identity("sam@acme-old.com", None, con=con) is None
    assert orgs.org_for_identity("sam@acme-old.com", "attacker.com", con=con) is None


def test_the_sso_gate_returns_the_folded_address(con, monkeypatch):
    orgs.add_domain_alias("acme", "acme-old.com", con=con)
    monkeypatch.setattr(orgs, "control_db", lambda path=None: con)
    assert cliauth.mint_gate(("sam@acme-old.com", "acme-old.com"), "", "") == ("sam@acme.io", "acme", None)


def test_an_invite_names_either_address(con):
    orgs.add_domain_alias("acme", "acme-old.com", con=con)
    _, token = orgs.create_invite("acme", "kim@acme-old.com", "sam@acme.io", con=con)
    assert orgs.redeem_invite(token, "kim@acme.io", con=con) == "acme"


def test_set_role_finds_the_person_by_either_address(con):
    orgs.add_domain_alias("acme", "acme-old.com", con=con)
    orgs.mint_token("sam@acme.io", "acme", hostname="laptop", con=con, role="admin")
    orgs.mint_token("kim@acme.io", "acme", hostname="laptop", con=con)
    assert orgs.set_role("kim@acme-old.com", "acme", "admin", con=con) == 1


def test_alias_refusals(con):
    orgs.create_org("Other", org_id="other", domain="other.com", con=con)
    orgs.add_domain_alias("other", "shared-old.com", con=con)
    with pytest.raises(ValueError, match="already the org's domain"):
        orgs.add_domain_alias("acme", "acme.io", con=con)
    with pytest.raises(ValueError, match="already bound to org"):
        orgs.add_domain_alias("acme", "other.com", con=con)
    with pytest.raises(ValueError, match="already an alias"):
        orgs.add_domain_alias("acme", "shared-old.com", con=con)
    with pytest.raises(ValueError, match="already an alias"):
        orgs.set_domain("acme", "shared-old.com", con=con)
    with pytest.raises(ValueError, match="not a domain"):
        orgs.add_domain_alias("acme", "not a domain", con=con)


def test_merge_domain_rewrites_identity_but_not_prose(con, tmp_path):
    corpus = store.sqlite_db(str(tmp_path / "analyzer.db"))
    corpus.execute("INSERT INTO sessions(session_id, user, shipped_by, summary) "
                   "VALUES ('s1', 'sam@acme-old.com', 'bot@acme-old.com', 'mailed sam@acme-old.com')")
    corpus.execute("INSERT INTO sessions(session_id, user) VALUES ('s2', 'zed@elsewhere.com')")
    corpus.execute("INSERT INTO facts(ref, claim, author) VALUES ('r1', 'sam@acme-old.com owns it', 'sam@acme-old.com')")
    corpus.execute("INSERT INTO tel.queries(asked_by, query_text) VALUES ('sam@acme-old.com', 'q')")
    corpus.execute("INSERT INTO tenant_config(id, relay_accounts) VALUES (1, 'bot@acme-old.com,x@y.com')")
    corpus.execute("INSERT INTO entities(id, type, name) VALUES ('sam@acme-old.com', 'person', 'Sam'), "
                   "('sam@acme.io', 'person', 'Sam'), ('kim@acme-old.com', 'person', 'Kim')")
    corpus.execute("INSERT INTO mentions(session_id, entity_id) VALUES ('s1', 'sam@acme-old.com')")
    corpus.commit()
    orgs.mint_token("sam@acme-old.com", "acme", hostname="laptop", con=con)

    dry = orgs.merge_domain("acme", "acme-old.com", dry_run=True, con=con, corpus=corpus)
    assert dry["sessions.user"] == 1 and dry["user_tokens.email"] == 1 and dry["entities.person_merged"] == 1
    assert orgs.domain_aliases("acme", con=con) == [], "a dry run writes nothing"

    got = orgs.merge_domain("acme", "acme-old.com", con=con, corpus=corpus)
    assert got == dry
    assert corpus.execute("SELECT session_id, user, shipped_by, summary FROM sessions ORDER BY 1").fetchall() == [
        ("s1", "sam@acme.io", "bot@acme.io", "mailed sam@acme-old.com"), ("s2", "zed@elsewhere.com", None, None)]
    assert corpus.execute("SELECT claim, author FROM facts").fetchall() == [("sam@acme-old.com owns it", "sam@acme.io")]
    assert corpus.execute("SELECT asked_by FROM tel.queries").fetchall() == [("sam@acme.io",)]
    assert corpus.execute("SELECT relay_accounts FROM tenant_config").fetchone() == ("bot@acme.io,x@y.com",)
    assert corpus.execute("SELECT id FROM entities ORDER BY 1").fetchall() == [("kim@acme-old.com",), ("sam@acme.io",)]
    assert corpus.execute("SELECT entity_id FROM mentions").fetchall() == [("sam@acme.io",)]
    assert [t["email"] for t in orgs.list_tokens("acme", con=con)] == ["sam@acme.io"]
    assert orgs.domain_aliases("acme", con=con) == ["acme-old.com"]
    assert set(orgs.merge_domain("acme", "acme-old.com", con=con, corpus=corpus).values()) == {0}, "idempotent"


def test_a_session_queued_before_the_alias_drains_under_the_new_address(con, monkeypatch):
    from analyzer import queue
    monkeypatch.setattr(orgs, "control_db", lambda path=None: con)
    queue.queue_pending({"session_id": "s1", "project": "p", "user": "sam@acme-old.com",
                         "on_behalf_of": "kim@acme-old.com"}, org_id="acme")
    orgs.add_domain_alias("acme", "acme-old.com", con=con)
    seen = []
    queue.drain_once(lambda sess: {}, lambda sess, data: seen.append((sess["user"], sess["on_behalf_of"])),
                     org_id="acme")
    assert seen == [("sam@acme.io", "kim@acme.io")]
