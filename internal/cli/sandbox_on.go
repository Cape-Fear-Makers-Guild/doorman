// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build sandbox

package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/sandbox"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/spf13/cobra"
)

func init() { sandboxImpl = sandboxOn{} }

// sandboxOn wires sandbox mode into serve. See sandboxer.
type sandboxOn struct{}

const scenarioSource = "sandbox scenario"

func (sandboxOn) Flags(cmd *cobra.Command) {
	cmd.Flags().Bool("sandbox", false,
		"run against fake Wix, Google, UniFi, and Discord (see README: Sandbox mode); refuses real credentials")
	cmd.Flags().String("scenario", "",
		fmt.Sprintf("sandbox scenario: %s, %s (the database itself), or a path to a .json file "+
			"(default $SANDBOX_SCENARIO, else default)", strings.Join(sandbox.Builtin(), ", "), sandbox.MirrorScenario))
}

func (sandboxOn) Prepare(a *app) error {
	a.log.Warn("SANDBOX MODE: Wix, Google, UniFi, and Discord are fakes; nothing this process does reaches a real system")
	if a.cfg.FromEnv("STATE_DB_PATH") {
		return nil
	}
	dir, err := os.MkdirTemp("", "doorman-sandbox-")
	if err != nil {
		return fmt.Errorf("sandbox: temp database dir: %w", err)
	}
	a.cfg.StateDBPath = filepath.Join(dir, "doorman.db")
	a.cfg.SetSource("STATE_DB_PATH", "sandbox temp database")
	a.log.Info("sandbox: STATE_DB_PATH not set; using a fresh, empty database", "path", a.cfg.StateDBPath)
	return nil
}

func (sandboxOn) Build(ctx context.Context, a *app, st store.Store) (*sandboxEnv, error) {
	name := a.sandboxScenario
	if name == "" {
		name = os.Getenv("SANDBOX_SCENARIO")
	}
	if name == "" {
		name = "default"
	}

	var (
		sc  *sandbox.Scenario
		err error
	)
	if name == sandbox.MirrorScenario {
		sc, err = sandbox.Mirror(ctx, st, envSettings(a))
	} else {
		sc, err = sandbox.Load(name)
	}
	if err != nil {
		return nil, err
	}
	// An env var that is set wins over the scenario, and the fakes must
	// agree with the engine, so the overrides go into the scenario first.
	overlay(&sc.Settings, envSettings(a))
	world, err := sandbox.New(name, sc, a.log)
	if err != nil {
		return nil, err
	}
	applySettings(a, world.Settings)

	if a.cfg.HeartbeatURL != "" {
		a.log.Info("sandbox: HEARTBEAT_URL is ignored; the sandbox never pings it")
		a.cfg.HeartbeatURL = ""
		a.cfg.SetSource("HEARTBEAT_URL", "ignored in sandbox")
	}

	n, err := world.Preload(ctx, st)
	if err != nil {
		return nil, err
	}
	a.log.Warn("SANDBOX MODE: fake world loaded",
		"scenario", name, "preloaded_members", n, "db", a.cfg.StateDBPath,
		"wix_orders", len(world.Wix.Orders), "google_users", len(world.Google.Users),
		"unifi_users", len(world.Door.Users), "clock", world.Clock.Now().Format("2006-01-02 15:04"))

	eng := reconcile.New(world.Wix, world.Google, world.Mail, world.Door, st, a.log, reconcile.Options{
		WorkspaceDomain:      a.cfg.WorkspaceDomain,
		BaseAccessPolicyID:   a.cfg.UnifiBaseAccessPolicyID,
		WorkspaceAdminEmail:  a.cfg.GoogleImpersonate,
		EndingSoonDays:       a.cfg.WebEndingSoonDays,
		MaxSuspendPerPass:    a.cfg.MaxSuspendPerPass,
		MaxProvisionPerPass:  a.cfg.MaxProvisionPerPass,
		NoGoogleProvisioning: !a.cfg.GoogleProvisioning,
		NoWelcomeEmail:       !a.cfg.WelcomeEmail,
		GoogleRoles:          a.cfg.UnifiGoogleRoles,
		WaiverPINSync:        a.cfg.WaiverPINSync,
		Now:                  world.Clock.Now,
	})
	if world.WaiversOn() {
		eng.SetWaivers(world.Waivers)
		a.log.Info("sandbox: pulling waivers from the fake WaiverForever", "waivers", len(world.Waivers.Waivers))
	}
	runner := reconcile.NewRunner(eng, a.log, ctx, a.cfg.Apply, a.cfg.LinksApply)
	return &sandboxEnv{
		deps: &deps{store: st, engine: eng, runner: runner},
		web:  world,
		now:  world.Clock.Now,
		post: world.PostDiscord,
		attachBot: func(simulate func(string) (*discordgo.MessageEmbed, error)) {
			world.SetDiscord(simulate)
		},
	}, nil
}

