// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config loads and validates Doorman's runtime configuration from the
// environment. It fails fast: a missing required value is a startup error, not a
// surprise at the first API call.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/waiverforever"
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
	// UnifiTLS is how the console's certificate is checked: env
	// UNIFI_TLS_PIN_CERT_PATH, or UNIFI_TLS_INSECURE_SKIP_VERIFY for a lab.
	UnifiTLS unifi.TLSOptions
	// UnifiGoogleRoles names the roles (UniFi user groups carrying the base
	// access policy) whose members also get a Google Workspace account; members
	// of any other role get door access only. Env UNIFI_GOOGLE_ROLES, a
	// comma-separated list of group names, matched case-insensitively. Empty
	// (the default) means no role member gets Google.
	UnifiGoogleRoles []string
	// GoogleProvisioning gates whether the reconcile loop touches Google
	// Workspace accounts at all: creating one for a new member, suspending it on
	// lapse, reactivating it on renewal, and resetting its password for a welcome
	// retry. Off runs Doorman UniFi-only on purpose — new members get a row and a
	// door user, nothing more. Env GOOGLE_PROVISIONING (on|off), default on.
	// Google credentials are still required: the snapshot still reads the
	// directory to report orphan accounts and drift.
	GoogleProvisioning bool
	// WelcomeEmail gates the welcome email (and its password-reset retry). Off
	// means a newly provisioned member is never left welcome-pending, and no pass
	// resets a password to retry one. Env WELCOME_EMAIL (on|off), default on.
	// The email carries the member's Google username and temporary password, so
	// it can only go out when GoogleProvisioning is also on; see
	// WelcomeEmailLive.
	WelcomeEmail bool

	// UnifiConsoleURL is the operator-facing UniFi Access console to deep-link a
	// member's door user into from the web dashboard (e.g.
	// https://unifi.ui.com/consoles/<console-id>, for a cloud-managed
	// controller — a local console's own address works too). This is
	// deliberately separate from UnifiBaseURL, which is the Access *API*
	// endpoint (README.md's "https://<console-ip>:12445") and not something a
	// human should be sent to. Optional: empty just omits the dashboard's
	// "open in UniFi" link, so it's never required by HasIntegrationConfig.
	UnifiConsoleURL string

	// Service
	StateDBPath  string
	PollInterval time.Duration
	// Apply gates whether a reconcile pass mutates Google/UniFi. A pass is
	// read-only by default (reads every system, refreshes the snapshot, records
	// the plan, mutates nothing). Via Load, Apply is env RECONCILE_APPLY. Via
	// LoadForServe (used by `serve`), Apply is derived from Mode instead — true
	// only when Mode is ModeSync; RECONCILE_APPLY is not consulted.
	Apply bool
	// LinksApply gates whether the /links page may mutate UniFi (correcting a
	// door user's email as part of confirming a name-matched link), independent
	// of the periodic/triggered reconcile loop. It's true if either LINKS_APPLY
	// or Apply is true, so full apply mode still implies link apply.
	LinksApply bool
	LogLevel   string

	// Web dashboard (`doorman serve`). WebAddr empty means the dashboard is
	// disabled entirely.
	WebAddr           string
	WebUsername       string
	WebPassword       string
	WebEndingSoonDays int
	// MaxSuspendPerPass is the floor of the mass-suspension guard (see
	// reconcile.Options.MaxSuspendPerPass). 0 means the engine default.
	MaxSuspendPerPass int
	// MaxProvisionPerPass is the floor of the mass-creation guard (see
	// reconcile.Options.MaxProvisionPerPass). 0 means the engine default.
	MaxProvisionPerPass int
	// DashboardURL is the dashboard's base URL as people reach it (e.g.
	// https://doorman.<tailnet>.ts.net), so the Discord bot can link to its
	// pages. Optional: empty names the page without a link. Env DASHBOARD_URL.
	DashboardURL string
	// Mode is doorman serve's resolved run mode (see the Mode type). Only set by
	// LoadForServe; zero value for every other command.
	Mode Mode

	// Discord bot (internal/discord). All three are optional and all three are
	// needed together: serve starts the bot only when the token, guild, and
	// channel are all set, and otherwise runs without one. The bot is never a
	// reason for serve to fail — the dashboard and reconcile loop are the job,
	// and a half-configured chat integration must not stand between the door
	// system and starting up.
	DiscordBotToken string
	// DiscordGuildID scopes the bot to a single guild: commands register against
	// it alone (taking effect immediately, rather than the up-to-an-hour
	// propagation a global registration would need) and interactions from any
	// other guild are refused.
	DiscordGuildID string
	// DiscordChannelID confines the bot to a single channel; it refuses every
	// interaction from outside it.
	DiscordChannelID string

	// Sandbox is set by `doorman serve --sandbox` (a binary built with -tags
	// sandbox): Wix, Google, UniFi, and Discord are fakes (internal/sandbox),
	// so the integration vars aren't required — and real credentials are
	// refused, so a run can never be half real. Only set by LoadForServe.
	Sandbox bool

	// fromEnv records which env vars were set, so Describe can say where
	// each value came from. sources overrides that for values set some other
	// way (a flag, a sandbox scenario); see SetSource.
	fromEnv map[string]bool
	sources map[string]string

	// WaiverForever (signed waivers; docs/plans/waivers.md). Optional: with
	// both the key and the template id set, each pass pulls approved waivers
	// for the template and matches them to members. Either one unset turns
	// waivers off. WaiverFields override the template's field titles (env
	// WAIVERFOREVER_FIELD_{NAME,DOB,EMAIL,ADDRESS,PIN}); empty means the
	// default title.
	WaiverForeverAPIKey     string
	WaiverForeverTemplateID string
	WaiverFields            waiverforever.Fields
	// WaiverPINSync applies set_pin actions: a member with a valid waiver
	// whose UniFi door user has no PIN gets the waiver's PIN. Off (the
	// default), they're only planned. Env WAIVER_PIN_SYNC (on|off).
	WaiverPINSync bool

	// HeartbeatURL is an optional dead-man's-switch URL (e.g. a healthchecks.io
	// check's ping URL). After each scheduled pass in check/sync mode, serve
	// GETs it on a clean pass and <url>/fail on a pass with errors. Empty
	// disables it. Env HEARTBEAT_URL. It embeds the check's secret: never log it.
	HeartbeatURL string
}

