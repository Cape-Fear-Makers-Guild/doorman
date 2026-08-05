// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import "testing"

// allIntegrationVars are the Wix/Google/UniFi env vars Load always requires and
// LoadForServe requires all-or-nothing.
var allIntegrationVars = []string{
	"WIX_API_KEY", "WIX_SITE_ID", "GOOGLE_SA_JSON_PATH", "GOOGLE_IMPERSONATE",
	"WORKSPACE_DOMAIN", "UNIFI_BASE_URL", "UNIFI_BEARER_TOKEN", "UNIFI_BASE_ACCESS_POLICY_ID",
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range append(append([]string{}, allIntegrationVars...),
		"WEB_ADDR", "WEB_USERNAME", "WEB_PASSWORD", "WEB_ENDING_SOON_DAYS",
		"POLL_INTERVAL", "RECONCILE_APPLY", "LINKS_APPLY", "UNIFI_TLS_INSECURE", "STATE_DB_PATH", "LOG_LEVEL") {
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

	cfg, err := LoadForServe()
	if err != nil {
		t.Fatalf("LoadForServe() with no integration vars: %v", err)
	}
	if cfg.HasIntegrationConfig() {
		t.Error("HasIntegrationConfig() = true, want false")
	}
}

func TestLoadForServe_ReconcilesWithFullIntegrationVars(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")
	setAllIntegrationVars(t)

	cfg, err := LoadForServe()
	if err != nil {
		t.Fatalf("LoadForServe() with full config: %v", err)
	}
	if !cfg.HasIntegrationConfig() {
		t.Error("HasIntegrationConfig() = false, want true")
	}
}

func TestLoadForServe_RejectsPartialIntegrationVars(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")
	t.Setenv("WIX_API_KEY", "x") // only one of eight

	if _, err := LoadForServe(); err == nil {
		t.Fatal("expected error for partial integration config")
	}
}

func TestLoadForServe_RequiresWebAddrAndPassword(t *testing.T) {
	clearEnv(t)
	if _, err := LoadForServe(); err == nil {
		t.Fatal("expected error with no WEB_ADDR/WEB_PASSWORD")
	}

	t.Setenv("WEB_ADDR", ":8080")
	if _, err := LoadForServe(); err == nil {
		t.Fatal("expected error with no WEB_PASSWORD")
	}
}

func TestLinksApply_DerivedFromEitherFlag(t *testing.T) {
	cases := []struct {
		name           string
		reconcileApply string
		linksApply     string
		wantApply      bool
		wantLinksApply bool
	}{
		{"neither set", "", "", false, false},
		{"only LINKS_APPLY", "", "true", false, true},
		{"only RECONCILE_APPLY", "true", "", true, true},
		{"both set", "true", "true", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("WEB_ADDR", ":8080")
			t.Setenv("WEB_PASSWORD", "secret")
			if tc.reconcileApply != "" {
				t.Setenv("RECONCILE_APPLY", tc.reconcileApply)
			}
			if tc.linksApply != "" {
				t.Setenv("LINKS_APPLY", tc.linksApply)
			}

			cfg, err := LoadForServe()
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

	cfg, err := LoadForServe()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebUsername != "admin" {
		t.Errorf("WebUsername default = %q, want admin", cfg.WebUsername)
	}
	if cfg.WebEndingSoonDays != 14 {
		t.Errorf("WebEndingSoonDays default = %d, want 14", cfg.WebEndingSoonDays)
	}
}
