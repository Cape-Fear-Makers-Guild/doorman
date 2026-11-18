// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/onboarding"
)

// DependentOptions controls provisioning a brand-new family-plan dependent —
// someone with no existing Google/UniFi account — directly through Doorman.
// Unlike LinkFamily (which only adopts pre-existing accounts), this creates
// them.
type DependentOptions struct {
	SponsorID     string
	First         string
	Last          string
	PersonalEmail string
	WithGoogle    bool
	WithUnifi     bool
}

// ProvisionDependent creates a brand-new family-plan dependent
// (managed_by=family) under a Wix-managed sponsor, provisioning Google
// and/or UniFi exactly like ProvisionManual and recording SponsorID up
// front — the forward-provisioning path LinkFamily leaves out of scope
// (LinkFamily only adopts accounts that already exist).
//
// The sponsor must be ManagedByWix, the same rule LinkFamily enforces (a
// dependent can't sponsor another dependent). Current entitlement is read
// live from Wix, mirroring LinkFamily, rather than from the cached
// snapshot: a stale cache shouldn't drive a provisioning decision.
//
// If the sponsor isn't currently entitled, the row is still created — the
// web form has already warned the operator — but it's left suspended
// rather than active-then-immediately-suspended a moment later by the next
// reconcile pass. Directory.CreateUser/DoorAccess.CreateUser have no
// "create suspended" option, so this means create-then-suspend, but only
// for whatever this call actually created: row.GoogleEmail is always set
// to the computed address (even when WithGoogle is false, same as
// ProvisionManual), so suspending unconditionally via e.deprovision would
// try to suspend a Google account that was never created.
//
// The welcome email is skipped when the sponsor isn't currently entitled:
// mailing temporary credentials for an account that starts suspended isn't
// useful to a dependent who can't use them yet anyway.
func (e *Engine) ProvisionDependent(ctx context.Context, opt DependentOptions) (*domain.Member, error) {
	if opt.SponsorID == "" {
		return nil, fmt.Errorf("sponsor id required")
	}
	if opt.First == "" || opt.Last == "" {
		return nil, fmt.Errorf("first and last name are required")
	}

	sponsor, err := e.lookupByID(ctx, opt.SponsorID)
	if err != nil {
		return nil, err
	}
	if err := domain.CanSponsor(sponsor); err != nil {
		return nil, err
	}

	orders, err := retry(ctx, e.log, "wix.ListEntitlementOrders", func() ([]domain.Order, error) {
		return e.wix.ListEntitlementOrders(ctx)
	})
	if err != nil {
		return nil, fmt.Errorf("list wix orders: %w", err)
	}
	// The dependent has no order of its own yet; its entitlement is purely
	// the sponsor's.
	now := e.opt.Now()
	ent := Resolve(&domain.Member{SponsorID: sponsor.ID, ManagedBy: domain.ManagedByFamily},
		LookupOne(sponsor), IndexOrders(orders, now), Roles{}, now, 0)
	sponsorEntitled := ent.Entitled

	if opt.WithUnifi {
		if err := e.requirePolicy(ctx); err != nil {
			return nil, err
		}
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
		SponsorID:     sponsor.ID,
		ManagedBy:     domain.ManagedByFamily,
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

	if !sponsorEntitled {
		e.suspendJustProvisioned(ctx, row, opt)
		row.Status = domain.StatusMemberSuspended
		if err := e.store.Upsert(ctx, row); err != nil {
			return row, err
		}
		return row, nil
	}

	if opt.WithGoogle && opt.PersonalEmail != "" {
		e.welcomeCreated(ctx, row, email, tempPW)
	}
	return row, nil
}

// suspendJustProvisioned suspends exactly the systems ProvisionDependent
// actually created in this call. It deliberately doesn't call e.deprovision
// (see ProvisionDependent's doc comment for why). Errors are logged, not
// returned: the row is persisted as suspended regardless, and any stray
// active account left behind by a failed suspend call here is exactly what
// the next reconcile pass's drift-fixing exists to catch.
func (e *Engine) suspendJustProvisioned(ctx context.Context, row *domain.Member, opt DependentOptions) {
	if opt.WithGoogle {
		if err := retryErr(ctx, e.log, "google.SuspendUser", func() error {
			return e.dir.SuspendUser(ctx, row.GoogleEmail)
		}); err != nil {
			e.log.Error("suspend newly provisioned dependent's google account failed", "email", row.GoogleEmail, "err", err)
		}
	}
	if opt.WithUnifi && row.UnifiUserID != "" {
		if err := retryErr(ctx, e.log, "unifi.Deactivate", func() error {
			return e.door.Deactivate(ctx, row.UnifiUserID)
		}); err != nil {
			e.log.Error("deactivate newly provisioned dependent's unifi account failed", "email", row.GoogleEmail, "err", err)
		}
	}
}
