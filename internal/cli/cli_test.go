// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/cfmakers/doorman/internal/config"
	"github.com/spf13/cobra"
)

// clearConfigEnv blanks every env var config reads so a stray value in the
// developer's shell can't change what Load/LoadForServe report as missing.
func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"WIX_API_KEY", "WIX_SITE_ID",
		"GOOGLE_SA_JSON_PATH", "GOOGLE_IMPERSONATE", "WORKSPACE_DOMAIN",
		"UNIFI_BASE_URL", "UNIFI_BEARER_TOKEN", "UNIFI_BASE_ACCESS_POLICY_ID", "UNIFI_TLS_INSECURE", "UNIFI_TLS_PIN_CERT_PATH", "UNIFI_TLS_INSECURE_SKIP_VERIFY",
		"STATE_DB_PATH", "POLL_INTERVAL", "RECONCILE_APPLY", "RECONCILE_MODE", "LOG_LEVEL",
		"WEB_ADDR", "WEB_USERNAME", "WEB_PASSWORD", "WEB_ENDING_SOON_DAYS", "MAX_SUSPEND_PER_PASS", "MAX_PROVISION_PER_PASS", "DASHBOARD_URL",
		"DISCORD_BOT_TOKEN", "DISCORD_GUILD_ID", "DISCORD_CHANNEL_ID", "HEARTBEAT_URL",
	} {
		t.Setenv(k, "")
	}
}

func TestNewLogger_LevelMapping(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		level        string
		enabled      slog.Level
		notEnabled   slog.Level
		hasNotEnable bool
	}{
		{level: "debug", enabled: slog.LevelDebug},
		{level: "info", enabled: slog.LevelInfo, notEnabled: slog.LevelDebug, hasNotEnable: true},
		{level: "warn", enabled: slog.LevelWarn, notEnabled: slog.LevelInfo, hasNotEnable: true},
		{level: "error", enabled: slog.LevelError, notEnabled: slog.LevelWarn, hasNotEnable: true},
		{level: "BOGUS", enabled: slog.LevelInfo, notEnabled: slog.LevelDebug, hasNotEnable: true}, // defaults to info
		{level: "WARN", enabled: slog.LevelWarn, notEnabled: slog.LevelInfo, hasNotEnable: true},   // case-insensitive
	}
	for _, tt := range tests {
		t.Run(tt.level, func(t *testing.T) {
			lg := newLogger(tt.level)
			if lg == nil {
				t.Fatal("newLogger returned nil")
			}
			if !lg.Enabled(ctx, tt.enabled) {
				t.Errorf("level %q: expected %v to be enabled", tt.level, tt.enabled)
			}
			if tt.hasNotEnable && lg.Enabled(ctx, tt.notEnabled) {
				t.Errorf("level %q: did not expect %v to be enabled", tt.level, tt.notEnabled)
			}
		})
	}
}

func TestNewRootCmd_Wiring(t *testing.T) {
	root := NewRootCmd()
	if root.Use != "doorman" {
		t.Errorf("root.Use = %q, want doorman", root.Use)
	}
	if !root.SilenceUsage || !root.SilenceErrors {
		t.Error("root should silence usage and errors")
	}

	var visible []string
	for _, c := range root.Commands() {
		if !c.Hidden {
			visible = append(visible, c.Name())
		}
	}
	if len(visible) != 1 || visible[0] != "serve" {
		t.Errorf("visible commands = %v, want [serve]", visible)
	}

	run := findCommand(t, root, "run")
	if !run.Hidden {
		t.Error("run stub should be hidden")
	}
}