// WaiversOn reports whether the waiver step runs: both the API key and the
// template id are set.
func (c *Config) WaiversOn() bool {
	return strings.TrimSpace(c.WaiverForeverAPIKey) != "" && strings.TrimSpace(c.WaiverForeverTemplateID) != ""
}

// WelcomeEmailLive reports whether welcome emails will actually be sent: the
// email exists to deliver a Google login, so it needs Google provisioning too.
// WELCOME_EMAIL=on with GOOGLE_PROVISIONING=off is a contradiction serve warns
// about loudly at startup rather than refusing to start over.
func (c *Config) WelcomeEmailLive() bool {
	return c.WelcomeEmail && c.GoogleProvisioning
}

// HasIntegrationConfig reports whether every Wix/Google/UniFi setting needed to
// run the reconcile loop is present. `Load` requires it unconditionally; for
// `doorman serve` it's a precondition for `check`/`sync` mode (see Mode), not
// the thing that decides whether serve reconciles — Mode does.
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
	c.LinksApply = c.Apply || c.LinksApply
	return finish(c, problems)
}

// Mode is doorman serve's run mode: what it's allowed to do with whatever
// Wix/Google/UniFi credentials are (or aren't) configured.
type Mode string

const (
	// ModeViewer serves the dashboard read-only off the cached snapshot.
	// Credentials, if set, are ignored entirely: no engine/runner is built, no
	// flock is taken, and no periodic loop runs.
	ModeViewer Mode = "viewer"
	// ModeCheck requires credentials and runs the periodic loop read-only
	// (snapshot + plan, no mutation). A human can still trigger a full,
	// mutating reconcile from the Plan page — that's a deliberate, documented
	// asymmetry, not something this mode gates.
	ModeCheck Mode = "check"
	// ModeSync requires credentials and runs the periodic loop fully applying
	// (mutates Google/UniFi to converge them with Wix).
	ModeSync Mode = "sync"
)

// ServeFlags carries the `doorman serve` CLI flags LoadForServe needs, gathered
// by the caller from cobra before flags are consumed. The zero value means "no
// flags passed."
type ServeFlags struct {
	// Mode is the --mode flag's value, or "" if not passed.
	Mode string
	// Sandbox is the --sandbox flag (only registered in a -tags sandbox
	// build): run against fake Wix/Google/UniFi/Discord.
	Sandbox bool
}

