package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ingestStub answers /api/ingest with `status` and counts the attempts; everything else is 200.
type ingestStub struct {
	mu      sync.Mutex
	posts   int
	lengths []int64
	bodies  [][]byte
	srv     *httptest.Server
}

func newIngestStub(t *testing.T, status int) *ingestStub {
	t.Helper()
	s := &ingestStub{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ingest" {
			fmt.Fprint(w, `{"ok":true}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.posts++
		s.lengths = append(s.lengths, r.ContentLength)
		s.bodies = append(s.bodies, b)
		s.mu.Unlock()
		w.WriteHeader(status)
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *ingestStub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.posts
}

func sweepHome(t *testing.T, server string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Cleanup(func() {
		ownerID, cfID, cfSecret, authToken, watchRoot, redactMode = "", "", "", "", "", ""
		tlsFailed, authFailed = false, false
	})
	writeTestConfig(t, home, server)
	return home
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

func appendTo(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

// The bug that froze a Mac: a transcript the server refused with 413 was re-read and re-sent by every
// SessionStart's sweep, forever. A refusal is now remembered on disk.
func TestSweepRemembersA413(t *testing.T) {
	stub := newIngestStub(t, http.StatusRequestEntityTooLarge)
	home := sweepHome(t, stub.srv.URL)
	p := writeTestTranscript(t, home, "sess-413", `{"message":{"role":"user","content":"hi"}}`)

	runSweep(strings.NewReader(`{}`))
	if stub.count() != 1 {
		t.Fatalf("first sweep posted %d times, want 1", stub.count())
	}
	if _, err := os.Stat(refusedMarkerPath("sess-413")); err != nil {
		t.Fatalf("no refused marker after a 413: %v", err)
	}
	runSweep(strings.NewReader(`{}`))
	appendTo(t, p, `{"message":{"role":"assistant","content":"more"}}`+"\n")
	runSweep(strings.NewReader(`{}`))
	runShip(strings.NewReader(`{"session_id":"sess-413","transcript_path":` + string(mustJSON(t, p)) + `}`))
	if stub.count() != 1 {
		t.Fatalf("a refused transcript was sent again (%d posts): it is at least the refused size", stub.count())
	}

	// A smaller file is a different transcript (rewritten): it may be tried again.
	if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runSweep(strings.NewReader(`{}`))
	if stub.count() != 2 {
		t.Fatalf("a transcript smaller than its refused size was not retried (%d posts)", stub.count())
	}
}

// A transcript that cannot be brought under the cap is refused locally: nothing is posted, and after
// that the file is never opened again at that size.
func TestOversizeTranscriptIsRefusedWithoutAPostAndNotReadAgain(t *testing.T) {
	stub := newIngestStub(t, http.StatusOK)
	home := sweepHome(t, stub.srv.URL)
	defer func(n int64) { ingestLimit = n }(ingestLimit)
	ingestLimit = 4 << 10

	var b strings.Builder
	for i := 0; i < 50; i++ { // prompts are kept whole: this cannot compact under 4 KB
		fmt.Fprintf(&b, `{"message":{"role":"user","content":"prompt %d %s"}}`+"\n", i, strings.Repeat("word ", 40))
	}
	p := writeTestTranscript(t, home, "sess-huge", strings.TrimSuffix(b.String(), "\n"))
	logs := captureLog(t)

	runSweep(strings.NewReader(`{}`))
	if stub.count() != 0 {
		t.Fatalf("posted %d times; an over-cap body must not reach the server", stub.count())
	}
	if _, err := os.Stat(refusedMarkerPath("sess-huge")); err != nil {
		t.Fatalf("no refused marker: %v", err)
	}
	if !strings.Contains(logs.String(), "SKIPPED") {
		t.Fatalf("refusal not logged: %s", logs)
	}

	// Unreadable from here on: a sweep that tried to read it would log a read failure.
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(p, 0o644)
	logs.Reset()
	runSweep(strings.NewReader(`{}`))
	if strings.Contains(logs.String(), "FAILED") || strings.Contains(logs.String(), "SKIPPED") {
		t.Fatalf("the second sweep touched a refused transcript: %s", logs)
	}
}

// Every SessionStart fires a sweep, and several open sessions fire them together. Only one may run.
func TestASecondSweepExitsWhileOneIsRunning(t *testing.T) {
	stub := newIngestStub(t, http.StatusOK)
	home := sweepHome(t, stub.srv.URL)
	writeTestTranscript(t, home, "sess-lock", `{"message":{"role":"user","content":"hi"}}`)

	unlock, ok := lockSweep(sweepLockPath())
	if !ok {
		t.Fatal("could not take a free lock")
	}
	done := make(chan struct{})
	go func() { runSweep(strings.NewReader(`{}`)); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a second sweep waited instead of exiting")
	}
	if stub.count() != 0 {
		t.Fatalf("the second sweep shipped %d session(s) while another held the lock", stub.count())
	}
	unlock()

	runSweep(strings.NewReader(`{}`))
	if stub.count() != 1 {
		t.Fatalf("the lock was not released: %d posts after unlock", stub.count())
	}
}

// A failing server gets a bounded number of attempts, then the sweep ends.
func TestSweepTerminatesWhenTheServerIsDown(t *testing.T) {
	stub := newIngestStub(t, http.StatusServiceUnavailable)
	home := sweepHome(t, stub.srv.URL)
	for i := 0; i < 5; i++ {
		writeTestTranscript(t, home, fmt.Sprintf("sess-down-%d", i), `{"message":{"role":"user","content":"hi"}}`)
	}
	done := make(chan struct{})
	go func() { runSweep(strings.NewReader(`{}`)); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep did not end with the server failing")
	}
	if stub.count() != sweepAttempts {
		t.Fatalf("%d ingest attempts, want %d: one session, bounded retries, then stop", stub.count(), sweepAttempts)
	}
	if _, err := os.Stat(refusedMarkerPath("sess-down-0")); err == nil {
		t.Fatal("a 503 was recorded as a refusal; only a 413 or an uncompactable transcript is")
	}

	// Unreachable rather than failing: same bound.
	stub.srv.Close()
	done = make(chan struct{})
	go func() { runSweep(strings.NewReader(`{}`)); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep did not end with the server unreachable")
	}
}

// bigTranscript writes a synthetic Claude Code transcript of about `mb` MB shaped like the real ones
// that froze the Mac: mostly file dumps, command output, base64 screenshots and toolUseResult copies.
func bigTranscript(t *testing.T, path string, mb int) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	dump := strings.Repeat("func handler(w http.ResponseWriter, r *http.Request) { w.Write(body) }\n", 3000) // ~210 KB
	image := strings.Repeat("iVBORw0KGgoAAAANSUhEUgAA", 20000)                                               // ~480 KB of base64
	ev := func(v map[string]any) {
		if err := enc.Encode(v); err != nil {
			t.Fatal(err)
		}
	}
	ts := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	base := func(i int, uuid string) map[string]any {
		return map[string]any{"uuid": uuid, "timestamp": ts.Add(time.Duration(i) * time.Second).Format(time.RFC3339),
			"cwd": "/Users/dror/Git/naboo", "gitBranch": "main", "sessionId": "big", "version": "2.1.0"}
	}
	for i := 0; ; i++ {
		if fi, _ := f.Stat(); fi.Size() > int64(mb)<<20 {
			break
		}
		u := base(i, fmt.Sprintf("u-%d", i))
		u["type"] = "user"
		u["message"] = map[string]any{"role": "user", "content": fmt.Sprintf("prompt %d: decide whether to ship the retry fix", i)}
		ev(u)

		a := base(i, fmt.Sprintf("a-%d", i))
		a["type"] = "assistant"
		a["message"] = map[string]any{"role": "assistant", "id": fmt.Sprintf("msg_%d", i), "model": "claude-opus-5-5",
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 20},
			"content": []any{
				map[string]any{"type": "thinking", "thinking": fmt.Sprintf("reasoning %d: the sweep must not loop", i)},
				map[string]any{"type": "text", "text": fmt.Sprintf("answer %d", i)},
				map[string]any{"type": "tool_use", "id": fmt.Sprintf("t-%d", i), "name": "Bash",
					"input": map[string]any{"command": "gh pr create --title fix --head fix-" + fmt.Sprint(i), "description": "open the PR"}},
			}}
		ev(a)

		r := base(i, fmt.Sprintf("r-%d", i))
		r["type"] = "user"
		out := fmt.Sprintf("token=ghp_%034d\n", i) + dump + fmt.Sprintf("https://github.com/nabooai/csa/pull/%d\n", 1000+i)
		r["message"] = map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": fmt.Sprintf("t-%d", i), "content": out},
		}}
		r["toolUseResult"] = map[string]any{"stdout": out}
		ev(r)

		if i%5 == 0 {
			img := base(i, fmt.Sprintf("img-%d", i))
			img["type"] = "user"
			img["message"] = map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "data": image}},
				map[string]any{"type": "text", "text": "see the screenshot"}}}
			ev(img)
		}
		if i%7 == 0 { // the same event written twice, as a resumed session does
			ev(u)
		}
		ev(map[string]any{"type": "progress", "timestamp": ts.Format(time.RFC3339), "data": dump[:2000]})
	}
}

// A transcript several times the server's cap ships compacted: one body under the cap, prompts,
// replies, reasoning, tool calls and identifier URLs kept, secrets redacted, the bulk gone.
func TestBigTranscriptShipsCompacted(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a 100 MB transcript")
	}
	stub := newIngestStub(t, http.StatusOK)
	home := sweepHome(t, stub.srv.URL)
	proj := filepath.Join(home, ".claude", "projects", "-Users-dror-Git-naboo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(proj, "sess-big.jsonl")
	bigTranscript(t, p, 100)
	fi, _ := os.Stat(p)
	logs := captureLog(t)

	runSweep(strings.NewReader(`{}`))
	if stub.count() != 1 {
		t.Fatalf("%d posts, want 1. Log:\n%s", stub.count(), logs)
	}
	if n := stub.lengths[0]; n <= 0 || n > maxIngestBytes {
		t.Fatalf("Content-Length %d; want a known length under %d", n, maxIngestBytes)
	}
	var body map[string]string
	if err := json.Unmarshal(stub.bodies[0], &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	content := body["content"]
	t.Logf("%.1f MB transcript -> %.1f MB body (%.0fx)", float64(fi.Size())/(1<<20),
		float64(len(stub.bodies[0]))/(1<<20), float64(fi.Size())/float64(len(stub.bodies[0])))
	if body["session_id"] != "sess-big" || body["redaction_mode"] != "secrets" {
		t.Fatalf("envelope: %v %v", body["session_id"], body["redaction_mode"])
	}
	lines := strings.Split(strings.TrimSpace(content), "\n")
	users := map[string]bool{}
	for _, l := range lines {
		var ev map[string]any
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatalf("a compacted line is not JSON: %v: %.200s", err, l)
		}
		if _, ok := ev["toolUseResult"]; ok {
			t.Fatal("toolUseResult (a second copy of every result) survived")
		}
		if m, ok := ev["message"].(map[string]any); ok {
			if s, ok := m["content"].(string); ok {
				if users[s] {
					t.Fatalf("a repeated event survived: %q", s)
				}
				users[s] = true
			}
		}
	}
	for _, want := range []string{
		`prompt 0: decide whether to ship the retry fix`, `prompt 40: decide`,
		`answer 40`, `reasoning 40: the sweep must not loop`,
		`gh pr create --title fix --head fix-40`, `"name":"Bash"`,
		`https://github.com/nabooai/csa/pull/1040`, // past the result cap: pinned
		`"type":"image"`, `see the screenshot`,
		`"cwd":"/Users/dror/Git/naboo"`, `"gitBranch":"main"`, `"output_tokens":20`,
		`"timestamp":"2026-12-01T09:00:40Z"`,
	} {
		if !strings.Contains(content, want) {
			t.Errorf("compacted content lost %s", want)
		}
	}
	for _, gone := range []string{"iVBORw0KGgoAAAANSUhEUgAA", "ghp_0000"} {
		if strings.Contains(content, gone) {
			t.Errorf("compacted content still carries %q", gone)
		}
	}
	if !strings.Contains(content, "[REDACTED:github_token]") {
		t.Error("the token at the head of a kept tool result was not redacted")
	}
	if !strings.Contains(logs.String(), "compacted") {
		t.Errorf("compaction not logged:\n%s", logs)
	}
}

// Redaction runs after the cap, so the cap must never leave a fragment of a token behind.
func TestCapNeverEndsInsideAToken(t *testing.T) {
	key := "sk-" + strings.Repeat("A", 40)
	s := strings.Repeat("x ", 1990) + key + " tail"
	for n := 3980; n < 4030; n++ {
		got := capString(s, n)
		if strings.Contains(got, "sk-") && !strings.Contains(got, key) {
			t.Fatalf("cap %d kept part of a token: ...%q", n, got[len(got)-80:])
		}
	}
	if got := capString(strings.Repeat("B", 9000), 4000); strings.Contains(got, "B") {
		t.Fatalf("an unbroken blob was cut mid-run: %.40q", got)
	}
}

// A private key split across two events has no BEGIN..END on either line.
func TestSplitPrivateKeyIsRedacted(t *testing.T) {
	p := redactPolicy{Mode: "secrets"}
	head := `{"text":"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA7s0\nmore","next":"kept"}`
	tail := `{"text":"Zm9vYmFy\n-----END RSA PRIVATE KEY-----\nafter"}`
	for _, line := range []string{head, tail} {
		got := redactLine(p, line)
		if strings.Contains(got, "MIIEow") || strings.Contains(got, "Zm9vYmFy") {
			t.Fatalf("key material survived: %s", got)
		}
		if !json.Valid([]byte(got)) {
			t.Fatalf("redaction broke the line: %s", got)
		}
	}
	if !strings.Contains(redactLine(p, head), `"next":"kept"`) {
		t.Fatal("redaction ran past the end of the key's string")
	}
}
