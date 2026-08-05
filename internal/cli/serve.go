// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/web"
	"github.com/spf13/cobra"
)

// serveCmd builds `doorman serve`: the web dashboard, plus the periodic
// reconcile loop when Wix/Google/UniFi credentials are configured (see
// config.LoadForServe). The dashboard itself only ever reads from the store —
// it never calls Wix, Google, or UniFi — so a dashboard-only deployment needs no
// third-party credentials at all.
func (a *app) serveCmd() *cobra.Command {
	var apply bool
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the web dashboard (and reconcile too, if Wix/Google/UniFi credentials are set)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			// --apply is just another way of setting RECONCILE_APPLY; fold it in
			// before building so the runner (which gates UI-triggered mutations
			// like account links) sees the same answer as the periodic loop.
			a.cfg.Apply = a.cfg.Apply || apply

			st, err := store.OpenSQLite(a.cfg.StateDBPath)
			if err != nil {
				return err
			}
			defer st.Close()

			// With credentials, build the engine + runner so the dashboard can
			// trigger passes and the periodic loop can run. Without them, the
			// dashboard is read-only off whatever another process wrote (runner nil,
			// trigger buttons hidden). Only this branch mutates the store, so only
			// it needs the exclusive lock — a dashboard-only serve is meant to read
			// a database another process is writing.
			var d *deps
			if a.cfg.HasIntegrationConfig() {
				release, lockErr := store.LockExclusive(a.cfg.StateDBPath)
				if lockErr != nil {
					return lockErr
				}
				defer release()

				d, err = a.buildWithStore(ctx, st)
				if err != nil {
					return err
				}
			}

			// Hold the runner as the interface type: assigning a typed nil
			// *reconcile.Runner into the web.Reconciler param would make a non-nil
			// interface (Go's typed-nil gotcha) and defeat the nil check that hides
			// the trigger buttons. Leaving this nil in dashboard-only mode keeps it a
			// true nil interface.
			var reconciler web.Reconciler
			if d != nil {
				reconciler = d.runner
			}
			webSrv, err := web.New(st, web.Config{Username: a.cfg.WebUsername, Password: a.cfg.WebPassword}, reconciler, a.log)
			if err != nil {
				return err
			}

			// Bound how long a client may hold a connection open so a handful of
			// slow/idle peers can't exhaust the server (Slowloris). The dashboard
			// serves small, quick pages, so these can be generous but finite.
			httpServer := &http.Server{
				Addr:              a.cfg.WebAddr,
				Handler:           webSrv.Handler(),
				ReadHeaderTimeout: 5 * time.Second,
				ReadTimeout:       15 * time.Second,
				WriteTimeout:      30 * time.Second,
				IdleTimeout:       60 * time.Second,
			}

			if d != nil {
				apply = a.cfg.Apply
				a.log.Info("doorman serve starting: dashboard + reconcile",
					"addr", a.cfg.WebAddr, "poll_interval", a.cfg.PollInterval.String(), "apply", apply)
				go a.reconcileLoop(ctx, d, apply)
			} else {
				a.log.Info("doorman serve starting: dashboard only, read-only "+
					"(no Wix/Google/UniFi credentials set — the cache reflects whatever "+
					"the last reconcile pass, run elsewhere, wrote to this database)",
					"addr", a.cfg.WebAddr)
			}

			go func() {
				<-ctx.Done()
				a.log.Info("doorman shutting down")
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = httpServer.Shutdown(shutdownCtx)
			}()

			if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				return err
			}

			// ctx (the runner's base context) is cancelled by now, so any in-flight
			// reconcile pass — periodic or UI-triggered — is unwinding. Wait for it to
			// reach a clean boundary before exiting rather than killing it mid-pass.
			if d != nil {
				waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				d.runner.Wait(waitCtx)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "let the periodic loop converge Google/UniFi (mutate); without it the loop is read-only")
	return cmd
}

// reconcileLoop runs a reconcile pass immediately, then on POLL_INTERVAL, until
// ctx is canceled. Shared with `doorman run` (see run.go's tick).
func (a *app) reconcileLoop(ctx context.Context, d *deps, apply bool) {
	a.tick(ctx, d, apply)
	ticker := time.NewTicker(a.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.tick(ctx, d, apply)
		}
	}
}
