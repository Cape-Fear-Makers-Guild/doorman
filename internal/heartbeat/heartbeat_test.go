// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package heartbeat

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestNilAndEmptyAreDisabled(t *testing.T) {
	var p *Pinger
	p.Success(context.Background()) // must not panic
	p.Fail(context.Background())
	if p.Enabled() {
		t.Fatal("nil pinger reports enabled")
	}
	if New("  ", nil) != nil {
		t.Fatal("blank URL should yield a nil pinger")
	}
}

func TestSuccessAndFailPaths(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
	}))
	defer srv.Close()

	p := New(srv.URL+"/ping/abc/", nil) // trailing slash is trimmed
	p.Success(context.Background())
	p.Fail(context.Background())

	want := []string{"GET /ping/abc", "GET /ping/abc/fail"}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
}

func TestPingStillSentAfterCancel(t *testing.T) {
	var hit atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Store(true) }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	New(srv.URL, nil).Success(ctx)
	if !hit.Load() {
		t.Fatal("ping skipped on a canceled context")
	}
}

func TestFailureIsLoggedWithoutURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	secret := srv.URL + "/ping/s3cret-uuid"
	srv.Close() // connection refused from here on

	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	New(secret, log).Success(context.Background())

	out := buf.String()
	if !strings.Contains(out, "heartbeat ping failed") {
		t.Fatalf("expected a failure log line, got %q", out)
	}
	if strings.Contains(out, "s3cret") || strings.Contains(out, srv.URL) {
		t.Fatalf("log leaked the heartbeat URL: %q", out)
	}
}

func TestNon2xxIsLogged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	var buf bytes.Buffer
	New(srv.URL, slog.New(slog.NewTextHandler(&buf, nil))).Success(context.Background())
	if !strings.Contains(buf.String(), "status=404") {
		t.Fatalf("expected status in log, got %q", buf.String())
	}
}
