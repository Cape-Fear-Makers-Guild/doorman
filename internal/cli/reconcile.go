// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"github.com/cfmakers/doorman/internal/store"
	"github.com/spf13/cobra"
)

func (a *app) reconcileOnceCmd() *cobra.Command {
	var apply bool
	cmd := &cobra.Command{
		Use:   "reconcile-once",
		Short: "Run a single reconcile pass (cron-friendly / debugging)",
		Long: "Run a single reconcile pass. Read-only by default: it reads every " +
			"system, refreshes the dashboard snapshot, and records the plan of " +
			"pending actions without mutating anything. Pass --apply (or set " +
			"RECONCILE_APPLY=true) to converge Google/UniFi.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()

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

			_, err = d.engine.ReconcileOnce(ctx, apply || a.cfg.Apply)
			return err
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "converge Google/UniFi (mutate); without it the pass is read-only")
	return cmd
}
