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
	return &cobra.Command{
		Use:   "serve",
		Short: "Serve the web dashboard (and reconcile too, if Wix/Google/UniFi credentials are set)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			st, err := store.OpenSQLite(a.cfg.StateDBPath)
			if err != nil {
				return err
			}
			defer st.Close()

			webSrv, err := web.New(st, web.Config{Username: a.cfg.WebUsername, Password: a.cfg.WebPassword})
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

			if a.cfg.HasIntegrationConfig() {
				d, err := a.buildWithStore(ctx, false, st)
				if err != nil {
					return err
				}
				a.log.Info("doorman serve starting: dashboard + reconcile",
					"addr", a.cfg.WebAddr, "poll_interval", a.cfg.PollInterval.String(), "dry_run", a.cfg.DryRun)
				go a.reconcileLoop(ctx, d)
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
			return nil
		},
	}
}

// reconcileLoop runs a reconcile pass immediately, then on POLL_INTERVAL, until
// ctx is canceled. Shared with `doorman run` (see run.go's tick).
func (a *app) reconcileLoop(ctx context.Context, d *deps) {
	a.tick(ctx, d)
	ticker := time.NewTicker(a.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.tick(ctx, d)
		}
	}
}
