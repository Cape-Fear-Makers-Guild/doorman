// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

func (a *app) runCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "run",
		Short: "Run the reconcile daemon (a pass every POLL_INTERVAL)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			d, err := a.build(ctx, false)
			if err != nil {
				return err
			}
			defer d.store.Close()

			a.log.Info("doorman starting", "poll_interval", a.cfg.PollInterval.String(),
				"dry_run", a.cfg.DryRun)

			// Reconcile immediately, then on the ticker.
			a.tick(ctx, d)

			ticker := time.NewTicker(a.cfg.PollInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					a.log.Info("doorman shutting down")
					return nil
				case <-ticker.C:
					a.tick(ctx, d)
				}
			}
		},
	}
}

func (a *app) tick(ctx context.Context, d *deps) {
	if _, err := d.engine.ReconcileOnce(ctx); err != nil {
		a.log.Error("reconcile cycle failed", "err", err)
	}
}