// sandboxRefusedVars are the settings that point at a real system or carry a
// real credential. Sandbox mode refuses to start with any of them set, so a
// sandbox run can never be half real, half fake.
var sandboxRefusedVars = []string{
	"WIX_API_KEY", "GOOGLE_SA_JSON_PATH", "UNIFI_BASE_URL", "UNIFI_BEARER_TOKEN", "DISCORD_BOT_TOKEN",
	"WAIVERFOREVER_API_KEY",
}

// LoadForServe reads configuration for `doorman serve`. Unlike Load, the
// Wix/Google/UniFi integration vars are only required for `check`/`sync` mode —
// `viewer` mode ignores them entirely, even if set. WEB_ADDR and WEB_PASSWORD
// are always required, since serve with no address or no password would either
// do nothing or expose member data unauthenticated.
func LoadForServe(flags ServeFlags) (*Config, error) {
	c, problems := loadRaw()
	if c.WebAddr == "" {
		problems = append(problems, "missing required env WEB_ADDR")
	}
	if c.WebPassword == "" {
		problems = append(problems, "missing required env WEB_PASSWORD")
	}

	c.Sandbox = flags.Sandbox
	if c.Sandbox {
		for _, name := range sandboxRefusedVars {
			if strings.TrimSpace(os.Getenv(name)) != "" {
				problems = append(problems, fmt.Sprintf(
					"sandbox mode refuses to start with %s set: it talks only to fakes, so unset every real credential", name))
			}
		}
	}

	mode, modeProblems := resolveMode(c, flags)
	problems = append(problems, modeProblems...)
	c.Mode = mode
	switch {
	case flags.Mode != "":
		c.SetSource("RECONCILE_MODE", "--mode flag")
	case flags.Sandbox && !c.FromEnv("RECONCILE_MODE"):
		c.SetSource("RECONCILE_MODE", "sandbox default")
	}
	c.Apply = mode == ModeSync
	c.LinksApply = c.LinksApply || c.Apply

	return finish(c, problems)
}

