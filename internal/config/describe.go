// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"strconv"
	"strings"

	"github.com/cfmakers/doorman/internal/waiverforever"
)

// Setting is one resolved configuration value, as the dashboard's Config page
// lists it.
type Setting struct {
	Name   string // the env var
	Value  string // for a secret, only "set" or "not set"
	Source string // "env", "default", or whatever SetSource recorded
	Secret bool
}

// describeOrder is every setting Describe reports, in display order, with
// how to read its resolved value. secret values are never shown.
var describeOrder = []struct {
	name   string
	secret bool
	value  func(c *Config) string
}{
	{"RECONCILE_MODE", false, func(c *Config) string { return string(c.Mode) }},
	{"WIX_API_KEY", true, func(c *Config) string { return c.WixAPIKey }},
	{"WIX_SITE_ID", false, func(c *Config) string { return c.WixSiteID }},
	{"GOOGLE_SA_JSON_PATH", false, func(c *Config) string { return c.GoogleSAJSONPath }},
	{"GOOGLE_IMPERSONATE", false, func(c *Config) string { return c.GoogleImpersonate }},
	{"WORKSPACE_DOMAIN", false, func(c *Config) string { return c.WorkspaceDomain }},
	{"GOOGLE_PROVISIONING", false, func(c *Config) string { return onOff(c.GoogleProvisioning) }},
	{"WELCOME_EMAIL", false, func(c *Config) string { return onOff(c.WelcomeEmail) }},
	{"UNIFI_BASE_URL", false, func(c *Config) string { return c.UnifiBaseURL }},
	{"UNIFI_BEARER_TOKEN", true, func(c *Config) string { return c.UnifiBearerToken }},
	{"UNIFI_BASE_ACCESS_POLICY_ID", false, func(c *Config) string { return c.UnifiBaseAccessPolicyID }},
	{"UNIFI_TLS_PIN_CERT_PATH", false, func(c *Config) string { return c.UnifiTLS.PinCertPath }},
	{"UNIFI_TLS_INSECURE_SKIP_VERIFY", false, func(c *Config) string { return strconv.FormatBool(c.UnifiTLS.InsecureSkipVerify) }},
	{"UNIFI_GOOGLE_ROLES", false, func(c *Config) string { return strings.Join(c.UnifiGoogleRoles, ", ") }},
	{"UNIFI_CONSOLE_URL", false, func(c *Config) string { return c.UnifiConsoleURL }},
	{"MAX_SUSPEND_PER_PASS", false, func(c *Config) string { return strconv.Itoa(c.MaxSuspendPerPass) }},
	{"MAX_PROVISION_PER_PASS", false, func(c *Config) string { return strconv.Itoa(c.MaxProvisionPerPass) }},
	{"POLL_INTERVAL", false, func(c *Config) string { return c.PollInterval.String() }},
	{"LINKS_APPLY", false, func(c *Config) string { return strconv.FormatBool(c.LinksApply) }},
	{"STATE_DB_PATH", false, func(c *Config) string { return c.StateDBPath }},
	{"LOG_LEVEL", false, func(c *Config) string { return c.LogLevel }},
	{"WEB_ADDR", false, func(c *Config) string { return c.WebAddr }},
	{"WEB_USERNAME", false, func(c *Config) string { return c.WebUsername }},
	{"WEB_PASSWORD", true, func(c *Config) string { return c.WebPassword }},
	{"WEB_ENDING_SOON_DAYS", false, func(c *Config) string { return strconv.Itoa(c.WebEndingSoonDays) }},
	{"DASHBOARD_URL", false, func(c *Config) string { return c.DashboardURL }},
	{"DISCORD_BOT_TOKEN", true, func(c *Config) string { return c.DiscordBotToken }},
	{"DISCORD_GUILD_ID", false, func(c *Config) string { return c.DiscordGuildID }},
	{"DISCORD_CHANNEL_ID", false, func(c *Config) string { return c.DiscordChannelID }},
	{"WAIVERFOREVER_API_KEY", true, func(c *Config) string { return c.WaiverForeverAPIKey }},
	{"WAIVERFOREVER_TEMPLATE_ID", false, func(c *Config) string { return c.WaiverForeverTemplateID }},
	{"WAIVERFOREVER_FIELD_NAME", false, func(c *Config) string { return waiverField(c.WaiverFields.Name, waiverforever.DefaultFields().Name) }},
	{"WAIVERFOREVER_FIELD_DOB", false, func(c *Config) string { return waiverField(c.WaiverFields.DOB, waiverforever.DefaultFields().DOB) }},
	{"WAIVERFOREVER_FIELD_EMAIL", false, func(c *Config) string { return waiverField(c.WaiverFields.Email, waiverforever.DefaultFields().Email) }},
	{"WAIVERFOREVER_FIELD_ADDRESS", false, func(c *Config) string {
		return waiverField(c.WaiverFields.Address, waiverforever.DefaultFields().Address)
	}},
	{"WAIVERFOREVER_FIELD_PIN", false, func(c *Config) string { return waiverField(c.WaiverFields.PIN, waiverforever.DefaultFields().PIN) }},
	{"WAIVER_PIN_SYNC", false, func(c *Config) string { return onOff(c.WaiverPINSync) }},
	// The heartbeat URL embeds the check's secret.
	{"HEARTBEAT_URL", true, func(c *Config) string { return c.HeartbeatURL }},
}

// waiverField shows a field title override, or the default title it falls
// back to.
func waiverField(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// SetSource records where a setting's value came from when it wasn't simply
// the env var or the default: e.g. "--mode flag" or "sandbox scenario".
func (c *Config) SetSource(name, source string) {
	if c.sources == nil {
		c.sources = map[string]string{}
	}
	c.sources[name] = source
}

// FromEnv reports whether the named env var was set (non-blank) at load time.
func (c *Config) FromEnv(name string) bool {
	return c.fromEnv[name]
}

// Describe lists every setting with its resolved value and source. Secrets
// (API keys, tokens, passwords, the heartbeat URL) report only whether they
// are set, so the result is safe to show on the dashboard.
func (c *Config) Describe() []Setting {
	out := make([]Setting, 0, len(describeOrder))
	for _, d := range describeOrder {
		st := Setting{Name: d.name, Value: d.value(c), Secret: d.secret, Source: "default"}
		if c.fromEnv[d.name] {
			st.Source = "env"
		}
		if src, ok := c.sources[d.name]; ok {
			st.Source = src
		}
		if d.secret {
			if strings.TrimSpace(st.Value) != "" {
				st.Value = "set"
			} else {
				st.Value = "not set"
			}
		}
		out = append(out, st)
	}
	return out
}
