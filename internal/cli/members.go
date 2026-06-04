// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"fmt"

	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/spf13/cobra"
)

func (a *app) membersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "members",
		Short: "Manage manual members and onboarding by hand",
	}
	cmd.AddCommand(
		a.membersAddManualCmd(),
		a.membersStatusCmd("suspend", "Suspend a member by email"),
		a.membersStatusCmd("reactivate", "Reactivate a member by email"),
		a.membersResendWelcomeCmd(),
	)
	return cmd
}

func (a *app) membersAddManualCmd() *cobra.Command {
	var first, last, personalEmail string
	var noGoogle, noUnifi bool
	cmd := &cobra.Command{
		Use:   "add-manual",
		Short: "Create an out-of-band member (never auto-deprovisioned)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			d, err := a.build(ctx, false)
			if err != nil {
				return err
			}
			defer d.store.Close()

			m, err := d.engine.ProvisionManual(ctx, reconcile.ManualOptions{
				First:         first,
				Last:          last,
				PersonalEmail: personalEmail,
				WithGoogle:    !noGoogle,
				WithUnifi:     !noUnifi,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created manual member: %s\n", m.GoogleEmail)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&first, "first", "", "first name (required)")
	f.StringVar(&last, "last", "", "last name (required)")
	f.StringVar(&personalEmail, "personal-email", "", "personal email for recovery + welcome")
	f.BoolVar(&noGoogle, "no-google", false, "skip Google Workspace provisioning")
	f.BoolVar(&noUnifi, "no-unifi", false, "skip UniFi Access provisioning")
	_ = cmd.MarkFlagRequired("first")
	_ = cmd.MarkFlagRequired("last")
	return cmd
}

// membersStatusCmd builds the suspend/reactivate commands (same shape).
func (a *app) membersStatusCmd(verb, short string) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <email>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			d, err := a.build(ctx, false)
			if err != nil {
				return err
			}
			defer d.store.Close()

			email := args[0]
			if verb == "suspend" {
				err = d.engine.SuspendByEmail(ctx, email)
			} else {
				err = d.engine.ReactivateByEmail(ctx, email)
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%sd %s\n", verb, email)
			return nil
		},
	}
}

func (a *app) membersResendWelcomeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "resend-welcome <email>",
		Short: "Reset the Google password and re-send the welcome email",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			d, err := a.build(ctx, false)
			if err != nil {
				return err
			}
			defer d.store.Close()

			if err := d.engine.ResendWelcome(ctx, args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "welcome re-sent to %s\n", args[0])
			return nil
		},
	}
}
