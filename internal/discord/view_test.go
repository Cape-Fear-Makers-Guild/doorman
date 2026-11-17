// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

func TestHumanDuration(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "0s"},
		{42 * time.Second, "42s"},
		{90 * time.Second, "1m"},
		{2*time.Hour + 30*time.Minute, "2h"},
		{72 * time.Hour, "3d"},
	}
	for _, c := range cases {
		if got := humanDuration(c.d); got != c.want {
			t.Errorf("humanDuration(%s) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestBotLine(t *testing.T) {
	got := botLine(Snapshot{Uptime: 2 * time.Hour, GatewayLatency: 42 * time.Millisecond, Version: "abc1234"})
	if want := "up 2h · gateway 42ms · abc1234"; got != want {
		t.Errorf("botLine = %q, want %q", got, want)
	}

	// Before the first heartbeat there's no latency to report, and just after a
	// reconnect discordgo can hand back a nonsense one. Neither should print.
	for _, latency := range []time.Duration{0, -time.Second, 5000 * time.Hour} {
		if got := botLine(Snapshot{Uptime: time.Minute, GatewayLatency: latency, Version: "dev"}); strings.Contains(got, "gateway") {
			t.Errorf("botLine with latency %s = %q, want no gateway figure", latency, got)
		}
	}
}

func TestModeLine(t *testing.T) {
	if got := modeLine(Snapshot{Mode: "sync"}); got != "sync" {
		t.Errorf("modeLine = %q", got)
	}
	if got := modeLine(Snapshot{Mode: "check", Reconciling: true}); got != "check · pass running now" {
		t.Errorf("modeLine while running = %q", got)
	}
	if got := modeLine(Snapshot{}); got != "unknown" {
		t.Errorf("modeLine with no mode = %q", got)
	}
}

func TestMembersLine(t *testing.T) {
	// A clean snapshot mentions neither problems nor orphans.
	if got := membersLine(Snapshot{Members: 87, ActiveMembers: 84}); got != "84 active of 87" {
		t.Errorf("membersLine = %q", got)
	}
	got := membersLine(Snapshot{Members: 87, ActiveMembers: 84, Problems: 4, Unmatched: 1})
	if want := "84 active of 87 · 4 problems · 1 unmatched record"; got != want {
		t.Errorf("membersLine = %q, want %q", got, want)
	}
}

func TestLastRunLine(t *testing.T) {
	// No pass recorded: viewer mode explains why that's expected, since some
	// other process is the one that runs passes.
	if got := lastRunLine(Snapshot{Mode: "viewer"}); !strings.Contains(got, "another process") {
		t.Errorf("lastRunLine viewer/no-run = %q", got)
	}
	if got := lastRunLine(Snapshot{Mode: "sync"}); got != "none yet" {
		t.Errorf("lastRunLine sync/no-run = %q", got)
	}

	run := domain.ReconcileRun{
		Entitled: 87, Provisioned: 2, Reactivated: 1, Suspended: 3, WelcomeSent: 2,
		DryRun: true,
	}
	got := lastRunLine(Snapshot{Mode: "check", LastRun: &run, LastRunAge: 6 * time.Minute, PendingActions: 3})
	for _, want := range []string{"6m ago", "read-only", "no errors", "87 entitled", "3 pending actions"} {
		if !strings.Contains(got, want) {
			t.Errorf("lastRunLine = %q, want it to contain %q", got, want)
		}
	}

	run.DryRun = false
	run.Errors = 1
	got = lastRunLine(Snapshot{Mode: "sync", LastRun: &run, PendingActions: 0})
	for _, want := range []string{"applied", "1 error", "0 pending actions"} {
		if !strings.Contains(got, want) {
			t.Errorf("lastRunLine applied = %q, want it to contain %q", got, want)
		}
	}
}
