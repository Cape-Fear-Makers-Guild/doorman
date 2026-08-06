// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package cli wires Doorman's configuration and clients into cobra commands.
package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/cfmakers/doorman/internal/config"
	"github.com/cfmakers/doorman/internal/google"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
	"github.com/spf13/cobra"
)

// app holds shared, lazily-built dependencies for the commands.
type app struct {
	cfg *config.Config
	log *slog.Logger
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
		Short:         "Reconcile Wix membership into Google Workspace and UniFi Access",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			// `serve` is the one command that can run with no Wix/Google/UniFi
			// credentials at all (viewer mode), so it loads config differently —
			// everything else needs the full integration config.
			var cfg *config.Config
			var err error
			if cmd.Name() == "serve" {
				modeFlag, _ := cmd.Flags().GetString("mode")
				cfg, err = config.LoadForServe(config.ServeFlags{Mode: modeFlag})
			} else {
				cfg, err = config.Load()
			}
			if err != nil {
				return err
			}
			a.cfg = cfg
			a.log = newLogger(cfg.LogLevel)
			return nil
		},
	}

	root.AddCommand(
		a.runCmd(),
		a.reconcileOnceCmd(),
		a.doctorCmd(),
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

// build constructs all clients and the engine from config, opening a fresh store.
// The caller is responsible for closing deps.store. Whether a pass mutates is a
// per-call decision (ReconcileOnce's apply arg), not baked into the engine.
func (a *app) build(ctx context.Context) (*deps, error) {
	st, err := store.OpenSQLite(a.cfg.StateDBPath)
	if err != nil {
		return nil, err
	}
	d, err := a.buildWithStore(ctx, st)
	if err != nil {
		st.Close()
		return nil, err
	}
	return d, nil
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

	wc := wix.New(a.cfg.WixAPIKey, a.cfg.WixSiteID)
	uc := unifi.New(a.cfg.UnifiBaseURL, a.cfg.UnifiBearerToken, a.cfg.UnifiTLSInsecure)

	eng := reconcile.New(wc, gsvc, gsvc, uc, st, a.log, reconcile.Options{
		WorkspaceDomain:     a.cfg.WorkspaceDomain,
		BaseAccessPolicyID:  a.cfg.UnifiBaseAccessPolicyID,
		WorkspaceAdminEmail: a.cfg.GoogleImpersonate,
		EndingSoonDays:      a.cfg.WebEndingSoonDays,
	})
	runner := reconcile.NewRunner(eng, a.log, ctx, a.cfg.Apply, a.cfg.LinksApply)

	return &deps{store: st, wix: wc, google: gsvc, unifi: uc, engine: eng, runner: runner}, nil
}

// errf is a small helper for returning a formatted command error.
func errf(format string, args ...any) error { return fmt.Errorf(format, args...) }
