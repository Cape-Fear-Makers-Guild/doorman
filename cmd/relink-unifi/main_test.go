// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
)

// fakeController serves ListUsers for the given users, requiring the token.
func fakeController(t *testing.T, users []unifi.User) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/developer/users" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"code": "SUCCESS", "data": users})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("UNIFI_BASE_URL", srv.URL)
	t.Setenv("UNIFI_BEARER_TOKEN", "tok")
	t.Setenv("UNIFI_TLS_INSECURE", "")
}

func TestRun_EndToEnd(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "doorman.db")
	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ann := &domain.Member{GoogleEmail: "alee@cfmakers.com", FirstName: "Ann", LastName: "Lee",
		PersonalEmail: "ann@x.com", UnifiUserID: "old-ann", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	bo := &domain.Member{GoogleEmail: "broe@cfmakers.com", FirstName: "Bo", LastName: "Roe",
		UnifiUserID: "old-bo", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberSuspended}
	none := &domain.Member{GoogleEmail: "none@cfmakers.com", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	for _, m := range []*domain.Member{ann, bo, none} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	fakeController(t, []unifi.User{
		{ID: "new-ann", Email: "ANN@x.com", Status: unifi.StatusActive},
		{ID: "new-bo", FirstName: "Bo", LastName: "Roe", Status: unifi.StatusActive},
	})

	runOK := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(append([]string{"-db", dbPath}, args...), &out); err != nil {
			t.Fatalf("run %v: %v\n%s", args, err, out.String())
		}
		if strings.Contains(out.String(), "tok") {
			t.Errorf("output leaks the token:\n%s", out.String())
		}
		return out.String()
	}
	idOf := func(m *domain.Member) string {
		t.Helper()
		st, err := store.OpenSQLite(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		got, err := st.GetByID(ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.UnifiUserID
	}

	// Dry run writes nothing.
	out := runOK()
	if !strings.Contains(out, "old-ann → new-ann  [email]") || !strings.Contains(out, "Dry run") {
		t.Errorf("dry run output:\n%s", out)
	}
	if got := idOf(ann); got != "old-ann" {
		t.Errorf("dry run changed ann's id to %q", got)
	}

	// -apply refuses while doorman holds the lock.
	release, err := store.LockExclusive(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-db", dbPath, "-apply"}, &bytes.Buffer{}); err == nil {
		t.Error("-apply ran while the lock was held")
	}
	release()

	// -apply relinks by email only; Bo's name match is held back.
	runOK("-apply")
	if got := idOf(ann); got != "new-ann" {
		t.Errorf("ann's id = %q, want new-ann", got)
	}
	if got := idOf(bo); got != "old-bo" {
		t.Errorf("bo's id = %q, want unchanged without -include-name-matches", got)
	}
	backups, _ := filepath.Glob(dbPath + ".bak-*")
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want one", backups)
	}
	if fi, err := os.Stat(backups[0]); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("backup stat = %v, %v; want mode 600", fi, err)
	}

	// The name match applies when asked, and is audited too.
	runOK("-apply", "-include-name-matches")
	if got := idOf(bo); got != "new-bo" {
		t.Errorf("bo's id = %q, want new-bo", got)
	}
	st, err = store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := st.ListAuditEntries(ctx, 10)
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("audit entries = %+v, want 2", entries)
	}
	for _, e := range entries {
		if e.Actor != "relink-unifi" || e.Action != "relink_unifi" {
			t.Errorf("audit entry = %+v", e)
		}
	}

	// A further run has nothing to do.
	out = runOK("-apply", "-include-name-matches")
	if !strings.Contains(out, "Nothing to apply") || !strings.Contains(out, "2 already on the controller, 1 with no UniFi id") {
		t.Errorf("re-run output:\n%s", out)
	}
}
