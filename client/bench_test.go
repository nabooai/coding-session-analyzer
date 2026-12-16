package main

// A bulk-upload benchmark: how many sessions a minute a first sweep moves. Off unless CSA_BENCH is
// set; it writes a few hundred MB. It uses only functions master also has, so the same file measures
// before and after.
//
//	CSA_BENCH=/tmp/csa-bench go test -run TestBenchBulkUpload -v -timeout 2h
//
// The synthetic set copies the size spread of 2,450 real Claude Code transcripts (median 0.9 MB, p90
// 8.7 MB). The stub server models the two costs outside the client: the laptop's uplink, shared by
// every connection (CSA_BENCH_MBPS, default 20), and the server's own parse and redaction, measured
// at 6.5 MB/s in one Python process (CSA_BENCH_SERVER_MBS).

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func benchEnvFloat(k string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(k), 64); err == nil {
		return v
	}
	return def
}

// benchSet writes n transcripts under dir/projects/<project>/ once, deterministically.
func benchSet(t *testing.T, dir string, n int) string {
	root := filepath.Join(dir, "projects")
	if _, err := os.Stat(filepath.Join(dir, "done")); err == nil {
		return root
	}
	rng := rand.New(rand.NewSource(7))
	words := strings.Fields("the retry loop ships a session when the sweep finds a transcript that grew " +
		"past its marker and the server answers ok so we record the size token password api key " +
		"secret access task-runner disk-cache sk-learn handler config deploy branch merge review")
	code := strings.Repeat("func handler(w http.ResponseWriter, r *http.Request) { cfg := load(); w.Write(cfg.Body) }\n", 40)
	sentence := func(k int) string {
		var b strings.Builder
		for i := 0; i < k; i++ {
			b.WriteString(words[rng.Intn(len(words))])
			b.WriteByte(' ')
		}
		return b.String()
	}
	for i := 0; i < n; i++ {
		size := int64(0.9 * (1 << 20) * math.Exp(1.77*rng.NormFloat64()))
		size = min(max(size, 20<<10), 30<<20)
		proj := filepath.Join(root, fmt.Sprintf("-Users-dev-Git-repo%d", i%12))
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(proj, fmt.Sprintf("bench-%04d.jsonl", i)))
		if err != nil {
			t.Fatal(err)
		}
		w := bufio.NewWriter(f)
		enc := json.NewEncoder(w)
		var written int64
		for turn := 0; written < size; turn++ {
			ts := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i*1000+turn) * time.Second).Format(time.RFC3339)
			evs := []map[string]any{
				{"type": "user", "timestamp": ts, "cwd": proj, "gitBranch": "main", "uuid": fmt.Sprintf("%d-u%d", i, turn),
					"message": map[string]any{"role": "user", "content": sentence(30)}},
				{"type": "assistant", "timestamp": ts, "cwd": proj, "uuid": fmt.Sprintf("%d-a%d", i, turn),
					"message": map[string]any{"role": "assistant", "content": []any{
						map[string]any{"type": "thinking", "thinking": sentence(80)},
						map[string]any{"type": "text", "text": sentence(60)},
						map[string]any{"type": "tool_use", "name": "Bash", "id": fmt.Sprint(turn),
							"input": map[string]any{"command": "go test ./... && git push origin " + sentence(3)}}}}},
				{"type": "user", "timestamp": ts, "cwd": proj, "uuid": fmt.Sprintf("%d-r%d", i, turn),
					"message": map[string]any{"role": "user", "content": []any{
						map[string]any{"type": "tool_result", "tool_use_id": fmt.Sprint(turn), "content": code + sentence(200)}}},
					"toolUseResult": map[string]any{"stdout": code}},
			}
			for _, ev := range evs {
				b, _ := json.Marshal(ev)
				written += int64(len(b)) + 1
				_ = enc.Encode(ev)
			}
		}
		w.Flush()
		f.Close()
	}
	os.WriteFile(filepath.Join(dir, "done"), nil, 0o644)
	return root
}

// uplink is one shared pipe: every byte any connection sends waits its turn at `rate` bytes/s.
type uplink struct {
	mu   sync.Mutex
	next time.Time
	rate float64
}

func (u *uplink) read(r io.Reader) ([]byte, error) {
	var out []byte
	buf := make([]byte, 64<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			out = append(out, buf[:n]...)
			u.mu.Lock()
			now := time.Now()
			if u.next.Before(now) {
				u.next = now
			}
			u.next = u.next.Add(time.Duration(float64(n) / u.rate * float64(time.Second)))
			wait := time.Until(u.next)
			u.mu.Unlock()
			time.Sleep(wait)
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

func TestBenchBulkUpload(t *testing.T) {
	dir := os.Getenv("CSA_BENCH")
	if dir == "" {
		t.Skip("set CSA_BENCH to a scratch dir")
	}
	n := int(benchEnvFloat("CSA_BENCH_N", 150))
	root := benchSet(t, dir, n)
	link := &uplink{rate: benchEnvFloat("CSA_BENCH_MBPS", 20) * 1e6 / 8}
	serverRate := benchEnvFloat("CSA_BENCH_SERVER_MBS", 6.5) * (1 << 20)
	var gil sync.Mutex
	var mu sync.Mutex
	got := map[string]bool{}
	var wire, plain int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ingest" {
			fmt.Fprint(w, `{"archive_days":0,"gzip":true}`)
			return
		}
		raw, err := link.read(r.Body)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		body := raw
		if r.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(strings.NewReader(string(raw)))
			if err != nil {
				w.WriteHeader(400)
				return
			}
			body, _ = io.ReadAll(zr)
		}
		var m map[string]string
		if json.Unmarshal(body, &m) != nil {
			w.WriteHeader(400)
			return
		}
		gil.Lock() // one Python process: its parse and redaction run one request at a time
		time.Sleep(time.Duration(float64(len(m["content"])) / serverRate * float64(time.Second)))
		gil.Unlock()
		mu.Lock()
		got[m["session_id"]] = true
		wire += int64(len(raw))
		plain += int64(len(body))
		mu.Unlock()
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CSA_ROOT", root)
	writeTestConfig(t, home, srv.URL)
	defer func() { ownerID, cfID, cfSecret, authToken, watchRoot, redactMode = "", "", "", "", "", "" }()

	start := time.Now()
	passes := 0
	for {
		mu.Lock()
		done := len(got)
		mu.Unlock()
		if done >= n || passes > n {
			break
		}
		runSweep(strings.NewReader(`{}`))
		passes++
	}
	el := time.Since(start)
	t.Logf("BENCH %d/%d sessions in %s over %d sweep passes: %.1f sessions/min; %.0f MB of content, %.0f MB on the wire",
		len(got), n, el.Round(time.Second), passes, float64(len(got))/el.Minutes(), float64(plain)/(1<<20), float64(wire)/(1<<20))
}
