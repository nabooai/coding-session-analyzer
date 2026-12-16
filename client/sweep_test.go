package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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
		tlsFailed.Store(false)
		authFailed.Store(false)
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
	if stub.count() != 2 { // the whole body, then one compacted try
		t.Fatalf("first sweep posted %d times, want 2", stub.count())
	}
	if _, err := os.Stat(refusedMarkerPath("sess-413")); err != nil {
		t.Fatalf("no refused marker after a 413: %v", err)
	}
	runSweep(strings.NewReader(`{}`))
	appendTo(t, p, `{"message":{"role":"assistant","content":"more"}}`+"\n")
	runSweep(strings.NewReader(`{}`))
	runShip(strings.NewReader(`{"session_id":"sess-413","transcript_path":` + string(mustJSON(t, p)) + `}`))
	if stub.count() != 2 {
		t.Fatalf("a refused transcript was sent again (%d posts): it is at least the refused size", stub.count())
	}

	// A smaller file is a different transcript (rewritten): it may be tried again.
	if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runSweep(strings.NewReader(`{}`))
	if stub.count() != 4 {
		t.Fatalf("a transcript smaller than its refused size was not retried (%d posts)", stub.count())
	}

	// A refusal expires, so a raised server limit gets the transcript after all.
	old := time.Now().Add(-refusedTTL - time.Hour)
	if err := os.Chtimes(refusedMarkerPath("sess-413"), old, old); err != nil {
		t.Fatal(err)
	}
	runSweep(strings.NewReader(`{}`))
	if stub.count() != 6 {
		t.Fatalf("an expired refusal was not retried (%d posts)", stub.count())
	}
}

