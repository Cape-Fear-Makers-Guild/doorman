// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"strings"
	"testing"
)

// allIntegrationVars are the Wix/Google/UniFi env vars Load always requires and
// LoadForServe requires all-or-nothing for check/sync mode.
var allIntegrationVars = []string{
	"WIX_API_KEY", "WIX_SITE_ID", "GOOGLE_SA_JSON_PATH", "GOOGLE_IMPERSONATE",
	"WORKSPACE_DOMAIN", "UNIFI_BASE_URL", "UNIFI_BEARER_TOKEN", "UNIFI_BASE_ACCESS_POLICY_ID",
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range append(append([]string{}, allIntegrationVars...),
		"WEB_ADDR", "WEB_USERNAME", "WEB_PASSWORD", "WEB_ENDING_SOON_DAYS", "MAX_SUSPEND_PER_PASS", "MAX_PROVISION_PER_PASS", "DASHBOARD_URL",
		"POLL_INTERVAL", "RECONCILE_APPLY", "RECONCILE_MODE", "LINKS_APPLY", "UNIFI_TLS_INSECURE", "UNIFI_TLS_PIN_CERT_PATH", "UNIFI_TLS_INSECURE_SKIP_VERIFY",
		"UNIFI_CONSOLE_URL", "STATE_DB_PATH", "LOG_LEVEL",
		"DISCORD_BOT_TOKEN", "DISCORD_GUILD_ID", "DISCORD_CHANNEL_ID",
		"GOOGLE_PROVISIONING", "WELCOME_EMAIL", "HEARTBEAT_URL",
		"WAIVERFOREVER_API_KEY", "WAIVERFOREVER_TEMPLATE_ID", "WAIVERFOREVER_FIELD_NAME", "WAIVERFOREVER_FIELD_DOB",
		"WAIVERFOREVER_FIELD_EMAIL", "WAIVERFOREVER_FIELD_ADDRESS", "WAIVERFOREVER_FIELD_PIN") {
		t.Setenv(k, "")
	}
}

func setAllIntegrationVars(t *testing.T) {
	t.Helper()
	for _, k := range allIntegrationVars {
		t.Setenv(k, "x")
	}
}

func TestLoad_RequiresAllIntegrationVars(t *testing.T) {
	clearEnv(t)
	if _, err := Load(); err == nil {
		t.Fatal("expected error with no env set")
	}

	setAllIntegrationVars(t)
	if _, err := Load(); err != nil {
		t.Fatalf("Load() with full config: %v", err)
	}
}

func TestLoadForServe_ReadOnlyWithNoIntegrationVars(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")

	cfg, err := LoadForServe(ServeFlags{})
	if err != nil {
		t.Fatalf("LoadForServe() with no integration vars: %v", err)
	}
	if cfg.HasIntegrationConfig() {
		t.Error("HasIntegrationConfig() = true, want false")
	}
	if cfg.Mode != ModeViewer {
		t.Errorf("Mode = %q, want %q", cfg.Mode, ModeViewer)
	}
}

// TestLoadForServe_DefaultsToViewerEvenWithFullIntegrationVars is the
// regression test for the key behavior change: unlike Load/HasIntegrationConfig
// gating elsewhere, serve's default mode is unconditionally viewer — having
// every Wix/Google/UniFi var set does NOT bump the default to check.
func TestLoadForServe_DefaultsToViewerEvenWithFullIntegrationVars(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")
	setAllIntegrationVars(t)

	cfg, err := LoadForServe(ServeFlags{})
	if err != nil {
		t.Fatalf("LoadForServe() with full config, no --mode: %v", err)
	}
	if cfg.Mode != ModeViewer {
		t.Errorf("Mode = %q, want %q (default must stay viewer regardless of credentials)", cfg.Mode, ModeViewer)
	}
	if cfg.Apply {
		t.Error("Apply = true, want false in default viewer mode")
	}
}

// TestLoadForServe_PartialIntegrationVars documents a deliberate behavior
// change from the old "reject partial config" rule: viewer mode (the default)
// ignores Wix/Google/UniFi vars entirely, so a partially-configured
// environment with no explicit --mode now loads fine as viewer rather than
// erroring. An explicit check/sync mode still validates and rejects partial
// config, same as it does for a fully-missing config.
func TestLoadForServe_PartialIntegrationVars(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")
	t.Setenv("WIX_API_KEY", "x") // only one of eight

	cfg, err := LoadForServe(ServeFlags{})
	if err != nil {
		t.Fatalf("LoadForServe() with partial config, default mode: %v", err)
	}
	if cfg.Mode != ModeViewer {
		t.Errorf("Mode = %q, want %q", cfg.Mode, ModeViewer)
	}

	if _, err := LoadForServe(ServeFlags{Mode: "check"}); err == nil {
		t.Fatal("expected error for partial integration config under explicit --mode=check")
	}
}

