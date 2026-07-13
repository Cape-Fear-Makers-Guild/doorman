// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package store

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// LockExclusive acquires an exclusive, non-blocking OS advisory lock scoped to
// dbPath, so that at most one reconcile-capable process runs against a given
// database at a time. It's meant for entrypoints that mutate the store
// (`doorman run`, `doorman serve` with integration credentials, `doorman
// reconcile-once`), not every process that opens it — a dashboard-only
// `serve` is meant to read a database another process is writing.
//
// The kernel releases the lock automatically on process exit or crash, so
// there's no stale-lockfile cleanup; call the returned release func to give
// it up sooner.
func LockExclusive(dbPath string) (release func() error, err error) {
	f, err := os.OpenFile(dbPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder := "another process"
		if pid, readErr := readLockPID(f); readErr == nil && pid != "" {
			holder = "pid " + pid
		}
		f.Close()
		return nil, fmt.Errorf("another doorman process is already reconciling against %s "+
			"(refusing to run two at once, held by %s): %w", dbPath, holder, err)
	}

	if err := f.Truncate(0); err != nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		return nil, fmt.Errorf("truncate lock file: %w", err)
	}
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0); err != nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		return nil, fmt.Errorf("write pid to lock file: %w", err)
	}

	return func() error {
		defer f.Close()
		return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}, nil
}

// readLockPID reads whatever PID the current lock holder wrote into f, so a
// failed acquisition can name it in the error.
func readLockPID(f *os.File) (string, error) {
	buf := make([]byte, 32)
	n, err := f.ReadAt(buf, 0)
	if n > 0 {
		return strings.TrimSpace(string(buf[:n])), nil
	}
	return "", err
}
