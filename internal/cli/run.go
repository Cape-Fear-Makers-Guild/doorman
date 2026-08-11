// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"errors"

	"github.com/spf13/cobra"
)

// runStubCmd is a hidden compatibility shim for deployments still pinned to
// `command: ["run"]` (e.g. via restart: unless-stopped), so they get a clear
// message instead of crash-looping on cobra's generic "unknown command"
// error. skipConfig keeps root.go's PersistentPreRunE from requiring
// WEB_ADDR/WEB_PASSWORD just to print this message.
func (a *app) runStubCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "run",
		Hidden:      true,
		Annotations: map[string]string{"skipConfig": "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return errors.New("doorman run was removed; use doorman serve --mode=sync")
		},
	}
}
