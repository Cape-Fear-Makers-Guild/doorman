// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"strings"
	"testing"
)

// Sandbox mode needs no integration vars, and defaults to check mode.
func TestLoadForServe_SandboxNeedsNoIntegrationVars(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")
	c, err := LoadForServe(ServeFlags{Sandbox: true})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Sandbox || c.Mode != ModeCheck || c.Apply {
		t.Errorf("sandbox=%v mode=%s apply=%v, want sandbox check mode", c.Sandbox, c.Mode, c.Apply)
	}
	if c, err := LoadForServe(ServeFlags{Sandbox: true, Mode: "sync"}); err != nil || !c.Apply {
		t.Errorf("sandbox sync: %v, apply=%v", err, c != nil && c.Apply)
	}
}

// A real credential or endpoint makes sandbox mode refuse to start.
func TestLoadForServe_SandboxRefusesRealCredentials(t *testing.T) {
	for _, name := range sandboxRefusedVars {
		t.Run(name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("WEB_ADDR", ":8080")
			t.Setenv("WEB_PASSWORD", "secret")
			t.Setenv(name, "real-value")
			_, err := LoadForServe(ServeFlags{Sandbox: true})
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("err = %v, want a refusal naming %s", err, name)
			}
		})
	}
}

func TestLoadForServe_SandboxRefusesViewer(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "secret")
	if _, err := LoadForServe(ServeFlags{Sandbox: true, Mode: "viewer"}); err == nil {
		t.Error("sandbox viewer mode accepted")
	}
}

// Describe never shows a secret, and says where each value came from.
func TestDescribe_RedactsSecretsAndNamesSources(t *testing.T) {
	clearEnv(t)
	t.Setenv("WEB_ADDR", ":8080")
	t.Setenv("WEB_PASSWORD", "hunter2")
	t.Setenv("HEARTBEAT_URL", "https://hc.example/ping/very-secret")
	t.Setenv("DISCORD_BOT_TOKEN", "tok-secret")
	c, err := LoadForServe(ServeFlags{Mode: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	c.SetSource("WORKSPACE_DOMAIN", "sandbox scenario")
	got := map[string]Setting{}
	for _, s := range c.Describe() {
		got[s.Name] = s
		for _, secret := range []string{"hunter2", "very-secret", "tok-secret"} {
			if strings.Contains(s.Value, secret) {
				t.Errorf("%s shows a secret: %q", s.Name, s.Value)
			}
		}
	}
	for name, want := range map[string]Setting{
		"WEB_PASSWORD":     {Value: "set", Source: "env", Secret: true},
		"HEARTBEAT_URL":    {Value: "set", Source: "env", Secret: true},
		"WIX_API_KEY":      {Value: "not set", Source: "default", Secret: true},
		"WEB_ADDR":         {Value: ":8080", Source: "env"},
		"POLL_INTERVAL":    {Value: "10m0s", Source: "default"},
		"RECONCILE_MODE":   {Value: "viewer", Source: "--mode flag"},
		"WORKSPACE_DOMAIN": {Value: "", Source: "sandbox scenario"},
	} {
		g := got[name]
		if g.Value != want.Value || g.Source != want.Source || g.Secret != want.Secret {
			t.Errorf("%s = %+v, want %+v", name, g, want)
		}
	}
}
