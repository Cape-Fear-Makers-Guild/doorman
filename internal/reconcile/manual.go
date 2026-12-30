// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"fmt"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
)

// ManualOptions controls how a manual member is provisioned.
type ManualOptions struct {
	First         string
	Last          string
	PersonalEmail string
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

	if opt.WithUnifi {
		if err := e.requirePolicy(ctx); err != nil {
			return nil, err
		}
	}

	row := &domain.Member{
		FirstName:     opt.First,
		LastName:      opt.Last,
		PersonalEmail: opt.PersonalEmail,
		ManagedBy:     domain.ManagedByManual,
		Status:        domain.StatusMemberActive,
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

	return row, nil
}

// ManualUpdateOptions carries the editable fields for an existing manual member.
// It never touches UnifiUserID.
type ManualUpdateOptions struct {
	First         string
	Last          string
	PersonalEmail string
}

// UpdateManual edits a manual- or family-managed member's name/personal
// email in place. It rejects a Wix row, since that's edited via its own
// system of record.
func (e *Engine) UpdateManual(ctx context.Context, id string, opt ManualUpdateOptions) (*domain.Member, error) {
	if opt.First == "" || opt.Last == "" {
		return nil, fmt.Errorf("first and last name are required")
	}
	row, err := e.lookupAllowed(ctx, id, domain.MutateEdit)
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

// DeprovisionManual deactivates a manual member's UniFi door access, but leaves
// the member row in the store (status becomes suspended). It returns the row
// for the caller's audit trail.
func (e *Engine) DeprovisionManual(ctx context.Context, id string) (*domain.Member, error) {
	row, err := e.lookupAllowed(ctx, id, domain.MutateDeprovision)
	if err != nil {
		return nil, err
	}
	if !e.deprovision(ctx, row, &Summary{}) {
		return nil, fmt.Errorf("deprovision %s failed (see logs)", memberRef(row))
	}
	return row, nil
}

// ReactivateManual restores a deprovisioned manual member's UniFi door access,
// without touching the store row otherwise. It returns the row for the caller's
// audit trail.
func (e *Engine) ReactivateManual(ctx context.Context, id string) (*domain.Member, error) {
	row, err := e.lookupAllowed(ctx, id, domain.MutateReactivate)
	if err != nil {
		return nil, err
	}
	sum := &Summary{}
	if !e.reactivate(ctx, row, sum, true) {
		return nil, fmt.Errorf("reactivate %s failed (see logs)", memberRef(row))
	}
	if sum.Errors > 0 {
		return row, fmt.Errorf("reactivated %s, but setting up their UniFi door user failed (see logs)", memberRef(row))
	}
	return row, nil
}

// DeleteManual permanently removes a manual- or family-managed member's row
// from the store. It does NOT touch UniFi — a still-active member's door user
// is left behind by design; deprovision first if it should be removed too. It
// returns the row as it was, so the caller can name what it deleted in the
// audit trail — the row no longer exists in the store by the time this returns.
func (e *Engine) DeleteManual(ctx context.Context, id string) (*domain.Member, error) {
	row, err := e.lookupAllowed(ctx, id, domain.MutateDelete)
	if err != nil {
		return nil, err
	}
	if err := e.store.Delete(ctx, row.ID); err != nil {
		return nil, err
	}
	return row, nil
}

// lookupByID fetches a member by internal ID, wrapping store.ErrNotFound in a
// message that names the id.
func (e *Engine) lookupByID(ctx context.Context, id string) (*domain.Member, error) {
	row, err := e.store.GetByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no member with id %s: %w", id, store.ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

// lookupAllowed fetches a member by internal ID and rejects it unless mut is
// permitted against its managed_by (see domain.Allow) — the single place
// edit/delete/deprovision/reactivate enforce that rule.
func (e *Engine) lookupAllowed(ctx context.Context, id string, mut domain.Mutation) (*domain.Member, error) {
	row, err := e.lookupByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := domain.Allow(row, mut); err != nil {
		return nil, err
	}
	return row, nil
}
