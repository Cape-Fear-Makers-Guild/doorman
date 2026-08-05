// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"fmt"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/onboarding"
	"github.com/cfmakers/doorman/internal/store"
)

// ManualOptions controls which systems a manual member is provisioned into.
type ManualOptions struct {
	First         string
	Last          string
	PersonalEmail string
	WithGoogle    bool
	WithUnifi     bool
}

// ProvisionManual creates an out-of-band member (managed_by=manual, no Wix id).
// These rows are never auto-deprovisioned by the reconcile diff: the diff only
// suspends members whose managed_by is Wix and that are absent from the current
// Wix snapshot, so manual rows (no Wix id) are structurally excluded.
func (e *Engine) ProvisionManual(ctx context.Context, opt ManualOptions) (*domain.Member, error) {
	if opt.First == "" || opt.Last == "" {
		return nil, fmt.Errorf("first and last name are required")
	}

	email, err := PickUsername(ctx, opt.First, opt.Last, e.opt.WorkspaceDomain, e.dir.UserExists)
	if err != nil {
		return nil, err
	}
	tempPW := onboarding.GenerateRandomPassword()

	row := &domain.Member{
		GoogleEmail:   email,
		FirstName:     opt.First,
		LastName:      opt.Last,
		PersonalEmail: opt.PersonalEmail,
		ManagedBy:     domain.ManagedByManual,
		Status:        domain.StatusMemberActive,
	}

	if opt.WithGoogle {
		googleID, err := retry(ctx, e.log, "google.CreateUser", func() (string, error) {
			return e.dir.CreateUser(ctx, opt.First, opt.Last, email, tempPW, opt.PersonalEmail)
		})
		if err != nil {
			return nil, fmt.Errorf("create google user: %w", err)
		}
		row.GoogleUserID = googleID
	}

	if err := e.store.Upsert(ctx, row); err != nil {
		return nil, err
	}

	if opt.WithUnifi {
		sum := &Summary{}
		e.completeUnifi(ctx, row, sum)
		if sum.Errors > 0 {
			return row, fmt.Errorf("unifi provisioning had errors (see logs)")
		}
	}

	if opt.WithGoogle && opt.PersonalEmail != "" {
		e.sendWelcome(ctx, row, email, tempPW)
	}
	return row, nil
}

// ManualUpdateOptions carries the editable fields for an existing manual member.
// It never touches GoogleEmail/GoogleUserID/UnifiUserID — renaming the
// underlying Google account is out of scope for an edit.
type ManualUpdateOptions struct {
	First         string
	Last          string
	PersonalEmail string
}

// UpdateManual edits a manual member's name/personal email in place. It
// rejects rows not managed by manual (e.g. a Wix or family row), since those
// are edited via their own systems of record.
func (e *Engine) UpdateManual(ctx context.Context, id string, opt ManualUpdateOptions) (*domain.Member, error) {
	if opt.First == "" || opt.Last == "" {
		return nil, fmt.Errorf("first and last name are required")
	}
	row, err := e.lookupManual(ctx, id)
	if err != nil {
		return nil, err
	}
	row.FirstName = opt.First
	row.LastName = opt.Last
	row.PersonalEmail = opt.PersonalEmail
	if err := e.store.Upsert(ctx, row); err != nil {
		return nil, err
	}
	return row, nil
}

// DeprovisionManual suspends a manual member's Google account and removes
// UniFi door access, but leaves the member row in the store (status becomes
// suspended). It's the ID-keyed, manual-only counterpart to SuspendByEmail —
// the web dashboard works with member IDs, not emails.
func (e *Engine) DeprovisionManual(ctx context.Context, id string) error {
	row, err := e.lookupManual(ctx, id)
	if err != nil {
		return err
	}
	if !e.deprovision(ctx, row) {
		return fmt.Errorf("deprovision %s failed (see logs)", row.GoogleEmail)
	}
	return nil
}

// ReactivateManual restores a deprovisioned manual member's Google account
// and UniFi door access, without touching the store row otherwise.
func (e *Engine) ReactivateManual(ctx context.Context, id string) error {
	row, err := e.lookupManual(ctx, id)
	if err != nil {
		return err
	}
	if !e.reactivate(ctx, row) {
		return fmt.Errorf("reactivate %s failed (see logs)", row.GoogleEmail)
	}
	return nil
}

// DeleteManual permanently removes a manual member's row from the store. It
// does NOT touch Google or UniFi — a still-active member's accounts are left
// behind by design; deprovision first if those should be removed too.
func (e *Engine) DeleteManual(ctx context.Context, id string) error {
	row, err := e.lookupManual(ctx, id)
	if err != nil {
		return err
	}
	return e.store.Delete(ctx, row.ID)
}

// lookupManual fetches a member by internal ID and rejects it if not
// managed_by=manual, so edit/deprovision/reactivate/delete can't be used
// against a Wix or family row.
func (e *Engine) lookupManual(ctx context.Context, id string) (*domain.Member, error) {
	row, err := e.store.GetByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no member with id %s", id)
	}
	if err != nil {
		return nil, err
	}
	if row.ManagedBy != domain.ManagedByManual {
		return nil, fmt.Errorf("member %s is not manually managed", id)
	}
	return row, nil
}

// SuspendByEmail suspends a member (manual or Wix) by Google email, by hand.
func (e *Engine) SuspendByEmail(ctx context.Context, email string) error {
	row, err := e.lookupByEmail(ctx, email)
	if err != nil {
		return err
	}
	if !e.deprovision(ctx, row) {
		return fmt.Errorf("suspend %s failed (see logs)", email)
	}
	return nil
}

// ReactivateByEmail reactivates a member by Google email, by hand.
func (e *Engine) ReactivateByEmail(ctx context.Context, email string) error {
	row, err := e.lookupByEmail(ctx, email)
	if err != nil {
		return err
	}
	if !e.reactivate(ctx, row) {
		return fmt.Errorf("reactivate %s failed (see logs)", email)
	}
	return nil
}

// ResendWelcome resets the Google password and re-sends the welcome email on demand.
func (e *Engine) ResendWelcome(ctx context.Context, email string) error {
	row, err := e.lookupByEmail(ctx, email)
	if err != nil {
		return err
	}
	fresh := onboarding.GenerateRandomPassword()
	if err := e.dir.SetPassword(ctx, row.GoogleEmail, fresh); err != nil {
		return fmt.Errorf("reset password: %w", err)
	}
	if !e.sendWelcome(ctx, row, row.GoogleEmail, fresh) {
		return fmt.Errorf("resend welcome to %s failed (see logs)", email)
	}
	return nil
}

func (e *Engine) lookupByEmail(ctx context.Context, email string) (*domain.Member, error) {
	row, err := e.store.GetByEmail(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no member with email %s", email)
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}