// envSettings collects the scenario-settable values that came from env vars.
func envSettings(a *app) sandbox.Settings {
	c := a.cfg
	var s sandbox.Settings
	if c.FromEnv("WORKSPACE_DOMAIN") {
		s.WorkspaceDomain = c.WorkspaceDomain
	}
	if c.FromEnv("UNIFI_BASE_ACCESS_POLICY_ID") {
		s.BaseAccessPolicyID = c.UnifiBaseAccessPolicyID
	}
	if c.FromEnv("GOOGLE_IMPERSONATE") {
		s.GoogleImpersonate = c.GoogleImpersonate
	}
	if c.FromEnv("WIX_SITE_ID") {
		s.WixSiteID = c.WixSiteID
	}
	if c.FromEnv("UNIFI_GOOGLE_ROLES") {
		s.GoogleRoles = c.UnifiGoogleRoles
	}
	if c.FromEnv("GOOGLE_PROVISIONING") {
		s.GoogleProvisioning = &c.GoogleProvisioning
	}
	if c.FromEnv("WELCOME_EMAIL") {
		s.WelcomeEmail = &c.WelcomeEmail
	}
	if c.FromEnv("WAIVER_PIN_SYNC") {
		s.WaiverPINSync = &c.WaiverPINSync
	}
	if c.FromEnv("MAX_SUSPEND_PER_PASS") {
		s.MaxSuspendPerPass = &c.MaxSuspendPerPass
	}
	if c.FromEnv("MAX_PROVISION_PER_PASS") {
		s.MaxProvisionPerPass = &c.MaxProvisionPerPass
	}
	if c.FromEnv("WEB_ENDING_SOON_DAYS") {
		s.EndingSoonDays = &c.WebEndingSoonDays
	}
	return s
}

// overlay copies every value set in env onto s.
func overlay(s *sandbox.Settings, env sandbox.Settings) {
	if env.WorkspaceDomain != "" {
		s.WorkspaceDomain = env.WorkspaceDomain
	}
	if env.BaseAccessPolicyID != "" {
		s.BaseAccessPolicyID = env.BaseAccessPolicyID
	}
	if env.GoogleImpersonate != "" {
		s.GoogleImpersonate = env.GoogleImpersonate
	}
	if env.WixSiteID != "" {
		s.WixSiteID = env.WixSiteID
	}
	if env.GoogleRoles != nil {
		s.GoogleRoles = env.GoogleRoles
	}
	if env.GoogleProvisioning != nil {
		s.GoogleProvisioning = env.GoogleProvisioning
	}
	if env.WelcomeEmail != nil {
		s.WelcomeEmail = env.WelcomeEmail
	}
	if env.WaiverPINSync != nil {
		s.WaiverPINSync = env.WaiverPINSync
	}
	if env.MaxSuspendPerPass != nil {
		s.MaxSuspendPerPass = env.MaxSuspendPerPass
	}
	if env.MaxProvisionPerPass != nil {
		s.MaxProvisionPerPass = env.MaxProvisionPerPass
	}
	if env.EndingSoonDays != nil {
		s.EndingSoonDays = env.EndingSoonDays
	}
}

// applySettings puts the world's settings (scenario, defaults, and env
// overrides merged) into the config, marking what the scenario supplied.
func applySettings(a *app, s sandbox.Settings) {
	c := a.cfg
	set := func(name string, apply func()) {
		if !c.FromEnv(name) {
			apply()
			c.SetSource(name, scenarioSource)
		}
	}
	set("WORKSPACE_DOMAIN", func() { c.WorkspaceDomain = s.WorkspaceDomain })
	set("UNIFI_BASE_ACCESS_POLICY_ID", func() { c.UnifiBaseAccessPolicyID = s.BaseAccessPolicyID })
	set("GOOGLE_IMPERSONATE", func() { c.GoogleImpersonate = s.GoogleImpersonate })
	set("WIX_SITE_ID", func() { c.WixSiteID = s.WixSiteID })
	if s.GoogleRoles != nil {
		set("UNIFI_GOOGLE_ROLES", func() { c.UnifiGoogleRoles = s.GoogleRoles })
	}
	if s.GoogleProvisioning != nil {
		set("GOOGLE_PROVISIONING", func() { c.GoogleProvisioning = *s.GoogleProvisioning })
	}
	if s.WelcomeEmail != nil {
		set("WELCOME_EMAIL", func() { c.WelcomeEmail = *s.WelcomeEmail })
	}
	if s.WaiverPINSync != nil {
		set("WAIVER_PIN_SYNC", func() { c.WaiverPINSync = *s.WaiverPINSync })
	}
	if s.MaxSuspendPerPass != nil {
		set("MAX_SUSPEND_PER_PASS", func() { c.MaxSuspendPerPass = *s.MaxSuspendPerPass })
	}
	if s.MaxProvisionPerPass != nil {
		set("MAX_PROVISION_PER_PASS", func() { c.MaxProvisionPerPass = *s.MaxProvisionPerPass })
	}
	if s.EndingSoonDays != nil {
		set("WEB_ENDING_SOON_DAYS", func() { c.WebEndingSoonDays = *s.EndingSoonDays })
	}
}
