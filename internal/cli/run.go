// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"os/signal"
	"syscall"
	"time"

	"github.com/cfmakers/doorman/internal/store"
	"github.com/spf13/cobra"
)

func (a *app) runCmd() *cobra.Command {
	var apply bool
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the reconcile daemon (a pass every POLL_INTERVAL)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			release, err := store.LockExclusive(a.cfg.StateDBPath)
			if err != nil {
				return err
			}
			defer release()

			d, err := a.build(ctx)
			if err != nil {
				return err
			}
			defer d.store.Close()

			apply = apply || a.cfg.Apply
			a.log.Info("doorman starting", "poll_interval", a.cfg.PollInterval.String(), "apply", apply)

			// Reconcile immediately, then on the ticker.
			a.tick(ctx, d, apply)

			ticker := time.NewTicker(a.cfg.PollInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					a.log.Info("doorman shutting down")
					return nil
				case <-ticker.C:
					a.tick(ctx, d, apply)
				}
			}
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "converge Google/UniFi (mutate); without it every pass is read-only")
	return cmd
}

func (a *app) tick(ctx context.Context, d *deps, apply bool) {
	if _, err := d.runner.RunSync(ctx, apply); err != nil {
		a.log.Error("reconcile cycle failed", "err", err)
	}
}
