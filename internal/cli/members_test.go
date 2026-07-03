// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// execIsolated runs a single command in isolation (no root, so no
// PersistentPreRunE and no config needed). This lets us assert cobra's arg/flag
// validation, which runs before RunE — RunE itself needs live clients and is out
// of scope here.
func execIsolated(cmd *cobra.Command, args ...string) error {
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	return cmd.Execute()
}

func TestMembersCmd_Subcommands(t *testing.T) {
	a := &app{}
	cmd := a.membersCmd()
	want := map[string]bool{
		"add-manual": false, "suspend": false, "reactivate": false, "resend-welcome": false,
	}
	for _, c := range cmd.Commands() {
		// Use only the first word of Use (e.g. "suspend <email>").
		name := strings.Fields(c.Use)[0]
		want[name] = true
	}
	for name, found := range want {
		if !found {
			t.Errorf("members is missing subcommand %q", name)
		}
	}
}

func TestAddManual_RequiresFirstAndLast(t *testing.T) {
	a := &app{}
	err := execIsolated(a.membersAddManualCmd())
	if err == nil {
		t.Fatal("expected an error when required flags are missing")
	}
	// cobra reports required flags that were not set.
	for _, flag := range []string{"first", "last"} {
		if !strings.Contains(err.Error(), flag) {
			t.Errorf("error %q should mention required flag %q", err.Error(), flag)
		}
	}
}

func TestStatusCmd_ArgCount(t *testing.T) {
	a := &app{}

	// suspend/reactivate both require exactly one <email> argument.
	if err := execIsolated(a.membersStatusCmd("suspend", "s")); err == nil {
		t.Error("suspend with no args should fail arg validation")
	}
	if err := execIsolated(a.membersStatusCmd("reactivate", "r"), "a@x.com", "b@x.com"); err == nil {
		t.Error("reactivate with two args should fail arg validation")
	}
	if err := execIsolated(a.membersResendWelcomeCmd()); err == nil {
		t.Error("resend-welcome with no args should fail arg validation")
	}
}
