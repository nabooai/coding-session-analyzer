//go:build !windows

package main

import "syscall"

// detachAttr gives the backgrounded ship its own session. Without it the child stays in the hook's
// process group, and SessionEnd fires exactly when Claude Code (or the closing terminal, via SIGHUP)
// is tearing that group down — which would kill a ship mid-POST.
func detachAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

// lowerPriority makes a detached ship yield the CPU to the user's own work: a first sweep redacts
// gigabytes on several cores. On Linux PRIO_PROCESS reaches only the calling thread, so a detached
// child, which leads its own process group (Setsid), lowers the group: every thread, now and later.
// Run inline (the re-exec failed) it shares the hook's group and leaves it alone. Best-effort.
func lowerPriority() {
	if syscall.Getpgrp() == syscall.Getpid() {
		_ = syscall.Setpriority(syscall.PRIO_PGRP, 0, 10)
		return
	}
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, 10)
}
