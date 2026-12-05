// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package cli wires Doorman's configuration and clients into cobra commands.
package cli

import (
	"context"
	"log/slog"
	"os"
	"strings"

	"github.com/cfmakers/doorman/internal/config"
	"github.com/cfmakers/doorman/internal/google"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/waiverforever"
	"github.com/cfmakers/doorman/internal/wix"
	"github.com/spf13/cobra"
)

// app holds shared, lazily-built dependencies for the commands.
type app struct {
	cfg *config.Config
	log *slog.Logger
	// sandboxScenario is serve's --scenario flag (sandbox builds only).
	sandboxScenario string
}

// NewRootCmd builds the `doorman` root command and its subcommands.
func NewRootCmd() *cobra.Command {
	root, _ := newRootCmd()
	return root
}

// newRootCmd builds the root command and returns the shared app alongside it, so
// tests can inspect the config resolved by PersistentPreRunE.
func newRootCmd() (*cobra.Command, *app) {
	a := &app{}

	root := &cobra.Command{
		Use:           "doorman",
		Short:         "Sync Wix membership into Google Workspace and UniFi Access",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			// The `run` stub opts out via this annotation so it can print its
			// removal message without needing WEB_ADDR/WEB_PASSWORD set.
			if cmd.Annotations["skipConfig"] == "true" {
				return nil
			}
			modeFlag, _ := cmd.Flags().GetString("mode")
			// --sandbox and --scenario exist only in a -tags sandbox build;
			// elsewhere these lookups fail and leave the zero values.
			sandboxFlag, _ := cmd.Flags().GetBool("sandbox")
			a.sandboxScenario, _ = cmd.Flags().GetString("scenario")
			cfg, err := config.LoadForServe(config.ServeFlags{Mode: modeFlag, Sandbox: sandboxFlag})
			if err != nil {
				return err
			}
			a.cfg = cfg
			a.log = newLogger(cfg.LogLevel)
			return nil
		},
	}

	root.AddCommand(
		a.runStubCmd(),
		a.serveCmd(),
	)
	return root, a
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}

// deps bundles the constructed clients + store + engine + runner.
type deps struct {
	store  store.Store
	wix    *wix.HTTPClient
	google *google.Services
	unifi  *unifi.HTTPClient
	engine *reconcile.Engine
	runner *reconcile.Runner
}

// buildWithStore constructs all clients and the engine against an already-open
// store. Used by `serve`, which needs the same store instance shared with the web
// server rather than a second SQLite connection to the same file (the store is
// configured for exactly one connection — see store.OpenSQLite).
func (a *app) buildWithStore(ctx context.Context, st store.Store) (*deps, error) {
	gsvc, err := google.NewServices(ctx, a.cfg.GoogleSAJSONPath, a.cfg.GoogleImpersonate)
	if err != nil {
		return nil, err
	}

	gsvc.Log = a.log
	wc := wix.New(a.cfg.WixAPIKey, a.cfg.WixSiteID)
	wc.Log = a.log
	tlsCfg, err := a.cfg.UnifiTLS.Config()
	if err != nil {
		return nil, err
	}
	switch {
	case a.cfg.UnifiTLS.InsecureSkipVerify:
		a.log.Warn("UNIFI_TLS_INSECURE_SKIP_VERIFY is on: the UniFi console's certificate is NOT checked, " +
			"so anyone on the network path can capture the bearer token. Pin the certificate with UNIFI_TLS_PIN_CERT_PATH instead.")
	case a.cfg.UnifiTLS.PinCertPath != "":
		a.log.Info("unifi: console certificate pinned", "path", a.cfg.UnifiTLS.PinCertPath)
	}
	uc := unifi.New(a.cfg.UnifiBaseURL, a.cfg.UnifiBearerToken, tlsCfg)
	uc.Log = a.log

	eng := reconcile.New(wc, gsvc, gsvc, uc, st, a.log, reconcile.Options{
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
	})
	if a.cfg.WaiversOn() {
		wf := waiverforever.New(a.cfg.WaiverForeverAPIKey, a.cfg.WaiverForeverTemplateID, a.cfg.WaiverFields)
		wf.Log = a.log
		eng.SetWaivers(wf)
		a.log.Info("waivers: pulling signed waivers from WaiverForever", "template_id", a.cfg.WaiverForeverTemplateID,
			"pin_sync", a.cfg.WaiverPINSync)
	}
	runner := reconcile.NewRunner(eng, a.log, ctx, a.cfg.Apply, a.cfg.LinksApply)

	return &deps{store: st, wix: wc, google: gsvc, unifi: uc, engine: eng, runner: runner}, nil
}