// A 413 below our own cap (a proxy, a server with a lower limit) gets one compacted try before any
// refusal: compaction usually fits.
func TestA413OnTheWholeBodyGetsACompactedTry(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ingest" {
			fmt.Fprint(w, `{"ok":true}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		sizes = append(sizes, len(b))
		mu.Unlock()
		if len(b) > 8<<10 { // a proxy with an 8 KB limit
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	home := sweepHome(t, srv.URL)
	var b strings.Builder
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&b, `{"uuid":"r%d","message":{"role":"user","content":[{"type":"tool_result","content":"%s"}]}}`+"\n", i, strings.Repeat("output ", 1000))
	}
	b.WriteString(`{"message":{"role":"user","content":"keep me"}}`)
	writeTestTranscript(t, home, "sess-proxy", b.String())
	defer func(n int) { compactTiers[0].result = n }(compactTiers[0].result)
	compactTiers[0].result = 100

	runSweep(strings.NewReader(`{}`))
	mu.Lock()
	defer mu.Unlock()
	if len(sizes) != 2 || sizes[1] > 8<<10 {
		t.Fatalf("posts of %v bytes; want the whole body refused, then one compacted body under 8 KB", sizes)
	}
	if _, err := os.Stat(refusedMarkerPath("sess-proxy")); err == nil {
		t.Fatal("refused although the compacted body was accepted")
	}
	if _, err := os.Stat(shippedMarkerPath("sess-proxy")); err != nil {
		t.Fatal("no shipped marker after the compacted body was accepted")
	}
}

// SessionEnd ships are bounded too: with both slots held, another waits, then leaves the session to
// the next sweep instead of piling up.
func TestShipsRunTwoAtATime(t *testing.T) {
	stub := newIngestStub(t, http.StatusOK)
	home := sweepHome(t, stub.srv.URL)
	p := writeTestTranscript(t, home, "sess-end", `{"message":{"role":"user","content":"hi"}}`)
	var unlocks []func()
	for _, sp := range shipSlotPaths() {
		u, ok := lockSweep(sp)
		if !ok {
			t.Fatal("slot busy in a fresh home")
		}
		unlocks = append(unlocks, u)
	}
	defer func(d time.Duration) { shipSlotWait = d }(shipSlotWait)
	shipSlotWait = 100 * time.Millisecond
	ev := `{"session_id":"sess-end","transcript_path":` + string(mustJSON(t, p)) + `}`
	runShip(strings.NewReader(ev))
	if stub.count() != 0 {
		t.Fatalf("a third concurrent ship ran (%d posts)", stub.count())
	}
	unlocks[1]()
	runShip(strings.NewReader(ev))
	if stub.count() != 1 {
		t.Fatalf("a ship with a free slot did not run (%d posts)", stub.count())
	}
	unlocks[0]()
}

// A full disk is this machine's problem: no refusal is recorded, and the sweep stops at the first
// failure instead of compacting every big transcript to fail the same way.
func TestADiskFailureStopsTheSweepAndRefusesNothing(t *testing.T) {
	stub := newIngestStub(t, http.StatusOK)
	home := sweepHome(t, stub.srv.URL)
	defer func(n int64) { ingestLimit = n }(ingestLimit)
	ingestLimit = 1 << 10
	for i := 0; i < 4; i++ {
		writeTestTranscript(t, home, fmt.Sprintf("sess-disk-%d", i), strings.Repeat(`{"message":{"role":"user","content":"x"}}`+"\n", 60))
	}
	csa := filepath.Join(home, ".csa")
	if err := os.Chmod(csa, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(csa, 0o700)
	t.Setenv("TMPDIR", filepath.Join(home, "no-such-dir"))
	defer func() { localFailed.Store(false) }()
	logs := captureLog(t)
	runSweep(strings.NewReader(`{}`))
	if n := strings.Count(logs.String(), "this machine's disk"); n < 1 || n > sweepWorkers {
		t.Fatalf("%d disk failures logged, want 1..%d (stop at the first, in-flight uploads aside):\n%s", n, sweepWorkers, logs)
	}
	if stub.count() != 0 {
		t.Fatalf("%d posts", stub.count())
	}
	for i := 0; i < 4; i++ {
		if _, err := os.Stat(refusedMarkerPath(fmt.Sprintf("sess-disk-%d", i))); err == nil {
			t.Fatal("a disk failure was recorded as a refusal")
		}
	}
}

// Code is full of <, > and &. json.Marshal writes each as six bytes; the body must not.
func TestBodiesAreNotHTMLEscaped(t *testing.T) {
	body, err := wholeBody(writeTestTranscript(t, t.TempDir(), "s", `{"message":{"role":"user","content":"if a < b && c > d {}"}}`),
		"s", "o", "secrets", redactPolicy{Mode: "secrets"})
	if err != nil || body == nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(`\u003c`)) || bytes.Contains(body, []byte(`\u0026`)) {
		t.Fatalf("HTML-escaped body: %s", body)
	}
}

// One line of millions of tiny objects, or an input that is one long array of numbers, has no string
// for a cap to cut; both are bounded on their own.
func TestPathologicalStructureIsBounded(t *testing.T) {
	c := newCompactor(compactTiers[0])
	nums := make([]string, 5000)
	for i := range nums {
		nums[i] = fmt.Sprint(i)
	}
	ev, ok := c.event([]byte(`{"message":{"role":"assistant","content":[{"type":"tool_use","name":"X","input":{"v":[` + strings.Join(nums, ",") + `]}}]}}`))
	if !ok || len(ev) > 4000 || !bytes.Contains(ev, []byte("more items cut")) {
		t.Fatalf("array not capped (%d bytes): %.200s", len(ev), ev)
	}
	if !json.Valid(ev) {
		t.Fatalf("capped array is not JSON: %.200s", ev)
	}

	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	blocks := strings.Repeat(`{"type":"text","text":"a"},`, maxLineObjects+10)
	line := `{"message":{"role":"user","content":[` + strings.TrimSuffix(blocks, ",") + `]}}` + "\n" + `{"message":{"role":"user","content":"kept"}}`
	if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	st, err := compactInto(&out, p, redactPolicy{Mode: "secrets"}, compactTiers[0], []byte(`{"c":"`), []byte(`"}`), 1<<30)
	if err != nil || st.skippedLongLines != 1 || !strings.Contains(out.String(), "kept") {
		t.Fatalf("err=%v skipped=%d out=%.120q", err, st.skippedLongLines, out.String())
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
	// one session's bounded retries, plus at most one attempt by each other upload already in flight
	if n := stub.count(); n < sweepAttempts || n > sweepAttempts+sweepWorkers-1 {
		t.Fatalf("%d ingest attempts, want %d..%d: bounded retries, then stop", n, sweepAttempts, sweepAttempts+sweepWorkers-1)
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
			"cwd": "/Users/dev/Git/example", "gitBranch": "main", "sessionId": "big", "version": "2.1.0"}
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
	proj := filepath.Join(home, ".claude", "projects", "-Users-dev-Git-example")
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
		`"cwd":"/Users/dev/Git/example"`, `"gitBranch":"main"`, `"output_tokens":20`,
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

// A server that advertises gzip gets gzip bodies, small and big; one that does not gets plain JSON.
func TestSweepGzipsOnlyWhenTheServerSaysSo(t *testing.T) {
	for _, advertised := range []bool{true, false} {
		var mu sync.Mutex
		var encodings []string
		var contents []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/client-config" {
				fmt.Fprintf(w, `{"archive_days":0,"gzip":%v}`, advertised)
				return
			}
			var body io.Reader = r.Body
			if r.Header.Get("Content-Encoding") == "gzip" {
				zr, err := gzip.NewReader(r.Body)
				if err != nil {
					t.Errorf("bad gzip: %v", err)
					return
				}
				body = zr
			}
			var m map[string]string
			if err := json.NewDecoder(body).Decode(&m); err != nil {
				t.Errorf("undecodable body: %v", err)
			}
			mu.Lock()
			encodings = append(encodings, r.Header.Get("Content-Encoding"))
			contents = append(contents, m["content"])
			mu.Unlock()
			fmt.Fprint(w, `{"ok":true}`)
		}))
		home := sweepHome(t, srv.URL)
		defer func(n int64) { ingestLimit = n }(ingestLimit)
		ingestLimit = 64 << 10
		writeTestTranscript(t, home, "sess-small", `{"message":{"role":"user","content":"small one"}}`)
		var b strings.Builder
		for i := 0; i < 400; i++ {
			fmt.Fprintf(&b, `{"message":{"role":"user","content":[{"type":"tool_result","content":"%s"}]}}`+"\n", strings.Repeat("out ", 200))
		}
		b.WriteString(`{"message":{"role":"user","content":"big one"}}`)
		writeTestTranscript(t, home, "sess-big", b.String())

		runSweep(strings.NewReader(`{}`)) // learns the capability
		runSweep(strings.NewReader(`{}`))
		srv.Close()
		mu.Lock()
		if len(encodings) != 2 {
			t.Fatalf("advertised=%v: %d posts, want 2", advertised, len(encodings))
		}
		want := ""
		if advertised {
			want = "gzip"
		}
		for i, e := range encodings {
			if e != want {
				t.Fatalf("advertised=%v: Content-Encoding %q, want %q", advertised, e, want)
			}
			if !strings.Contains(contents[i], "small one") && !strings.Contains(contents[i], "big one") {
				t.Fatalf("advertised=%v: content lost: %.80q", advertised, contents[i])
			}
		}
		mu.Unlock()
		gzipBodies = false
	}
}

// A pass that stops at the cap is not done, even when an upload still in flight then ends refused and
// leaves `shipped` under the cap: acking `applied` there would retire the directive with history unsent.
func TestACappedPassNeverRetiresADirective(t *testing.T) {
	defer func(n int) { sweepChunk = n }(sweepChunk)
	sweepChunk = 6
	var mu sync.Mutex
	var acks []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client-config":
			fmt.Fprint(w, `{"archive_days":0,"directives":[{"id":"abc1","since":""}]}`)
		case "/api/client-config/ack":
			var m map[string]any
			json.NewDecoder(r.Body).Decode(&m)
			mu.Lock()
			acks = append(acks, fmt.Sprint(m["status"]))
			mu.Unlock()
		default:
			var m map[string]string
			json.NewDecoder(r.Body).Decode(&m)
			if strings.HasPrefix(m["session_id"], "big") {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	defer srv.Close()
	home := sweepHome(t, srv.URL)
	cfg, _ := loadConfig(configPath())
	cfg.Backfill = true
	saveConfig(configPath(), cfg)
	for i := 0; i < 10; i++ {
		writeTestTranscript(t, home, fmt.Sprintf("ok-%d", i), `{"message":{"role":"user","content":"hi"}}`)
		writeTestTranscript(t, home, fmt.Sprintf("big-%d", i), `{"message":{"role":"user","content":"hi"}}`)
	}
	for pass := 0; pass < 6; pass++ {
		runSweep(strings.NewReader(`{}`))
		mu.Lock()
		got := slices.Clone(acks)
		mu.Unlock()
		sent := 0
		for i := 0; i < 10; i++ {
			if _, err := os.Stat(shippedMarkerPath(fmt.Sprintf("ok-%d", i))); err == nil {
				sent++
			}
		}
		if slices.Contains(got, "applied") && sent < 10 {
			t.Fatalf("pass %d acked applied with %d of 10 sessions sent", pass, sent)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(acks, "applied") {
		t.Fatalf("never acked after every session shipped: %v", acks)
	}
}

// One blip of 503s while three uploads are in flight costs those uploads a retry, not the pass.
func TestABlipDoesNotEndThePass(t *testing.T) {
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ingest" {
			fmt.Fprint(w, `{"ok":true}`)
			return
		}
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		n++
		blip := n <= 3
		mu.Unlock()
		if blip {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	home := sweepHome(t, srv.URL)
	for i := 0; i < 20; i++ {
		writeTestTranscript(t, home, fmt.Sprintf("blip-%d", i), `{"message":{"role":"user","content":"hi"}}`)
	}
	runSweep(strings.NewReader(`{}`))
	sent := 0
	for i := 0; i < 20; i++ {
		if _, err := os.Stat(shippedMarkerPath(fmt.Sprintf("blip-%d", i))); err == nil {
			sent++
		}
	}
	if sent < 20-sweepWorkers { // at most the uploads in flight during the blip stand down
		t.Fatalf("a 503 blip ended the pass at %d of 20 sessions", sent)
	}
	runSweep(strings.NewReader(`{}`))
	for i := 0; i < 20; i++ {
		if _, err := os.Stat(shippedMarkerPath(fmt.Sprintf("blip-%d", i))); err != nil {
			t.Fatalf("blip-%d still unsent after the next pass", i)
		}
	}
}
