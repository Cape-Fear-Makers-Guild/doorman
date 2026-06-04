// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/spf13/cobra"
)

func (a *app) doctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Validate configuration and connectivity to Wix, Google, and UniFi",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			out := cmd.OutOrStdout()

			// Config already loaded + validated by PersistentPreRunE.
			fmt.Fprintln(out, "✓ config loaded and valid")

			d, err := a.build(ctx, true) // dry-run: never mutate during a checkup
			if err != nil {
				fmt.Fprintf(out, "✗ build clients: %v\n", err)
				return errf("doctor failed")
			}
			defer d.store.Close()
			fmt.Fprintln(out, "✓ state store opened + migrated")

			ok := true
			ok = check(out, "Wix", func() error {
				_, err := d.wix.ListEntitlementOrders(ctx)
				return err
			}) && ok
			ok = check(out, "Google Directory", func() error {
				// a benign existence check exercises auth + the directory scope
				_, err := d.google.UserExists(ctx, "doctor-noexist@"+a.cfg.WorkspaceDomain)
				return err
			}) && ok
			ok = check(out, "UniFi Access", func() error {
				return pingUnifi(ctx, d)
			}) && ok

			if !ok {
				return errf("doctor found connectivity problems")
			}
			fmt.Fprintln(out, "\nall checks passed")
			return nil
		},
	}
}

func check(out io.Writer, name string, fn func() error) bool {
	if err := fn(); err != nil {
		fmt.Fprintf(out, "✗ %s: %v\n", name, err)
		return false
	}
	fmt.Fprintf(out, "✓ %s reachable\n", name)
	return true
}

// pingUnifi issues a read-only GET for a sentinel id. A server-side APIError (the
// console rejecting the bogus id) still proves connectivity + a valid token; only a
// transport-level error is a real failure.
func pingUnifi(ctx context.Context, d *deps) error {
	_, err := d.unifi.GetUser(ctx, "doctor-connectivity-probe")
	if err == nil || unifi.IsAPIError(err) {
		return nil
	}
	return err
}
