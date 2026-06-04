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
	DryRun       bool
	LogLevel     string
}

// Load reads configuration from the environment, applies defaults, and validates
// required fields. The returned error aggregates every missing/invalid value so the
// operator sees all problems at once.
func Load() (*Config, error) {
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
	}

	var problems []string

	required := map[string]string{
		"WIX_API_KEY":                 c.WixAPIKey,
		"WIX_SITE_ID":                 c.WixSiteID,
		"GOOGLE_SA_JSON_PATH":         c.GoogleSAJSONPath,
		"GOOGLE_IMPERSONATE":          c.GoogleImpersonate,
		"WORKSPACE_DOMAIN":            c.WorkspaceDomain,
		"UNIFI_BASE_URL":              c.UnifiBaseURL,
		"UNIFI_BEARER_TOKEN":          c.UnifiBearerToken,
		"UNIFI_BASE_ACCESS_POLICY_ID": c.UnifiBaseAccessPolicyID,
	}
	for name, val := range required {
		if strings.TrimSpace(val) == "" {
			problems = append(problems, "missing required env "+name)
		}
	}

	interval, err := parseDurationOr("POLL_INTERVAL", 10*time.Minute)
	if err != nil {
		problems = append(problems, err.Error())
	}
	c.PollInterval = interval

	if c.DryRun, err = parseBoolOr("DRY_RUN", false); err != nil {
		problems = append(problems, err.Error())
	}
	if c.UnifiTLSInsecure, err = parseBoolOr("UNIFI_TLS_INSECURE", false); err != nil {
		problems = append(problems, err.Error())
	}

	if len(problems) > 0 {
		return nil, fmt.Errorf("invalid configuration:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return c, nil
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
