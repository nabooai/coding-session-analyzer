//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// lockSweep takes an exclusive, non-blocking flock on path. The kernel drops it when the process
// dies, however it dies, so a crashed or killed sweep never leaves a stale lock behind.
// ok is false while another process holds it; also true (with a no-op unlock) when the lock file
// cannot be opened at all, so a broken ~/.csa does not stop shipping.
func lockSweep(path string) (unlock func(), ok bool) {
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return func() {}, true
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}, true
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, false
		}
		// A filesystem without flock (some network homes): run unlocked rather than never.
	}
	return func() { f.Close() }, true
}
