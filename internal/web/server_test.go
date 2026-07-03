// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
)

func newTestServer(t *testing.T) (*httptest.Server, *store.Memory) {
	t.Helper()
	st := store.NewMemory()
	srv, err := New(st, Config{Username: "admin", Password: "secret"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st
}

func TestBasicAuthRejectsMissingAndWrongCreds(t *testing.T) {
	ts, _ := newTestServer(t)

	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no creds: status = %d, want 401", resp.StatusCode)
	}

	req, _ := http.NewRequest("GET", ts.URL+"/", nil)
	req.SetBasicAuth("admin", "wrong")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong password: status = %d, want 401", resp.StatusCode)
	}
}

func TestPagesRenderWithValidAuth(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	member := &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", GoogleUserID: "gid-1",
		UnifiUserID: "uid-1", FirstName: "Jane", LastName: "Smith",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true,
	}
	if err := st.Upsert(ctx, member); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSnapshot(ctx,
		[]domain.MemberStatus{{
			MemberID: member.ID, WixEntitled: true, WixOrderStatus: "ACTIVE", WixPlanName: "Maker",
			GoogleExists: true, UnifiExists: true, UnifiStatus: "ACTIVE", UnifiHasPIN: true,
			Problems: []string{"org_domain_email"}, SnapshotAt: time.Now(),
		}},
		[]domain.UnmatchedEntry{{Source: "unifi", Problem: "orphan_active_door", Label: "Stray Door", SnapshotAt: time.Now()}},
	); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: time.Now(), Duration: 2 * time.Second, Entitled: 1, Provisioned: 1,
	}); err != nil {
		t.Fatal(err)
	}

	get := func(path string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.SetBasicAuth("admin", "secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	for _, path := range []string{"/", "/members", "/members/" + member.ID, "/problems"} {
		resp := get(path)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s: status = %d, want 200", path, resp.StatusCode)
		}
	}

	resp := get("/members")
	defer resp.Body.Close()
	body := new(strings.Builder)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		body.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if !strings.Contains(body.String(), "Jane Smith") {
		t.Errorf("/members did not render the seeded member; body:\n%s", body.String())
	}

	resp2 := get("/members/does-not-exist")
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Errorf("unknown member id: status = %d, want 404", resp2.StatusCode)
	}
}