// resolveMode determines doorman serve's run mode from an explicit --mode flag
// or RECONCILE_MODE env var (flag wins if both are set), defaulting to
// ModeViewer, unconditionally, if neither is set — regardless of whether
// Wix/Google/UniFi credentials are configured. --apply/RECONCILE_APPLY do not
// apply to serve at all; the only way into check/sync is an explicit mode.
// check/sync are validated against HasIntegrationConfig: missing credentials
// under those modes is a startup error, not a silent downgrade to viewer.
func resolveMode(c *Config, flags ServeFlags) (Mode, []string) {
	requested := flags.Mode
	source := "--mode"
	if requested == "" {
		requested = os.Getenv("RECONCILE_MODE")
		source = "RECONCILE_MODE"
	}

	mode := ModeViewer
	if flags.Sandbox {
		// The sandbox exists to run passes against its fakes, so it defaults
		// to check rather than viewer, and viewer (no passes at all) makes no
		// sense there.
		mode = ModeCheck
	}
	if requested != "" {
		switch Mode(requested) {
		case ModeViewer, ModeCheck, ModeSync:
			mode = Mode(requested)
		default:
			return "", []string{fmt.Sprintf("invalid %s %q: want viewer, check, or sync", source, requested)}
		}
	}

	if flags.Sandbox && mode == ModeViewer {
		return mode, []string{"sandbox mode needs --mode check or sync: viewer runs no passes against the fakes"}
	}
	if mode != ModeViewer && !flags.Sandbox {
		if iv := integrationVars(c); len(iv.unset) > 0 {
			return mode, []string{fmt.Sprintf(
				"mode=%s requires Wix/Google/UniFi credentials (missing %s)",
				mode, strings.Join(iv.unset, ", "))}
		}
	}
	return mode, nil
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
		UnifiConsoleURL:         strings.TrimRight(os.Getenv("UNIFI_CONSOLE_URL"), "/"),
		StateDBPath:             envOr("STATE_DB_PATH", "/data/doorman.db"),
		LogLevel:                envOr("LOG_LEVEL", "info"),
		WebAddr:                 os.Getenv("WEB_ADDR"),
		WebUsername:             envOr("WEB_USERNAME", "admin"),
		WebPassword:             os.Getenv("WEB_PASSWORD"),
		DiscordBotToken:         os.Getenv("DISCORD_BOT_TOKEN"),
		DiscordGuildID:          os.Getenv("DISCORD_GUILD_ID"),
		DiscordChannelID:        os.Getenv("DISCORD_CHANNEL_ID"),
		HeartbeatURL:            strings.TrimSpace(os.Getenv("HEARTBEAT_URL")),
		DashboardURL:            strings.TrimRight(strings.TrimSpace(os.Getenv("DASHBOARD_URL")), "/"),
		WaiverForeverAPIKey:     strings.TrimSpace(os.Getenv("WAIVERFOREVER_API_KEY")),
		WaiverForeverTemplateID: strings.TrimSpace(os.Getenv("WAIVERFOREVER_TEMPLATE_ID")),
		WaiverFields: waiverforever.Fields{
			Name:    strings.TrimSpace(os.Getenv("WAIVERFOREVER_FIELD_NAME")),
			DOB:     strings.TrimSpace(os.Getenv("WAIVERFOREVER_FIELD_DOB")),
			Email:   strings.TrimSpace(os.Getenv("WAIVERFOREVER_FIELD_EMAIL")),
			Address: strings.TrimSpace(os.Getenv("WAIVERFOREVER_FIELD_ADDRESS")),
			PIN:     strings.TrimSpace(os.Getenv("WAIVERFOREVER_FIELD_PIN")),
		},
	}

	c.fromEnv = map[string]bool{}
	for _, st := range describeOrder {
		if strings.TrimSpace(os.Getenv(st.name)) != "" {
			c.fromEnv[st.name] = true
		}
	}

	for _, r := range strings.Split(os.Getenv("UNIFI_GOOGLE_ROLES"), ",") {
		if r = strings.TrimSpace(r); r != "" {
			c.UnifiGoogleRoles = append(c.UnifiGoogleRoles, r)
		}
	}

	var problems []string

	interval, err := parseDurationOr("POLL_INTERVAL", 10*time.Minute)
	if err != nil {
		problems = append(problems, err.Error())
	}
	c.PollInterval = interval

	// Apply/LinksApply are left unmerged here — Load and LoadForServe each merge
	// LinksApply = Apply || LinksApply themselves, after LoadForServe has had a
	// chance to override Apply from the resolved serve Mode.
	if c.Apply, err = parseBoolOr("RECONCILE_APPLY", false); err != nil {
		problems = append(problems, err.Error())
	}
	if c.LinksApply, err = parseBoolOr("LINKS_APPLY", false); err != nil {
		problems = append(problems, err.Error())
	}
	var tlsProblems []string
	c.UnifiTLS, tlsProblems = unifi.TLSOptionsFromEnv()
	problems = append(problems, tlsProblems...)
	if c.GoogleProvisioning, err = parseSwitchOr("GOOGLE_PROVISIONING", true); err != nil {
		problems = append(problems, err.Error())
	}
	if c.WelcomeEmail, err = parseSwitchOr("WELCOME_EMAIL", true); err != nil {
		problems = append(problems, err.Error())
	}
	if c.WaiverPINSync, err = parseSwitchOr("WAIVER_PIN_SYNC", false); err != nil {
		problems = append(problems, err.Error())
	}
	if c.WebEndingSoonDays, err = parseIntOr("WEB_ENDING_SOON_DAYS", 14); err != nil {
		problems = append(problems, err.Error())
	}

	if c.MaxSuspendPerPass, err = parseIntOr("MAX_SUSPEND_PER_PASS", 5); err != nil {
		problems = append(problems, err.Error())
	}
	if c.MaxProvisionPerPass, err = parseIntOr("MAX_PROVISION_PER_PASS", 5); err != nil {
		problems = append(problems, err.Error())
	}
	if (c.WaiverForeverAPIKey == "") != (c.WaiverForeverTemplateID == "") {
		problems = append(problems, "WAIVERFOREVER_API_KEY and WAIVERFOREVER_TEMPLATE_ID go together: set both to turn waivers on, or neither")
	}
	if c.DashboardURL != "" {
		if u, perr := url.Parse(c.DashboardURL); perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			problems = append(problems, fmt.Sprintf("invalid DASHBOARD_URL %q: want an http(s) URL such as https://doorman.example.ts.net", c.DashboardURL))
		}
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

// parseSwitchOr parses an on/off feature switch. on/off is the documented
// spelling; true/false (and the rest of strconv.ParseBool's forms) are accepted
// too, so a switch reads the same way as the boolean settings around it.
func parseSwitchOr(key string, def bool) (bool, error) {
	v := strings.TrimSpace(os.Getenv(key))
	switch strings.ToLower(v) {
	case "":
		return def, nil
	case "on":
		return true, nil
	case "off":
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def, fmt.Errorf("invalid %s %q: want on or off", key, v)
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
