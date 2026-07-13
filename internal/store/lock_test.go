// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package store

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestLockExclusive_SecondAcquireFails(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")

	release, err := LockExclusive(dbPath)
	if err != nil {
		t.Fatalf("first LockExclusive: %v", err)
	}
	defer release()

	_, err = LockExclusive(dbPath)
	if err == nil {
		t.Fatal("second LockExclusive should have failed while the first is held")
	}
	if !strings.Contains(err.Error(), strconv.Itoa(os.Getpid())) {
		t.Errorf("error should name the holding pid %d, got: %v", os.Getpid(), err)
	}
}

func TestLockExclusive_ReleaseThenReacquire(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")

	release, err := LockExclusive(dbPath)
	if err != nil {
		t.Fatalf("first LockExclusive: %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}

	release2, err := LockExclusive(dbPath)
	if err != nil {
		t.Fatalf("LockExclusive after release should succeed: %v", err)
	}
	defer release2()
}
