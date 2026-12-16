// Compaction: how a transcript over the server's body cap still ships. Claude Code transcripts reach
// hundreds of MB, almost all of it tool output (file dumps, command stdout, base64 images) and the
// `toolUseResult` copy Claude Code keeps of every result. The server reads a small, fixed set of
// fields (server/analyzer/ingest.py, harvest.py, improve.py, harness.py) and caps most of them, so
// keeping exactly those fields at those caps loses nothing extraction uses.
//
// Kept, per event: type, timestamp (improve.py times idle gaps from every event), cwd (on every event
// with a message: harvest.py resolves Bash paths against it; elsewhere only when it changes), gitBranch
// when it changes (a set server-side), isSidechain/isMeta when true, the pr-link fields, a pi header's
// version, and message{role, content, usage, id, model}. Per content block: text whole,
// thinking, tool_use {name, id, input} with long string leaves capped (Bash command and
// AskUserQuestion survive whole at tier 1), tool_result as capped text plus every GitHub identifier URL
// and recall block in it, is_error, tool_use_id. Images become {"type":"image"}, which is all the
// server records of one. Repeated events (same uuid) and repeated tool output are dropped.
//
// Everything streams: one line in memory at a time, the result written JSON-escaped to a temp file,
// and the POST body read from that file with a known Content-Length.
//
// Redaction runs on each compacted line as serialized JSON, so a credential pattern still sees its
// key ("password": "...") the way it does in the raw file, and the regexes scan megabytes instead of
// the hundreds of MB that were cut. What makes redacting after a cut safe is capString: a cut never
// ends inside a token, it backs off to the last whitespace or quote, so no fragment of a secret is
// left too short for its pattern to match. The server re-redacts as a backstop.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// maxIngestBytes is the server's request body cap (server/apiserver.py MAX_BODY). A body over it is
// answered 413 on its Content-Length, so building one is wasted memory.
const maxIngestBytes = 32 << 20

// ingestLimit is the cap send() works to. A variable only so tests can lower it.
var ingestLimit int64 = maxIngestBytes

// maxLineBytes bounds one transcript line in memory. A longer line is a single giant tool result or
// paste; it is skipped unread rather than parsed.
const maxLineBytes = 8 << 20

// maxLineObjects bounds how many JSON objects one line may hold before it is skipped unparsed. Decoding
// costs ~50x the bytes for a line of millions of tiny objects (measured: 7.4 MB -> 378 MB); a real
// event holds a few dozen. Strings inside a line escape their braces, so they do not count.
const maxLineObjects = 20000

// maxArrayItems caps an array inside a tool's input: a long array of numbers has no string to cap.
const maxArrayItems = 200

// maxSeenEvents bounds the duplicate-event set. Repeats sit close together (a resumed session
// rewrites its recent tail), so forgetting the oldest ids costs little.
const maxSeenEvents = 100000

// compactTier is one set of caps. 0 means uncapped.
type compactTier struct {
	text, thinking, inputString, command, result, recall int
}

// The first tier matches what the server keeps (ingest.py: thinking 4000, tool input 2000, result
// 4000, recall 8000) with headroom; the second is for a transcript the first cannot bring under the
// cap, and still keeps every prompt, reply, tool name and identifier URL.
var compactTiers = []compactTier{
	{text: 0, thinking: 8000, inputString: 4000, command: 16000, result: 4000, recall: 16000},
	{text: 32000, thinking: 2000, inputString: 500, command: 2000, result: 300, recall: 8000},
}

var errCompactTooBig = errors.New("compacted transcript is still over the server's body limit")

// errLocalWrite is a failure to write the temp body (disk full, ~/.csa unwritable). It is this
// machine's problem, not the transcript's: no refusal is recorded, and a sweep stops rather than
// compacting every big transcript only to fail the same way.
var errLocalWrite = errors.New("could not write the compacted body")

