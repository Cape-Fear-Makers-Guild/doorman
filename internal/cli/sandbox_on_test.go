// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build sandbox

package cli

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/cfmakers/doorman/internal/config"
	"github.com/cfmakers/doorman/internal/store"
)

// Build wires the scenario into the engine: the scenario's settings fill what
// env left unset, env wins where it's set, the heartbeat is ignored, and a
// pass runs cleanly against the fakes.
func TestSandboxBuild(t *testing.T) {
	t.Setenv("WEB_ADDR", ":0")
	t.Setenv("WEB_PASSWORD", "x")
	t.Setenv("WORKSPACE_DOMAIN", "env.example")
	t.Setenv("HEARTBEAT_URL", "https://hc.example/ping/secret")
	t.Setenv("STATE_DB_PATH", "")
	cfg, err := config.LoadForServe(config.ServeFlags{Sandbox: true})
	if err != nil {
		t.Fatal(err)
	}
	a := &app{cfg: cfg, log: slog.New(slog.NewTextHandler(io.Discard, nil)), sandboxScenario: "default"}
	if err := sandboxImpl.Prepare(a); err != nil {
		t.Fatal(err)
	}
	if a.cfg.StateDBPath == "/data/doorman.db" {
		t.Error("sandbox kept the production database path")
	}
	st := store.NewMemory()
	sb, err := sandboxImpl.Build(context.Background(), a, st)
	if err != nil {
		t.Fatal(err)
	}
	if a.cfg.WorkspaceDomain != "env.example" {
		t.Errorf("domain = %q, want the env value", a.cfg.WorkspaceDomain)
	}
	if a.cfg.UnifiBaseAccessPolicyID != "policy-members" || len(a.cfg.UnifiGoogleRoles) != 1 {
		t.Errorf("scenario settings not applied: policy=%q roles=%v", a.cfg.UnifiBaseAccessPolicyID, a.cfg.UnifiGoogleRoles)
	}
	if a.cfg.HeartbeatURL != "" {
		t.Error("heartbeat not ignored")
	}
	sum, err := sb.deps.engine.ReconcileOnce(context.Background(), false)
	if err != nil || sum.Errors != 0 {
		t.Fatalf("pass: %v %v", err, sum.ErrorMessages)
	}
	if sb.web == nil || sb.now == nil || sb.post == nil || sb.attachBot == nil {
		t.Error("sandbox env incomplete")
	}
}