func TestLoadForServe_RequiresWebAddrAndPassword(t *testing.T) {
	clearEnv(t)
	if _, err := LoadForServe(ServeFlags{}); err == nil {
		t.Fatal("expected error with no WEB_ADDR/WEB_PASSWORD")
	}

	t.Setenv("WEB_ADDR", ":8080")
	if _, err := LoadForServe(ServeFlags{}); err == nil {
		t.Fatal("expected error with no WEB_PASSWORD")
	}
}

func TestResolveMode(t *testing.T) {
	cases := []struct {
		name       string
		flagMode   string
		envMode    string
		creds      bool
		wantMode   Mode
		wantErrSub string
	}{
		{"default viewer, no creds", "", "", false, ModeViewer, ""},
		{"default viewer, with creds", "", "", true, ModeViewer, ""},
		{"explicit check, with creds", "", "check", true, ModeCheck, ""},
		{"explicit sync via flag, with creds", "sync", "", true, ModeSync, ""},
		{"flag wins over env", "sync", "check", true, ModeSync, ""},
		{"check without creds errors", "", "check", false, "", "requires Wix/Google/UniFi credentials"},
		{"sync without creds errors", "sync", "", false, "", "requires Wix/Google/UniFi credentials"},
		{"invalid mode errors", "bogus", "", true, "", "invalid --mode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("WEB_ADDR", ":8080")
			t.Setenv("WEB_PASSWORD", "secret")
			if tc.creds {
				setAllIntegrationVars(t)
			}
			if tc.envMode != "" {
				t.Setenv("RECONCILE_MODE", tc.envMode)
			}

			cfg, err := LoadForServe(ServeFlags{Mode: tc.flagMode})
			if tc.wantErrSub != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantErrSub)
				}
				if !strings.Contains(err.Error(), tc.wantErrSub) {
					t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErrSub)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadForServe(): %v", err)
			}
			if cfg.Mode != tc.wantMode {
				t.Errorf("Mode = %q, want %q", cfg.Mode, tc.wantMode)
			}
		})
	}
}

// TestServeIgnoresReconcileApply documents that RECONCILE_APPLY/--apply no
// longer influence serve's mode at all — --mode/RECONCILE_MODE are the only
// way in. A stray RECONCILE_APPLY=true left over in someone's environment is
// silently ignored rather than erroring or implying sync.
func TestServeIgnoresReconcileApply(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")
	setAllIntegrationVars(t)
	t.Setenv("RECONCILE_APPLY", "true")

	cfg, err := LoadForServe(ServeFlags{})
	if err != nil {
		t.Fatalf("LoadForServe(): %v", err)
	}
	if cfg.Mode != ModeViewer {
		t.Errorf("Mode = %q, want %q (RECONCILE_APPLY must not affect serve's mode)", cfg.Mode, ModeViewer)
	}
	if cfg.Apply {
		t.Error("Apply = true, want false — RECONCILE_APPLY is ignored by serve")
	}
}

func TestLinksApply_DerivedFromModeAndLinksApplyEnv(t *testing.T) {
	cases := []struct {
		name           string
		mode           string
		linksApply     string
		wantApply      bool
		wantLinksApply bool
	}{
		{"neither set", "", "", false, false},
		{"only LINKS_APPLY", "", "true", false, true},
		{"mode=sync implies both", "sync", "", true, true},
		{"mode=sync and LINKS_APPLY both set", "sync", "true", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("WEB_ADDR", ":8080")
			t.Setenv("WEB_PASSWORD", "secret")
			setAllIntegrationVars(t) // mode=sync requires credentials
			if tc.linksApply != "" {
				t.Setenv("LINKS_APPLY", tc.linksApply)
			}

			cfg, err := LoadForServe(ServeFlags{Mode: tc.mode})
			if err != nil {
				t.Fatalf("LoadForServe(): %v", err)
			}
			if cfg.Apply != tc.wantApply {
				t.Errorf("Apply = %v, want %v", cfg.Apply, tc.wantApply)
			}
			if cfg.LinksApply != tc.wantLinksApply {
				t.Errorf("LinksApply = %v, want %v", cfg.LinksApply, tc.wantLinksApply)
			}
		})
	}
}

