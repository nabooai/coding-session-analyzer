package main

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// walkEntries is the full-walk definition the scanner must reproduce on every tick.
func walkEntries(root string) map[string]session {
	out := map[string]session{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		out[strings.TrimSuffix(d.Name(), ".jsonl")] = session{p, info.ModTime()}
		return nil
	})
	return out
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ageAll backdates every directory under root so listings are outside the racy window.
func ageAll(t *testing.T, root string, when time.Time) {
	t.Helper()
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chtimes(p, when, when)
		}
		return nil
	})
}

func sameAsWalk(t *testing.T, step string, s *scanner) {
	t.Helper()
	got, want := s.scan(), walkEntries(s.root)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: scanner\n%v\nwant (WalkDir)\n%v", step, got, want)
	}
}

func TestScannerMatchesWalk(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "-proj-a", "s1.jsonl"), "{}\n")
	writeFile(t, filepath.Join(root, "-proj-a", "s1", "subagents", "agent-x.jsonl"), "{}\n")
	writeFile(t, filepath.Join(root, "-proj-a", "notes.txt"), "x")
	writeFile(t, filepath.Join(root, "-proj-b", "dup.jsonl"), "{}\n")
	writeFile(t, filepath.Join(root, "-proj-c", "dup.jsonl"), "{}\n")
	writeFile(t, filepath.Join(root, "cache", "deep", "deeper", "blob.bin"), "x")
	os.MkdirAll(filepath.Join(root, "-proj-d", "dir.jsonl"), 0o755)
	os.Symlink(filepath.Join(root, "-proj-a"), filepath.Join(root, "link"))
	old := time.Now().Add(-time.Hour)
	ageAll(t, root, old)

	s := newScanner(root)
	sameAsWalk(t, "first scan", s)
	sameAsWalk(t, "unchanged", s)

	f := filepath.Join(root, "-proj-a", "s1.jsonl")
	grown := time.Now().Add(-time.Minute)
	os.Chtimes(f, grown, grown)
	sameAsWalk(t, "transcript appended", s)

	writeFile(t, filepath.Join(root, "-proj-b", "new.jsonl"), "{}\n")
	sameAsWalk(t, "new transcript", s)

	os.RemoveAll(filepath.Join(root, "-proj-c"))
	sameAsWalk(t, "directory removed", s)

	writeFile(t, filepath.Join(root, "-proj-e", "x", "subagents", "agent-y.jsonl"), "{}\n")
	sameAsWalk(t, "new project", s)

	if got := len(s.dirs); got != len(walkDirs(root)) {
		t.Fatalf("cache holds %d dirs, want only the %d that exist", got, len(walkDirs(root)))
	}
	if len(newScanner(filepath.Join(root, "missing")).scan()) != 0 {
		t.Fatal("missing root must scan empty")
	}
}

func walkDirs(root string) []string {
	var out []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// An unchanged directory mtime means the cached listing is reused: a file slipped in with the
// mtime put back is invisible until the directory changes. That is the saving, and its contract.
func TestScannerReusesStableListing(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "-proj")
	writeFile(t, filepath.Join(dir, "a.jsonl"), "{}\n")
	old := time.Now().Add(-time.Hour)
	ageAll(t, root, old)

	s := newScanner(root)
	s.scan()
	writeFile(t, filepath.Join(dir, "b.jsonl"), "{}\n")
	os.Chtimes(dir, old, old)
	if _, ok := s.scan()["b"]; ok {
		t.Fatal("stable listing was re-read although the directory mtime did not move")
	}
	now := time.Now().Add(-time.Minute)
	os.Chtimes(dir, now, now)
	if _, ok := s.scan()["b"]; !ok {
		t.Fatal("directory mtime moved but the new transcript was not found")
	}
}

// A listing read within racyListing of the directory's mtime is never trusted, so a file created
// in the same timestamp tick is still found on the next scan.
func TestScannerRereadsRacyListing(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "-proj")
	writeFile(t, filepath.Join(dir, "a.jsonl"), "{}\n")
	recent := time.Now()
	os.Chtimes(dir, recent, recent)

	s := newScanner(root)
	s.scan()
	writeFile(t, filepath.Join(dir, "b.jsonl"), "{}\n")
	os.Chtimes(dir, recent, recent)
	if _, ok := s.scan()["b"]; !ok {
		t.Fatal("racy listing was reused and missed a transcript created in the same mtime tick")
	}
}

// A 413 is about this transcript, not the server: not sent (ok=false), no backoff (down=false),
// and flagged so the watcher stops re-sending it.
func TestSend413IsTooLarge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(path, []byte(`{"message":{"role":"user","content":"hi"}}`), 0o644)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		w.Write([]byte(`{"ok":false,"error":"request body too large","code":"payload_too_large"}`))
	}))
	defer srv.Close()
	if ok, down, tooLarge := send(srv.URL, "s", path); ok || down || !tooLarge {
		t.Fatalf("413: got ok=%v down=%v tooLarge=%v, want false false true", ok, down, tooLarge)
	}
}

// A refused transcript stays refused while it is no smaller, and is released once it shrinks
// or disappears.
func TestStillOversize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, "0123456789")
	refused := map[string]int64{}
	if stillOversize(refused, "s", path) {
		t.Fatal("never refused, must not be skipped")
	}
	refuse(refused, "s", path)
	if !stillOversize(refused, "s", path) {
		t.Fatal("same size as refused must be skipped")
	}
	writeFile(t, path, "0123456789abc")
	if !stillOversize(refused, "s", path) {
		t.Fatal("grown past the refused size must be skipped")
	}
	writeFile(t, path, "01")
	if stillOversize(refused, "s", path) {
		t.Fatal("shrunk below the refused size must be sent again")
	}
	if _, ok := refused["s"]; ok {
		t.Fatal("a released session must leave the refused map")
	}
}

func TestScannerRootIsTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "only.jsonl")
	writeFile(t, path, "{}\n")
	if got, want := newScanner(path).scan(), walkEntries(path); !reflect.DeepEqual(got, want) || len(got) != 1 {
		t.Fatalf("root file: scanner %v, WalkDir %v", got, want)
	}
}
