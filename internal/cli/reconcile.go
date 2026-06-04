package cli

import "github.com/spf13/cobra"

func (a *app) reconcileOnceCmd() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "reconcile-once",
		Short: "Run a single reconcile pass (cron-friendly / debugging)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			d, err := a.build(ctx, dryRun)
			if err != nil {
				return err
			}
			defer d.store.Close()

			_, err = d.engine.ReconcileOnce(ctx)
			return err
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "log intended actions without mutating any system")
	return cmd
}