// githubIDURL mirrors ingest.py _ID_URLS: the PR/issue/commit URLs the server pins from tool output.
var githubIDURL = regexp.MustCompile(`https://github\.com/[\w.-]+/[\w.-]+/(?:(?:pull|issues)/\d+|commit/[0-9a-fA-F]{7,40})`)

// A private key with no BEGIN..END pair inside one line (split across events, or cut by a cap) is
// invisible to the private_key pattern. These take each half, up to the end of its JSON string.
var (
	keyHead = regexp.MustCompile(`-----BEGIN[ A-Z]*PRIVATE KEY-----(?:\\[^"]|[^"\\])*`)
	keyTail = regexp.MustCompile(`(?:\\[^"]|[^"\\])*-----END[ A-Z]*PRIVATE KEY-----`)
)

func redactLine(p redactPolicy, line string) string {
	s := redactWith(p, line)
	s = keyHead.ReplaceAllString(s, "[REDACTED:private_key]")
	return keyTail.ReplaceAllString(s, "[REDACTED:private_key]")
}

// compactStats is what one compaction did, for the log line and the tests.
type compactStats struct {
	inBytes, outBytes int64
	lines, kept       int
	skippedLongLines  int
	duplicates        int
	tier              int
}

// compactBody writes the full /api/ingest body for `path` into a temp file, compacting the transcript,
// and returns the open file (positioned at 0) and its size. The caller closes and removes it.
// errCompactTooBig means no tier fits under `limit`.
// gz writes it gzipped; `limit` still bounds the uncompressed body, which is what the server caps.
func compactBody(path, sid, owner, mode string, policy redactPolicy, limit int64, gz bool) (*os.File, int64, compactStats, error) {
	head, _ := json.Marshal(map[string]string{"session_id": sid, "owner": owner, "redaction_mode": mode})
	prefix := append(head[:len(head)-1:len(head)-1], `,"content":"`...)
	suffix := []byte(`"}`)
	var st compactStats
	for i, tier := range compactTiers {
		f, err := compactTempFile()
		if err != nil {
			return nil, 0, st, fmt.Errorf("%w: %v", errLocalWrite, err)
		}
		var out io.Writer = f
		var zw *gzip.Writer
		if gz {
			zw, _ = gzip.NewWriterLevel(f, gzip.BestSpeed)
			out = zw
		}
		st, err = compactInto(out, path, policy, tier, prefix, suffix, limit)
		st.tier = i + 1
		if err == nil && zw != nil {
			err = zw.Close()
		}
		if err == nil {
			var size int64
			if size, err = f.Seek(0, io.SeekEnd); err == nil {
				if _, err = f.Seek(0, io.SeekStart); err == nil {
					return f, size, st, nil
				}
			}
		}
		discardTemp(f)
		if !errors.Is(err, errCompactTooBig) {
			return nil, 0, st, err
		}
	}
	return nil, 0, st, errCompactTooBig
}

// compactTempFile also removes bodies older than any send can take: a sweep killed at its hard
// limit leaves its file behind.
func compactTempFile() (*os.File, error) {
	home, _ := os.UserHomeDir()
	dir, pattern := filepath.Join(home, ".csa"), "compact-*.tmp"
	if os.MkdirAll(dir, 0o700) != nil {
		dir, pattern = os.TempDir(), "csa-compact-*.tmp"
	}
	old, _ := filepath.Glob(filepath.Join(dir, pattern))
	for _, p := range old {
		if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) > sweepHardLimit+time.Hour {
			_ = os.Remove(p)
		}
	}
	return os.CreateTemp(dir, pattern)
}

func discardTemp(f *os.File) {
	f.Close()
	os.Remove(f.Name())
}

// limitWriter fails once more than n bytes have been written, so a tier that cannot fit stops early.
type limitWriter struct {
	w   io.Writer
	n   int64
	max int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n+int64(len(p)) > l.max {
		return 0, errCompactTooBig
	}
	l.n += int64(len(p))
	n, err := l.w.Write(p)
	if err != nil {
		err = fmt.Errorf("%w: %v", errLocalWrite, err)
	}
	return n, err
}

