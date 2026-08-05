// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config loads and validates Doorman's runtime configuration from the
// environment. It fails fast: a missing required value is a startup error, not a
// surprise at the first API call.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the fully-resolved runtime configuration. Secret fields hold values,
// not paths (except GoogleSAJSONPath), and must never be logged.
type Config struct {
	// Wix
	WixAPIKey string
	WixSiteID string

	// Google Workspace
	GoogleSAJSONPath  string
	GoogleImpersonate string
	WorkspaceDomain   string

	// UniFi Access
	UnifiBaseURL            string
	UnifiBearerToken        string
	UnifiBaseAccessPolicyID string
	UnifiTLSInsecure        bool

	// Service
	StateDBPath  string
	PollInterval time.Duration
	// Apply gates whether a reconcile pass mutates Google/UniFi. A pass is
	// read-only by default (reads every system, refreshes the snapshot, records
	// the plan, mutates nothing); Apply=true (env RECONCILE_APPLY, or --apply)
	// lets the periodic loop / one-shot pass actually converge the systems.
	Apply bool
	// LinksApply gates whether the /links page may mutate UniFi (correcting a
	// door user's email as part of confirming a name-matched link), independent
	// of the periodic/triggered reconcile loop. It's true if either LINKS_APPLY
	// or RECONCILE_APPLY is true, so full apply mode still implies link apply.
	LinksApply bool
	LogLevel   string

	// Web dashboard (`doorman serve`). WebAddr empty means the dashboard is
	// disabled entirely.
	WebAddr           string
	WebUsername       string
	WebPassword       string
	WebEndingSoonDays int
}

// HasIntegrationConfig reports whether every Wix/Google/UniFi setting needed to
// run the reconcile loop is present. `doorman serve` uses this to decide whether
// it can also reconcile, or must run read-only off the cached snapshot.
func (c *Config) HasIntegrationConfig() bool {
	return len(integrationVars(c).unset) == 0
}

// Load reads configuration from the environment, applies defaults, and validates
// required fields — including the Wix/Google/UniFi integration vars, since every
// command except `serve` needs them to build its clients. The returned error
// aggregates every missing/invalid value so the operator sees all problems at once.
func Load() (*Config, error) {
	c, problems := loadRaw()
	for _, name := range integrationVars(c).unset {
		problems = append(problems, "missing required env "+name)
	}
	return finish(c, problems)
}

// LoadForServe reads configuration for `doorman serve`. Unlike Load, the
// Wix/Google/UniFi integration vars are optional: set none of them and serve
// runs read-only off the cached snapshot (no third-party credentials needed at
// all); set all of them and it also runs the periodic reconcile loop, exactly
// like `doorman run`. Setting only some is treated as a config error rather than
// silently reconciling nothing — a partial setup should fail loudly, not look
// like a working read-only deployment. WEB_ADDR and WEB_PASSWORD are always
// required, since serve with no address or no password would either do nothing
// or expose member data unauthenticated.
func LoadForServe() (*Config, error) {
	c, problems := loadRaw()
	if c.WebAddr == "" {
		problems = append(problems, "missing required env WEB_ADDR")
	}
	if c.WebPassword == "" {
		problems = append(problems, "missing required env WEB_PASSWORD")
	}
	if iv := integrationVars(c); len(iv.unset) > 0 && len(iv.unset) < len(iv.all) {
		problems = append(problems, fmt.Sprintf(
			"partial Wix/Google/UniFi configuration (missing %s): set all of %s to also run the reconcile loop, or none of them to serve read-only",
			strings.Join(iv.unset, ", "), strings.Join(iv.all, ", ")))
	}
	return finish(c, problems)
}

func finish(c *Config, problems []string) (*Config, error) {
	if len(problems) > 0 {
		return nil, fmt.Errorf("invalid configuration:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return c, nil
}

// loadRaw parses every env var and applies defaults, without enforcing which
// ones are required — that varies by command (see Load vs LoadForServe).
// Malformed (not merely missing) values are still collected as problems.
func loadRaw() (*Config, []string) {
	c := &Config{
		WixAPIKey:               os.Getenv("WIX_API_KEY"),
		WixSiteID:               os.Getenv("WIX_SITE_ID"),
		GoogleSAJSONPath:        os.Getenv("GOOGLE_SA_JSON_PATH"),
		GoogleImpersonate:       os.Getenv("GOOGLE_IMPERSONATE"),
		WorkspaceDomain:         os.Getenv("WORKSPACE_DOMAIN"),
		UnifiBaseURL:            os.Getenv("UNIFI_BASE_URL"),
		UnifiBearerToken:        os.Getenv("UNIFI_BEARER_TOKEN"),
		UnifiBaseAccessPolicyID: os.Getenv("UNIFI_BASE_ACCESS_POLICY_ID"),
		StateDBPath:             envOr("STATE_DB_PATH", "/data/doorman.db"),
		LogLevel:                envOr("LOG_LEVEL", "info"),
		WebAddr:                 os.Getenv("WEB_ADDR"),
		WebUsername:             envOr("WEB_USERNAME", "admin"),
		WebPassword:             os.Getenv("WEB_PASSWORD"),
	}

	var problems []string

	interval, err := parseDurationOr("POLL_INTERVAL", 10*time.Minute)
	if err != nil {
		problems = append(problems, err.Error())
	}
	c.PollInterval = interval

	if c.Apply, err = parseBoolOr("RECONCILE_APPLY", false); err != nil {
		problems = append(problems, err.Error())
	}
	var linksApply bool
	if linksApply, err = parseBoolOr("LINKS_APPLY", false); err != nil {
		problems = append(problems, err.Error())
	}
	c.LinksApply = c.Apply || linksApply
	if c.UnifiTLSInsecure, err = parseBoolOr("UNIFI_TLS_INSECURE", false); err != nil {
		problems = append(problems, err.Error())
	}
	if c.WebEndingSoonDays, err = parseIntOr("WEB_ENDING_SOON_DAYS", 14); err != nil {
		problems = append(problems, err.Error())
	}

	return c, problems
}

// integrationVarState reports which of the required Wix/Google/UniFi env vars
// are unset, and the full list of their names.
type integrationVarState struct {
	all   []string
	unset []string
}

func integrationVars(c *Config) integrationVarState {
	named := []struct{ name, val string }{
		{"WIX_API_KEY", c.WixAPIKey},
		{"WIX_SITE_ID", c.WixSiteID},
		{"GOOGLE_SA_JSON_PATH", c.GoogleSAJSONPath},
		{"GOOGLE_IMPERSONATE", c.GoogleImpersonate},
		{"WORKSPACE_DOMAIN", c.WorkspaceDomain},
		{"UNIFI_BASE_URL", c.UnifiBaseURL},
		{"UNIFI_BEARER_TOKEN", c.UnifiBearerToken},
		{"UNIFI_BASE_ACCESS_POLICY_ID", c.UnifiBaseAccessPolicyID},
	}
	st := integrationVarState{all: make([]string, len(named))}
	for i, n := range named {
		st.all[i] = n.name
		if strings.TrimSpace(n.val) == "" {
			st.unset = append(st.unset, n.name)
		}
	}
	return st
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func parseDurationOr(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def, fmt.Errorf("invalid %s %q: %w", key, v, err)
	}
	return d, nil
}

func parseBoolOr(key string, def bool) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def, fmt.Errorf("invalid %s %q: want true/false", key, v)
	}
	return b, nil
}

func parseIntOr(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def, fmt.Errorf("invalid %s %q: want an integer", key, v)
	}
	return n, nil
}
