package main

import (
	"bufio"
	"encoding/json"
	"math/rand"
	"os"
	"slices"
	"strings"
	"testing"
)

func redactBothWays(t *testing.T, p redactPolicy, s string) {
	t.Helper()
	fast, fastLabels := redactReport(p, s)
	redactByLine = false
	slow, slowLabels := redactReport(p, s)
	redactByLine = true
	if fast != slow {
		i := 0
		for i < len(fast) && i < len(slow) && fast[i] == slow[i] {
			i++
		}
		t.Fatalf("line-by-line redaction differs at byte %d:\nline:  %.120q\nwhole: %.120q", i, fast[max(0, i-40):], slow[max(0, i-40):])
	}
	if !slices.Equal(fastLabels, slowLabels) {
		t.Fatalf("labels differ: %v vs %v", fastLabels, slowLabels)
	}
}

// The line-by-line secrets pass is a speedup, never a behaviour change: on every fixture the server
// parity suite uses, and on random soups of the fragments the patterns care about, it must produce
// the same text and the same labels as the whole-text pass.
func TestRedactByLineMatchesWholeText(t *testing.T) {
	var doc struct {
		Cases []redactFixture `json:"cases"`
	}
	b, err := os.ReadFile("../docs/redaction_samples.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &doc); err != nil || len(doc.Cases) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, f := range doc.Cases {
		redactBothWays(t, redactPolicy{Mode: f.Mode, Deny: f.Deny, Allow: f.Allow}, f.Input)
	}

	frags := []string{
		"sk-", "proj_abcdefghijklmnopqrstuvwxyz0123", "AKIAABCDEFGHIJKLMNOP", "ghp_", "Io9yABCD", "github_pat_",
		"xoxb-1234567890-abc", "eyJhbGciOiJI", ".eyJzdWIiOiIx", ".SflKxwRJSMeKKF2QT4", "AIza", strings.Repeat("Q", 35),
		"sk_live_", "rk_test_", strings.Repeat("a1", 12), "dckr_pat_", "npm_", strings.Repeat("Z9", 20), "SG.",
		"hf_", "glpat-", "pypi-AgEI", "123456789:AA", strings.Repeat("x", 33), "https://hooks.slack.com/services/T0/B0/",
		"AccountKey=", strings.Repeat("A", 86) + "==", "postgres://user:", "hunter2@db", "PASSWORD", "Api-Key", "secret",
		"client_secret", "Refresh_Token", "passwd", `\"`, `"`, "'", ":", "=", " ", "\t", "\n", "\\n", "\\u001b[0m",
		"\x1b[31m", "${PW}", "{", "}", ",", "task-", "word", "\\", "\r\n", "@", "/", "_", "-",
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 3000; i++ {
		var sb strings.Builder
		for j := rng.Intn(40); j >= 0; j-- {
			sb.WriteString(frags[rng.Intn(len(frags))])
		}
		redactBothWays(t, redactPolicy{Mode: "secrets"}, sb.String())
		redactBothWays(t, redactPolicy{Mode: "strict", Deny: []string{"word"}, Allow: []string{"hunter2"}}, sb.String())
	}
}

// CSA_REDACT_CORPUS=<file of transcript paths> runs the same check over real transcripts.
func TestRedactByLineMatchesWholeTextOnACorpus(t *testing.T) {
	list := os.Getenv("CSA_REDACT_CORPUS")
	if list == "" {
		t.Skip("set CSA_REDACT_CORPUS to a file listing transcripts")
	}
	f, err := os.Open(list)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		raw, err := os.ReadFile(strings.TrimSpace(sc.Text()))
		if err != nil {
			continue
		}
		redactBothWays(t, redactPolicy{Mode: "secrets"}, string(raw))
		n++
	}
	t.Logf("%d transcripts identical", n)
}
