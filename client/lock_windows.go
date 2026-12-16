//go:build windows

package main

import (
	"os"
	"path/filepath"
	"time"
)

// lockSweep on Windows: an O_EXCL lock file. A lock older than the sweep's hard limit belongs to a
// process that is gone (main.go exits a sweep by then), so it is taken over the way claimShip
// takes over a stale claim: rename first, so only one racer wins.
func lockSweep(path string) (unlock func(), ok bool) {
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return func() {}, true
	}
	take := func() bool {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return false
		}
		f.Close()
		return true
	}
	release := func() { _ = os.Remove(path) }
	if take() {
		return release, true
	}
	if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) > sweepHardLimit+time.Minute {
		if os.Rename(path, path+".stale") == nil {
			_ = os.Remove(path + ".stale")
		}
		if take() {
			return release, true
		}
	}
	return nil, false
}