func TestWebDefaults(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")

	cfg, err := LoadForServe(ServeFlags{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebUsername != "admin" {
		t.Errorf("WebUsername default = %q, want admin", cfg.WebUsername)
	}
	if cfg.WebEndingSoonDays != 14 {
		t.Errorf("WebEndingSoonDays default = %d, want 14", cfg.WebEndingSoonDays)
	}
	if cfg.UnifiConsoleURL != "" {
		t.Errorf("UnifiConsoleURL default = %q, want empty (optional, not required)", cfg.UnifiConsoleURL)
	}
}

// TestUnifiConsoleURL_OptionalAndTrimmed covers issue #64's "open in UniFi
// Access" member-detail link: UNIFI_CONSOLE_URL is never required (not part of
// integrationVars/HasIntegrationConfig, even in check/sync mode), and a
// trailing slash is trimmed so deeplink.go can append "/access/..." without
// producing a doubled slash.
func TestUnifiConsoleURL_OptionalAndTrimmed(t *testing.T) {
	clearEnv(t)
	setAllIntegrationVars(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")
	t.Setenv("RECONCILE_MODE", "sync")

	if _, err := LoadForServe(ServeFlags{}); err != nil {
		t.Fatalf("LoadForServe with no UNIFI_CONSOLE_URL: %v", err)
	}

	t.Setenv("UNIFI_CONSOLE_URL", "https://unifi.ui.com/consoles/abc123/")
	cfg, err := LoadForServe(ServeFlags{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UnifiConsoleURL != "https://unifi.ui.com/consoles/abc123" {
		t.Errorf("UnifiConsoleURL = %q, want trailing slash trimmed", cfg.UnifiConsoleURL)
	}
}

// The Discord bot is opt-in: unset vars must load cleanly (bot disabled), and
// set ones must survive into the config without becoming required.
func TestLoadForServe_DiscordIsOptional(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")

	cfg, err := LoadForServe(ServeFlags{})
	if err != nil {
		t.Fatalf("LoadForServe() with no Discord vars: %v", err)
	}
	if cfg.DiscordBotToken != "" || cfg.DiscordGuildID != "" {
		t.Errorf("Discord config = %q/%q, want both empty", cfg.DiscordBotToken, cfg.DiscordGuildID)
	}

	t.Setenv("DISCORD_BOT_TOKEN", "token")
	t.Setenv("DISCORD_GUILD_ID", "123")
	t.Setenv("DISCORD_CHANNEL_ID", "456")
	cfg, err = LoadForServe(ServeFlags{})
	if err != nil {
		t.Fatalf("LoadForServe() with Discord vars: %v", err)
	}
	if cfg.DiscordBotToken != "token" || cfg.DiscordGuildID != "123" || cfg.DiscordChannelID != "456" {
		t.Errorf("Discord config = %q/%q/%q, want token/123/456",
			cfg.DiscordBotToken, cfg.DiscordGuildID, cfg.DiscordChannelID)
	}
}

// An incomplete Discord configuration must never stop serve from starting: the
// dashboard and reconcile loop are the job, and the bot is an optional extra.
// Deciding whether to start one is cli/serve.go's call, not config's.
func TestLoadForServe_PartialDiscordConfigStillLoads(t *testing.T) {
	for _, tc := range []struct{ name, token, guild, channel string }{
		{"token only", "token", "", ""},
		{"token and guild", "token", "123", ""},
		{"token and channel", "token", "", "456"},
		{"guild and channel, no token", "", "123", "456"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("WEB_ADDR", ":8080")
			t.Setenv("WEB_PASSWORD", "secret")
			t.Setenv("DISCORD_BOT_TOKEN", tc.token)
			t.Setenv("DISCORD_GUILD_ID", tc.guild)
			t.Setenv("DISCORD_CHANNEL_ID", tc.channel)

			if _, err := LoadForServe(ServeFlags{}); err != nil {
				t.Errorf("LoadForServe() = %v, want no error", err)
			}
		})
	}
}

// Issue #120: GOOGLE_PROVISIONING and WELCOME_EMAIL default on (today's
// behaviour), take on/off (or a bool), and reject anything else. The welcome
// email is only live when Google provisioning is too, since it carries a
// Google login.
func TestFeatureSwitches(t *testing.T) {
	cases := []struct {
		google, welcome         string
		wantGoogle, wantWelcome bool
		wantLive                bool
	}{
		{"", "", true, true, true},
		{"on", "on", true, true, true},
		{"off", "", false, true, false},
		{"", "off", true, false, false},
		{"OFF", "Off", false, false, false},
		{"false", "true", false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.google+"/"+tc.welcome, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("WEB_ADDR", ":8080")
			t.Setenv("WEB_PASSWORD", "secret")
			t.Setenv("GOOGLE_PROVISIONING", tc.google)
			t.Setenv("WELCOME_EMAIL", tc.welcome)
			cfg, err := LoadForServe(ServeFlags{})
			if err != nil {
				t.Fatal(err)
			}
			if cfg.GoogleProvisioning != tc.wantGoogle || cfg.WelcomeEmail != tc.wantWelcome {
				t.Errorf("google=%v welcome=%v, want %v/%v",
					cfg.GoogleProvisioning, cfg.WelcomeEmail, tc.wantGoogle, tc.wantWelcome)
			}
			if cfg.WelcomeEmailLive() != tc.wantLive {
				t.Errorf("WelcomeEmailLive = %v, want %v", cfg.WelcomeEmailLive(), tc.wantLive)
			}
		})
	}
}

func TestFeatureSwitches_Invalid(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")
	t.Setenv("GOOGLE_PROVISIONING", "maybe")
	t.Setenv("WELCOME_EMAIL", "nah")
	_, err := LoadForServe(ServeFlags{})
	if err == nil {
		t.Fatal("want an error for invalid switches")
	}
	for _, want := range []string{"GOOGLE_PROVISIONING", "WELCOME_EMAIL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}

// TestGuardAndDashboardURL covers issue #114's settings: the mass-creation
// guard's floor, and the optional dashboard URL the Discord bot links to.
func TestGuardAndDashboardURL(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")

	cfg, err := LoadForServe(ServeFlags{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxProvisionPerPass != 5 || cfg.DashboardURL != "" {
		t.Errorf("defaults: MaxProvisionPerPass=%d DashboardURL=%q, want 5 and empty", cfg.MaxProvisionPerPass, cfg.DashboardURL)
	}

	t.Setenv("MAX_PROVISION_PER_PASS", "12")
	t.Setenv("DASHBOARD_URL", " https://doorman.example.ts.net/ ")
	if cfg, err = LoadForServe(ServeFlags{}); err != nil {
		t.Fatal(err)
	}
	if cfg.MaxProvisionPerPass != 12 || cfg.DashboardURL != "https://doorman.example.ts.net" {
		t.Errorf("set: MaxProvisionPerPass=%d DashboardURL=%q, want 12 and the trimmed URL", cfg.MaxProvisionPerPass, cfg.DashboardURL)
	}

	for _, bad := range []string{"doorman.example.ts.net", "ftp://doorman", "https://"} {
		t.Setenv("DASHBOARD_URL", bad)
		if _, err := LoadForServe(ServeFlags{}); err == nil || !strings.Contains(err.Error(), "DASHBOARD_URL") {
			t.Errorf("DASHBOARD_URL=%q: err = %v, want a DASHBOARD_URL problem", bad, err)
		}
	}
	t.Setenv("DASHBOARD_URL", "")
	t.Setenv("MAX_PROVISION_PER_PASS", "many")
	if _, err := LoadForServe(ServeFlags{}); err == nil || !strings.Contains(err.Error(), "MAX_PROVISION_PER_PASS") {
		t.Errorf("bad MAX_PROVISION_PER_PASS: err = %v", err)
	}
}

func TestLoad_Waivers(t *testing.T) {
	clearEnv(t)
	setAllIntegrationVars(t)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WaiversOn() {
		t.Error("waivers on with nothing set")
	}

	t.Setenv("WAIVERFOREVER_API_KEY", "key")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "WAIVERFOREVER_TEMPLATE_ID") {
		t.Errorf("key without template: err = %v", err)
	}

	t.Setenv("WAIVERFOREVER_TEMPLATE_ID", "tmpl")
	t.Setenv("WAIVERFOREVER_FIELD_PIN", "  Door PIN ")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.WaiversOn() || cfg.WaiverFields.PIN != "Door PIN" || cfg.WaiverFields.Name != "" {
		t.Errorf("cfg = on:%v fields:%+v", cfg.WaiversOn(), cfg.WaiverFields)
	}
	for _, st := range cfg.Describe() {
		switch st.Name {
		case "WAIVERFOREVER_API_KEY":
			if st.Value != "set" || !st.Secret {
				t.Errorf("api key described as %+v", st)
			}
		case "WAIVERFOREVER_FIELD_NAME":
			if st.Value != "Name" || st.Source != "default" {
				t.Errorf("default field title described as %+v", st)
			}
		}
	}
}
