package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// coworkHome points HOME (and so os.UserConfigDir) at a temp dir and returns the Cowork root in it.
func coworkHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("AppData", filepath.Join(home, "AppData"))
	t.Cleanup(func() {
		ownerID, cfID, cfSecret, authToken, watchRoot, redactMode = "", "", "", "", "", ""
	})
	return coworkRoot()
}

// writeCoworkSession lays out one Cowork session the way Claude Desktop does and returns its
// transcript. An empty account writes no .claude.json.
func writeCoworkSession(t *testing.T, sessionDir, sid, account string, age time.Duration) string {
	t.Helper()
	proj := filepath.Join(sessionDir, ".claude", "projects", "-sessions-calm-quiet-otter")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	if account != "" {
		conf := `{"oauthAccount":{"emailAddress":"` + account + `"}}`
		if err := os.WriteFile(filepath.Join(sessionDir, ".claude", ".claude.json"), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(proj, sid+".jsonl")
	if err := os.WriteFile(p, []byte(`{"cwd":"/sessions/calm-quiet-otter","message":{"role":"user","content":"draft the memo"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	os.Chtimes(p, when, when)
	return p
}

func TestCoworkSessionsFindsTranscriptsAndTheirAccounts(t *testing.T) {
	root := coworkHome(t)
	org := filepath.Join(root, "acct-1", "org-1")
	work := writeCoworkSession(t, filepath.Join(org, "local_a"), "sid-work", "me@work.com", time.Hour)
	dispatch := writeCoworkSession(t, filepath.Join(org, "agent", "local_ditto_org-1"), "sid-dispatch", "me@work.com", time.Hour)
	writeCoworkSession(t, filepath.Join(root, "acct-2", "org-2", "local_b"), "sid-home", "me@home.com", time.Hour)
	writeCoworkSession(t, filepath.Join(org, "local_c"), "sid-anon", "", time.Hour)
	sub := filepath.Join(filepath.Dir(work), "sid-work", "subagents", "agent-1.jsonl")
	os.MkdirAll(filepath.Dir(sub), 0o700)
	os.WriteFile(sub, []byte("{}\n"), 0o600)
	// Not transcripts: the audit log, and anything in the user's own files, even if it looks like one.
	os.WriteFile(filepath.Join(org, "local_a", "audit.jsonl"), []byte("{}\n"), 0o600)
	writeCoworkSession(t, filepath.Join(org, "local_a", "outputs"), "sid-in-outputs", "me@work.com", time.Hour)
	writeCoworkSession(t, filepath.Join(org, "local_a", "uploads"), "sid-in-uploads", "me@work.com", time.Hour)

	got := coworkSessions(root)
	want := map[string]string{"sid-work": "me@work.com", "sid-dispatch": "me@work.com", "agent-1": "me@work.com",
		"sid-home": "me@home.com", "sid-anon": ""}
	if len(got) != len(want) {
		t.Fatalf("found %v, want the ids of %v", got, want)
	}
	for sid, account := range want {
		if s, ok := got[sid]; !ok || s.account != account {
			t.Errorf("%s: got %+v, want account %q", sid, s, account)
		}
	}
	if got["sid-work"].path != work || got["sid-dispatch"].path != dispatch {
		t.Errorf("paths: %+v", got)
	}

	accounts, counts := coworkAccountCounts(got)
	if !slices.Equal(accounts, []string{"me@home.com", "me@work.com"}) || counts["me@work.com"] != 3 || counts["me@home.com"] != 1 {
		t.Errorf("accounts %v counts %v", accounts, counts)
	}
}

func TestCoworkDueShipsOnlyChosenSettledSessions(t *testing.T) {
	now := time.Now()
	since := now.Add(-48 * time.Hour)
	all := map[string]coworkSession{
		"newer":  {"/x/newer.jsonl", now.Add(-time.Hour), "me@work.com"},
		"older":  {"/x/older.jsonl", now.Add(-2 * time.Hour), "me@work.com"},
		"live":   {"/x/live.jsonl", now.Add(-time.Minute), "me@work.com"},
		"before": {"/x/before.jsonl", now.Add(-72 * time.Hour), "me@work.com"},
		"home":   {"/x/home.jsonl", now.Add(-time.Hour), "me@home.com"},
		"anon":   {"/x/anon.jsonl", now.Add(-time.Hour), ""},
	}
	if got := coworkDue(now, all, []string{"me@work.com"}, since); !slices.Equal(got, []string{"older", "newer"}) {
		t.Errorf("due = %v", got)
	}
	if got := coworkDue(now, all, []string{"me@work.com"}, time.Time{}); !slices.Equal(got, []string{"before", "older", "newer"}) {
		t.Errorf("no floor: due = %v", got)
	}
	if got := coworkDue(now, all, nil, time.Time{}); len(got) != 0 {
		t.Errorf("nothing chosen still shipped %v", got)
	}
}

func TestParseAccountSelection(t *testing.T) {
	listed := []string{"a@x.com", "b@x.com", "c@x.com"}
	current := []string{"b@x.com"}
	cases := map[string][]string{
		"":      current,
		"none":  nil,
		"all":   listed,
		"3 1":   {"c@x.com", "a@x.com"},
		"2,2,9": {"b@x.com"},
		"nope":  current,
	}
	for resp, want := range cases {
		if got := parseAccountSelection(resp, listed, current); !slices.Equal(got, want) {
			t.Errorf("%q: got %v, want %v", resp, got, want)
		}
	}
}

func TestCoworkShipSendsOnlyThePickedAccount(t *testing.T) {
	root := coworkHome(t)
	f := newFleetServer(t, clientConfig{})
	cfg := &config{Server: f.srv.URL, Identity: "me@work.com", CoworkAccounts: []string{"me@work.com"},
		Consent: &consentRecord{PolicyVersion: requiredPolicyVersion, AcceptedAt: time.Now().Format(time.RFC3339),
			Method: "flag:--yes", IdentityAtConsent: "me@work.com"}}
	if err := saveConfig(configPath(), cfg); err != nil {
		t.Fatal(err)
	}
	work := writeCoworkSession(t, filepath.Join(root, "a1", "o1", "local_a"), "sid-work", "me@work.com", time.Hour)
	writeCoworkSession(t, filepath.Join(root, "a2", "o2", "local_b"), "sid-home", "me@home.com", time.Hour)
	writeCoworkSession(t, filepath.Join(root, "a1", "o1", "local_c"), "sid-live", "me@work.com", time.Minute)

	runCoworkShip()
	if got := f.got(); !slices.Equal(got, []string{"sid-work"}) {
		t.Fatalf("shipped %v, want only the picked account's settled session", got)
	}
	runCoworkShip()
	if got := f.got(); len(got) != 1 {
		t.Fatalf("an unchanged session shipped again: %v", got)
	}
	os.WriteFile(work, []byte(`{"message":{"role":"user","content":"draft the memo"}}`+"\n"+`{"message":{"role":"assistant","content":"done"}}`+"\n"), 0o600)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(work, old, old)
	runCoworkShip()
	if got := f.got(); !slices.Equal(got, []string{"sid-work", "sid-work"}) {
		t.Fatalf("a grown session did not ship again: %v", got)
	}

	cfg.CoworkAccounts = nil
	saveConfig(configPath(), cfg)
	os.WriteFile(work, []byte(strings.Repeat("{}\n", 50)), 0o600)
	os.Chtimes(work, old, old)
	runCoworkShip()
	if got := f.got(); len(got) != 2 {
		t.Fatalf("shipped with no account picked: %v", got)
	}
}

func TestScheduleCoworkWritesAndRemovesTheAgent(t *testing.T) {
	coworkHome(t)
	launchctlCalls = nil
	if err := scheduleCowork(true); err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	b, err := os.ReadFile(coworkPlistPath(home))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<string>" + coworkLabel + "</string>", "<string>ship</string><string>--cowork</string>",
		"<key>StartInterval</key><integer>600</integer>", shipLogPath()} {
		if !strings.Contains(string(b), want) {
			t.Errorf("plist lacks %q:\n%s", want, b)
		}
	}
	if plutil, err := exec.LookPath("plutil"); err == nil {
		if out, err := exec.Command(plutil, "-lint", coworkPlistPath(home)).CombinedOutput(); err != nil {
			t.Fatalf("launchd would refuse the plist: %s", out)
		}
	}
	if !coworkScheduled() {
		t.Fatal("not scheduled after install")
	}
	if len(csaAgents(home)) != 0 {
		t.Fatal("the Cowork job reads as a login watcher, so setup would retire it")
	}
	if err := scheduleCowork(false); err != nil || coworkScheduled() {
		t.Fatalf("remove: err=%v scheduled=%v", err, coworkScheduled())
	}
	if !slices.ContainsFunc(launchctlCalls, func(c string) bool { return strings.HasPrefix(c, "bootstrap ") }) ||
		!strings.HasSuffix(launchctlCalls[len(launchctlCalls)-1], "/"+coworkLabel) {
		t.Errorf("launchctl calls %v", launchctlCalls)
	}
}

func TestDoctorCoworkSection(t *testing.T) {
	coworkHome(t)
	all := map[string]coworkSession{"s1": {"/x/s1.jsonl", time.Now(), "me@work.com"}, "s2": {"/x/s2.jsonl", time.Now(), "me@home.com"}}
	sec := doctorCoworkSection(&config{CoworkAccounts: []string{"me@work.com"}}, all, true)
	var lines []string
	for _, r := range sec.results {
		lines = append(lines, r.line)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"me@work.com: 1 session, ships", "me@home.com: 1 session, stays here", "launchd " + coworkLabel} {
		if !strings.Contains(joined, want) {
			t.Errorf("doctor lacks %q:\n%s", want, joined)
		}
	}
	if sec := doctorCoworkSection(&config{}, nil, false); len(sec.results) != 1 || sec.results[0].level != dInfo {
		t.Errorf("no sessions: %+v", sec.results)
	}
	writeOnly([]string{"*my-repo*"})
	held := doctorCoworkSection(&config{CoworkAccounts: []string{"me@work.com"}}, all, true)
	if r := held.results[1]; r.level != dWarn || !strings.Contains(r.line, "kept here by ~/.csa/only") {
		t.Errorf("a picked account the allowlist holds back reads as fine: %+v", held.results)
	}
}

func TestCoworkAccountsAfterSetup(t *testing.T) {
	prev := &config{Identity: "me@work.com", CoworkAccounts: []string{"me@work.com"}}
	if got := coworkAccountsAfterSetup(prev, "me@work.com", nil); !slices.Equal(got, []string{"me@work.com"}) {
		t.Errorf("a re-run with nothing to ask dropped the choice: %v", got)
	}
	if got := coworkAccountsAfterSetup(prev, "someone@else.com", nil); len(got) != 0 {
		t.Errorf("a new identity inherited another person's pick: %v", got)
	}
	var offered []string
	got := coworkAccountsAfterSetup(prev, "me@work.com", func(cur []string) []string {
		offered = cur
		return []string{"me@home.com"}
	})
	if !slices.Equal(offered, []string{"me@work.com"}) || !slices.Equal(got, []string{"me@home.com"}) {
		t.Errorf("offered %v, got %v", offered, got)
	}
}

// coworkConfig writes a consented config for me@work.com that picked me@work.com, then lets edit
// change it before saving.
func coworkConfig(t *testing.T, server string, edit func(*config)) {
	t.Helper()
	cfg := &config{Server: server, Identity: "me@work.com", CoworkAccounts: []string{"me@work.com"},
		Consent: &consentRecord{PolicyVersion: requiredPolicyVersion, AcceptedAt: time.Now().Format(time.RFC3339),
			Method: "flag:--yes", IdentityAtConsent: "me@work.com"}}
	if edit != nil {
		edit(cfg)
	}
	if err := saveConfig(configPath(), cfg); err != nil {
		t.Fatal(err)
	}
}

func TestCoworkShipHonoursTheHistoryChoice(t *testing.T) {
	root := coworkHome(t)
	f := newFleetServer(t, clientConfig{})
	coworkConfig(t, f.srv.URL, func(c *config) { c.SweepFrom = time.Now().Add(-24 * time.Hour).Format(time.RFC3339) })
	writeCoworkSession(t, filepath.Join(root, "a", "o", "local_old"), "sid-old", "me@work.com", 72*time.Hour)
	writeCoworkSession(t, filepath.Join(root, "a", "o", "local_new"), "sid-new", "me@work.com", time.Hour)
	runCoworkShip()
	if got := f.got(); !slices.Equal(got, []string{"sid-new"}) {
		t.Fatalf("shipped %v: history from before setup must stay here", got)
	}
}

func TestCoworkShipPausesWhenTheServerKeepsMoreThanAgreed(t *testing.T) {
	root := coworkHome(t)
	f := newFleetServer(t, clientConfig{ArchiveDays: 30})
	coworkConfig(t, f.srv.URL, nil)
	writeCoworkSession(t, filepath.Join(root, "a", "o", "local_a"), "sid-a", "me@work.com", time.Hour)
	runCoworkShip()
	if got := f.got(); len(got) != 0 {
		t.Fatalf("shipped %v under a retention window nobody agreed to", got)
	}
	if cfg, _ := loadConfig(configPath()); cfg.ServerArchiveDays != 30 {
		t.Fatalf("the job did not learn the server's window: %d", cfg.ServerArchiveDays)
	}
	f.mu.Lock()
	f.config.ArchiveDays = 0
	f.mu.Unlock()
	runCoworkShip()
	if got := f.got(); !slices.Equal(got, []string{"sid-a"}) {
		t.Fatalf("lowering retention did not resume Cowork shipping: %v", got)
	}
}

func TestCoworkShipStopsAtTheFirstServerFailure(t *testing.T) {
	root := coworkHome(t)
	var mu sync.Mutex
	ingests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ingest" {
			mu.Lock()
			ingests++
			mu.Unlock()
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	coworkConfig(t, srv.URL, nil)
	for _, sid := range []string{"s1", "s2", "s3"} {
		writeCoworkSession(t, filepath.Join(root, "a", "o", "local_"+sid), sid, "me@work.com", time.Hour)
	}
	runCoworkShip()
	if ingests != 1 {
		t.Fatalf("%d POSTs to a server that is down, want 1: every 10 minutes that is the dead-server CPU burn", ingests)
	}
}

func TestCoworkShipKeepsWhatTheAllowlistHolds(t *testing.T) {
	root := coworkHome(t)
	f := newFleetServer(t, clientConfig{})
	coworkConfig(t, f.srv.URL, nil)
	writeCoworkSession(t, filepath.Join(root, "a", "o", "local_a"), "sid-a", "me@work.com", time.Hour)
	if err := writeOnly([]string{"*my-repo*"}); err != nil {
		t.Fatal(err)
	}
	runCoworkShip()
	if got := f.got(); len(got) != 0 {
		t.Fatalf("shipped %v past ~/.csa/only", got)
	}
	if held := coworkHeld(coworkSessions(root)); held["me@work.com"] != 1 {
		t.Fatalf("the hold is not reported: %v", held)
	}
}

// The job runs under launchd, which waits for nothing: if main() handed `ship --cowork` to the
// detached hook path, the binary would exit before the POST and the session would ship as a hook.
func TestShipCoworkBinaryShipsInTheForeground(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	root := coworkHome(t)
	home, _ := os.UserHomeDir()
	bin := filepath.Join(t.TempDir(), "csa-client")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	f := newFleetServer(t, clientConfig{})
	coworkConfig(t, f.srv.URL, nil)
	writeCoworkSession(t, filepath.Join(root, "a", "o", "local_a"), "sid-a", "me@work.com", time.Hour)
	cmd := exec.Command(bin, "ship", "--cowork")
	cmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ship --cowork: %v\n%s", err, out)
	}
	if got := f.got(); !slices.Equal(got, []string{"sid-a"}) {
		t.Fatalf("shipped %v by the time the binary exited", got)
	}
}