func compactInto(out io.Writer, path string, policy redactPolicy, tier compactTier, prefix, suffix []byte, limit int64) (compactStats, error) {
	var st compactStats
	in, err := os.Open(path)
	if err != nil {
		return st, err
	}
	defer in.Close()
	bw := bufio.NewWriterSize(out, 256<<10)
	lw := &limitWriter{w: bw, max: limit - int64(len(suffix))}
	if _, err := lw.Write(prefix); err != nil {
		return st, err
	}
	c := newCompactor(tier)
	r := bufio.NewReaderSize(in, 256<<10)
	for {
		line, n, tooLong, rerr := readLineCapped(r, maxLineBytes)
		st.inBytes += n
		if n > 0 {
			st.lines++
		}
		if tooLong || bytes.Count(line, []byte(`{"`)) > maxLineObjects {
			st.skippedLongLines++
		} else if len(bytes.TrimSpace(line)) > 0 {
			ev, keep := c.event(line)
			if keep {
				esc := marshal(redactLine(policy, string(ev)) + "\n")
				if _, err := lw.Write(esc[1 : len(esc)-1]); err != nil {
					return st, err
				}
				st.kept++
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return st, rerr
		}
	}
	st.duplicates = c.duplicates
	if _, err := bw.Write(suffix); err != nil {
		return st, fmt.Errorf("%w: %v", errLocalWrite, err)
	}
	st.outBytes = lw.n + int64(len(suffix))
	if err := bw.Flush(); err != nil {
		return st, fmt.Errorf("%w: %v", errLocalWrite, err)
	}
	return st, nil
}

// readLineCapped returns the next line (without its newline) and how many bytes it consumed. A line
// longer than max is consumed but not returned (tooLong), so memory stays at max.
func readLineCapped(r *bufio.Reader, max int) (line []byte, n int64, tooLong bool, err error) {
	var buf []byte
	for {
		chunk, e := r.ReadSlice('\n')
		n += int64(len(chunk))
		if !tooLong {
			if len(buf)+len(chunk) > max {
				tooLong, buf = true, nil
			} else {
				buf = append(buf, chunk...)
			}
		}
		if e == bufio.ErrBufferFull {
			continue
		}
		return bytes.TrimRight(buf, "\r\n"), n, tooLong, e
	}
}

type compactor struct {
	tier        compactTier
	cwd, branch string
	seenEvents  map[string]bool
	seenResults map[[sha1.Size]byte]bool
	duplicates  int
}

func newCompactor(t compactTier) *compactor {
	return &compactor{tier: t, seenEvents: map[string]bool{}, seenResults: map[[sha1.Size]byte]bool{}}
}

type rawObj = map[string]json.RawMessage

func str(r json.RawMessage) string {
	var s string
	_ = json.Unmarshal(r, &s)
	return s
}

func isTrue(r json.RawMessage) bool { return string(r) == "true" }

// event compacts one line. keep is false for an unparseable line (the server skips those too), a
// repeated event, or one left with nothing the server reads.
func (c *compactor) event(line []byte) ([]byte, bool) {
	var ev rawObj
	if json.Unmarshal(line, &ev) != nil || ev == nil {
		return nil, false
	}
	if id := str(ev["uuid"]); id != "" {
		if c.seenEvents[id] {
			c.duplicates++
			return nil, false
		}
		if len(c.seenEvents) >= maxSeenEvents {
			clear(c.seenEvents)
		}
		c.seenEvents[id] = true
	}
	out := rawObj{}
	for _, k := range []string{"type", "timestamp", "prNumber", "prRepository", "prUrl"} {
		if v, ok := ev[k]; ok {
			out[k] = v
		}
	}
	typ := str(ev["type"])
	if v, ok := ev["version"]; ok && typ == "session" {
		out["version"] = v // pi's header: harness.detect keys on it
	}
	msg := rawObj{}
	hasMsg := json.Unmarshal(ev["message"], &msg) == nil && msg != nil
	// harvest resolves a Bash command's paths against its own event's cwd, so an event with a message
	// keeps it; the rest (progress, snapshots) only matter to the last-wins fold, so only changes go.
	if v, ok := ev["cwd"]; ok {
		if s := str(v); hasMsg || typ == "session" || s != c.cwd {
			out["cwd"], c.cwd = v, s
		}
	}
	if v, ok := ev["gitBranch"]; ok {
		if s := str(v); s != "" && s != c.branch {
			out["gitBranch"], c.branch = v, s
		}
	}
	for _, k := range []string{"isSidechain", "isMeta"} {
		if isTrue(ev[k]) {
			out[k] = ev[k]
		}
	}
	if hasMsg {
		m := rawObj{}
		for _, k := range []string{"role", "usage", "id", "model"} {
			if v, ok := msg[k]; ok {
				m[k] = v
			}
		}
		if v, ok := msg["content"]; ok {
			m["content"] = c.content(v)
		}
		out["message"] = marshal(m)
	}
	if len(out) == 0 || (len(out) == 1 && out["type"] != nil) { // improve.py times idle gaps from every timestamp
		return nil, false
	}
	return marshal(out), true
}

func marshal(v any) json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n")
}