// TestPersistentPreRun_ServeNeedsWebConfig exercises root.PersistentPreRunE:
// serve goes through config.LoadForServe, which needs WEB_ADDR/WEB_PASSWORD.
func TestPersistentPreRun_ServeNeedsWebConfig(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"serve needs web addr", []string{"serve"}, "WEB_ADDR"},
		{"serve needs web password", []string{"serve"}, "WEB_PASSWORD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearConfigEnv(t)
			root := NewRootCmd()
			root.SetArgs(tt.args)
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)
			err := root.Execute()
			if err == nil {
				t.Fatalf("expected a config error for %v", tt.args)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to mention %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// TestRunStub_SkipsConfigAndPrintsRemovalMessage covers the scenario the hidden
// `run` stub exists for: a deployment still pinned to `command: ["run"]` with
// only the old integration env vars set (no WEB_ADDR/WEB_PASSWORD) must get the
// removal message, not a config error, or it would crash-loop under
// `restart: unless-stopped`.
func TestRunStub_SkipsConfigAndPrintsRemovalMessage(t *testing.T) {
	clearConfigEnv(t)
	root := NewRootCmd()
	root.SetArgs([]string{"run"})
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	err := root.Execute()
	want := "doorman run was removed; use doorman serve --mode=sync"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

// TestServe_ReadOnlyConfigLoads confirms the read-only serve path: with WEB_ADDR +
// WEB_PASSWORD set but no Wix/Google/UniFi vars, PersistentPreRunE's LoadForServe
// must succeed (no integration config required) and stash the web settings on the
// app. We drive PersistentPreRunE directly so RunE never tries to bind a socket.
func TestServe_ReadOnlyConfigLoads(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("WEB_ADDR", "127.0.0.1:0")
	t.Setenv("WEB_PASSWORD", "hunter2")

	root, a := newRootCmd()
	serve := findCommand(t, root, "serve")

	if err := root.PersistentPreRunE(serve, nil); err != nil {
		t.Fatalf("serve config should load read-only, got: %v", err)
	}
	if a.cfg.HasIntegrationConfig() {
		t.Error("expected no integration config with only web vars set")
	}
	if a.cfg.Mode != config.ModeViewer {
		t.Errorf("Mode = %q, want %q", a.cfg.Mode, config.ModeViewer)
	}
	if a.cfg.WebAddr != "127.0.0.1:0" || a.cfg.WebPassword != "hunter2" {
		t.Errorf("web config not loaded: addr=%q pass set=%v", a.cfg.WebAddr, a.cfg.WebPassword != "")
	}
	if a.log == nil {
		t.Error("logger was not built")
	}
}

// TestServe_DefaultsToViewerEvenWithCredentials is the cli-level regression
// test for the requested behavior change: `doorman serve` with every
// Wix/Google/UniFi env var set, but no --mode flag and no RECONCILE_MODE,
// still resolves to viewer mode rather than silently reconciling.
func TestServe_DefaultsToViewerEvenWithCredentials(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("WEB_ADDR", "127.0.0.1:0")
	t.Setenv("WEB_PASSWORD", "hunter2")
	for _, kv := range [][2]string{
		{"WIX_API_KEY", "x"}, {"WIX_SITE_ID", "x"},
		{"GOOGLE_SA_JSON_PATH", "x"}, {"GOOGLE_IMPERSONATE", "x"}, {"WORKSPACE_DOMAIN", "x"},
		{"UNIFI_BASE_URL", "x"}, {"UNIFI_BEARER_TOKEN", "x"}, {"UNIFI_BASE_ACCESS_POLICY_ID", "x"},
	} {
		t.Setenv(kv[0], kv[1])
	}

	root, a := newRootCmd()
	serve := findCommand(t, root, "serve")

	if err := root.PersistentPreRunE(serve, nil); err != nil {
		t.Fatalf("serve config should load, got: %v", err)
	}
	if !a.cfg.HasIntegrationConfig() {
		t.Fatal("test setup broken: expected full integration config")
	}
	if a.cfg.Mode != config.ModeViewer {
		t.Errorf("Mode = %q, want %q (default must stay viewer even with credentials present)", a.cfg.Mode, config.ModeViewer)
	}
	if a.cfg.Apply {
		t.Error("Apply = true, want false in default viewer mode")
	}
}

func findCommand(t *testing.T, root *cobra.Command, name string) *cobra.Command {
	t.Helper()
	for _, c := range root.Commands() {
		if c.Name() == name {
			return c
		}
	}
	t.Fatalf("command %q not found", name)
	return nil
}

// The Discord bot needs all three of its settings together. A partial
// configuration must start no bot — never a bot with half its access controls
// applied — and must never stop `serve` itself from starting.
func TestMissingDiscordConfig(t *testing.T) {
	const (
		tok = "token"
		gld = "guild"
		chn = "channel"
	)
	cases := []struct {
		name              string
		token, guild, chn string
		want              []string
	}{
		{"fully configured", tok, gld, chn, nil},
		{"nothing set", "", "", "", []string{"DISCORD_BOT_TOKEN", "DISCORD_GUILD_ID", "DISCORD_CHANNEL_ID"}},
		{"no channel", tok, gld, "", []string{"DISCORD_CHANNEL_ID"}},
		{"no guild", tok, "", chn, []string{"DISCORD_GUILD_ID"}},
		{"no token", "", gld, chn, []string{"DISCORD_BOT_TOKEN"}},
		{"whitespace is not a value", tok, "  ", chn, []string{"DISCORD_GUILD_ID"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := missingDiscordConfig(&config.Config{
				DiscordBotToken:  tc.token,
				DiscordGuildID:   tc.guild,
				DiscordChannelID: tc.chn,
			})
			if len(got) != len(tc.want) {
				t.Fatalf("missing = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("missing[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestLiveIntegrations(t *testing.T) {
	cases := []struct {
		google, welcome bool
		want            string
	}{
		{true, true, "wix, unifi, google, welcome_email"},
		{true, false, "wix, unifi, google"},
		{false, true, "wix, unifi"},
		{false, false, "wix, unifi"},
	}
	for _, tc := range cases {
		cfg := &config.Config{GoogleProvisioning: tc.google, WelcomeEmail: tc.welcome}
		if got := liveIntegrations(cfg); got != tc.want {
			t.Errorf("google=%v welcome=%v: got %q, want %q", tc.google, tc.welcome, got, tc.want)
		}
	}
}
