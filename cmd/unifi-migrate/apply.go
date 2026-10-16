// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"io"

	"github.com/cfmakers/doorman/internal/unifi"
)

// userWriter is the slice of the UniFi client that import writes through.
type userWriter interface {
	RegisterUser(ctx context.Context, u unifi.NewUser) (string, error)
	AssignPolicy(ctx context.Context, userID, policyID string) error
	AssignPIN(ctx context.Context, userID, pin string) error
}

// apply carries out the plan one row at a time. A failed row is reported and the
// rest still run; re-running import picks up where a failed row left off, since a
// registered user then matches and only its missing steps are planned. It
// returns the number of rows that failed.
func apply(ctx context.Context, w userWriter, plan []Action, basePolicyID string, out io.Writer) int {
	failed := 0
	for _, a := range plan {
		if a.Skip != "" || a.Noop() {
			continue
		}
		if err := applyOne(ctx, w, a, basePolicyID); err != nil {
			failed++
			fmt.Fprintf(out, "    FAIL  %s: %v\n", label(a.Row), err)
			continue
		}
		fmt.Fprintf(out, "    ok    %s (%s)\n", label(a.Row), steps(a))
	}
	return failed
}

func applyOne(ctx context.Context, w userWriter, a Action, basePolicyID string) error {
	id := a.UserID
	if a.Register {
		var err error
		id, err = w.RegisterUser(ctx, unifi.NewUser{
			FirstName:      a.Row.FirstName,
			LastName:       a.Row.LastName,
			Email:          a.Row.Email,
			EmployeeNumber: a.Row.EmployeeNumber,
			OnboardTime:    a.Row.OnboardTime,
		})
		if err != nil {
			return fmt.Errorf("register: %w", err)
		}
	}
	if a.Policy {
		if err := w.AssignPolicy(ctx, id, basePolicyID); err != nil {
			return fmt.Errorf("assign policy: %w", err)
		}
	}
	if a.PIN {
		if err := w.AssignPIN(ctx, id, a.Row.PIN); err != nil {
			return fmt.Errorf("assign PIN: %w", err)
		}
	}
	return nil
}