func (c *compactor) content(v json.RawMessage) json.RawMessage {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return marshal(capString(s, c.tier.text))
	}
	var blocks []json.RawMessage
	if json.Unmarshal(v, &blocks) != nil {
		return v
	}
	out := make([]json.RawMessage, 0, len(blocks))
	for _, b := range blocks {
		var bm rawObj
		if json.Unmarshal(b, &bm) == nil && bm != nil {
			if nb := c.block(bm); nb != nil {
				out = append(out, nb)
			}
		}
	}
	return marshal(out)
}

func (c *compactor) block(b rawObj) json.RawMessage {
	switch typ := str(b["type"]); typ {
	case "text":
		return marshal(map[string]any{"type": "text", "text": capString(str(b["text"]), c.tier.text)})
	case "thinking":
		return marshal(map[string]any{"type": "thinking", "thinking": capString(str(b["thinking"]), c.tier.thinking)})
	case "redacted_thinking":
		return nil
	case "tool_use", "toolCall":
		out := rawObj{}
		name := str(b["name"])
		for k, v := range b {
			switch k {
			case "input", "arguments":
				out[k] = c.input(name, v)
			case "type", "name", "id":
				out[k] = v
			}
		}
		return marshal(out)
	case "tool_result":
		return c.result(b)
	case "image", "document":
		return marshal(map[string]string{"type": typ})
	}
	return capJSON(marshal(b), c.tier.inputString, nil)
}

// input caps a tool's arguments leaf by leaf, keeping key order: the server shows and caps
// json.dumps(input) by prefix, so reordering keys would change what it sees. The Bash command and
// AskUserQuestion's questions are what harvest.py parses, so they get the larger cap.
func (c *compactor) input(name string, v json.RawMessage) json.RawMessage {
	return capJSON(v, c.tier.inputString, func(key string) int {
		if key == "command" || (name == "AskUserQuestion" && key == "questions") {
			return c.tier.command
		}
		return 0
	})
}

// result keeps what ingest.py and harvest.py read from a tool result: its text up to the archive cap,
// a recall block (fact ids) up to the recall cap, every GitHub identifier URL wherever it sits, and
// the AskUserQuestion answer (at the head of the text). Output seen before in this session is
// replaced by a note.
func (c *compactor) result(b rawObj) json.RawMessage {
	out := rawObj{"type": json.RawMessage(`"tool_result"`)}
	for _, k := range []string{"tool_use_id", "is_error", "_tool_name"} {
		if v, ok := b[k]; ok {
			out[k] = v
		}
	}
	text := resultText(b["content"])
	recall := strings.Contains(text, "# Recalled context for")
	if len(text) > 200 && !recall { // recall output is counted per occurrence (signals.py)
		h := sha1.Sum([]byte(text))
		if c.seenResults[h] {
			c.duplicates++
			out["content"] = marshal("[csa: same output as an earlier tool result]")
			return marshal(out)
		}
		c.seenResults[h] = true
	}
	n := c.tier.result
	if recall {
		n = c.tier.recall
	}
	kept := text
	if len(text) > n {
		head := text[:safeCut(text, n)]
		kept = head + fmt.Sprintf(" [csa: %d bytes cut]", len(text)-len(head))
		var urls []string
		seen := map[string]bool{}
		for _, u := range githubIDURL.FindAllString(text[len(head):], -1) {
			if !seen[u] && !strings.Contains(head, u) {
				seen[u] = true
				urls = append(urls, u)
			}
		}
		if len(urls) > 0 {
			kept += "\n" + strings.Join(urls, "\n")
		}
	}
	out["content"] = marshal(kept)
	return marshal(out)
}

// resultText flattens tool_result content the way ingest.py _tool_result_text does: a string, or the
// text parts of a list. Images inside a result are dropped.
func resultText(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(v, &parts) != nil {
		return ""
	}
	var texts []string
	for _, p := range parts {
		if p.Type == "text" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

func runeStart(s string, n int) int {
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return n
}

// safeCut is where to cut s to at most n bytes without ending inside a token: at the last whitespace
// or quote before n. A secret cut in half could fall under its pattern's length floor and ship, and a
// cut URL would read as a different identifier. No such boundary means the head is one unbroken blob
// (base64, minified code), which is cut away entirely.
func safeCut(s string, n int) int {
	cut := runeStart(s, n)
	if i := strings.LastIndexAny(s[:cut], " \t\n\r\"'"); i >= 0 {
		return i
	}
	return 0
}

// capString keeps at most the first n bytes (see safeCut) and says how much went. n <= 0 keeps all.
func capString(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	cut := safeCut(s, n)
	return s[:cut] + fmt.Sprintf(" [csa: %d bytes cut]", len(s)-cut)
}

// capJSON re-emits a JSON value with every string longer than n capped, objects keeping their key
// order. keyCap, when it returns non-zero for an object key, overrides n for that key's whole value.
func capJSON(v json.RawMessage, n int, keyCap func(string) int) json.RawMessage {
	d := json.NewDecoder(bytes.NewReader(v))
	d.UseNumber()
	var b bytes.Buffer
	if capValue(d, &b, n, keyCap) != nil {
		return v
	}
	return b.Bytes()
}

func capValue(d *json.Decoder, b *bytes.Buffer, n int, keyCap func(string) int) error {
	tok, err := d.Token()
	if err != nil {
		return err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			b.WriteByte('{')
			for first := true; d.More(); first = false {
				kt, err := d.Token()
				if err != nil {
					return err
				}
				key, _ := kt.(string)
				if !first {
					b.WriteByte(',')
				}
				b.Write(marshal(key))
				b.WriteByte(':')
				vn := n
				if keyCap != nil {
					if k := keyCap(key); k != 0 {
						vn = k
					}
				}
				if err := capValue(d, b, vn, nil); err != nil {
					return err
				}
			}
			b.WriteByte('}')
		case '[':
			b.WriteByte('[')
			items := 0
			for ; d.More(); items++ {
				if items == maxArrayItems {
					rest := 0
					for ; d.More(); rest++ {
						var skip json.RawMessage
						if err := d.Decode(&skip); err != nil {
							return err
						}
					}
					fmt.Fprintf(b, `,"[csa: %d more items cut]"`, rest)
					break
				}
				if items > 0 {
					b.WriteByte(',')
				}
				if err := capValue(d, b, n, nil); err != nil {
					return err
				}
			}
			b.WriteByte(']')
		}
		_, err := d.Token() // the closing delimiter
		return err
	case string:
		b.Write(marshal(capString(t, n)))
	case json.Number:
		b.WriteString(t.String())
	case bool:
		b.WriteString(strconv.FormatBool(t))
	case nil:
		b.WriteString("null")
	}
	return nil
}
