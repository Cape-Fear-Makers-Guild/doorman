// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"errors"
	"fmt"
)

// Mutation names a write action the dashboard can request against a member
// row. It's the vocabulary Allow speaks: every layer that needs to know
// whether a mutation is permitted — a web pre-check, a reconcile re-check, or
// a template deciding whether to render a button — asks Allow with one of
// these rather than re-encoding the managed_by matrix itself.
type Mutation string

const (
	// MutateEdit changes a member's name/personal email in place.
	MutateEdit Mutation = "edit"
	// MutateDelete permanently removes a member row.
	MutateDelete Mutation = "delete"
	// MutateDeprovision suspends a member's Google/UniFi access.
	MutateDeprovision Mutation = "deprovision"
	// MutateReactivate restores a deprovisioned member's Google/UniFi access.
	MutateReactivate Mutation = "reactivate"
	// MutateResendWelcome resets a member's Google password and re-sends the
	// welcome email.
	MutateResendWelcome Mutation = "resend_welcome"
	// MutateSponsor is whether a member may sponsor a family dependent's
	// entitlement — either a brand-new one (ProvisionDependent) or an
	// existing member row being linked under it (LinkExistingDependent).
	MutateSponsor Mutation = "sponsor"
	// MutateBecomeDependent is whether a member row may itself be converted
	// into (or linked as) a family dependent of some other sponsor.
	MutateBecomeDependent Mutation = "become_dependent"
	// MutateLeaveFamily detaches a member from its sponsor (clears SponsorID).
	MutateLeaveFamily Mutation = "leave_family"
	// MutateClearUnifi drops a stored UniFi user id the controller no longer
	// knows (stale_unifi_id), leaving the row with no door user linked.
	MutateClearUnifi Mutation = "clear_unifi"
)

// ErrNotAllowed is the sentinel every Allow rejection wraps, so a caller can
// test "the rule said no" with errors.Is instead of matching on message text.
var ErrNotAllowed = errors.New("mutation not allowed for this member")

// Allow reports why m may not undergo mut, or nil if it may. It is the single
// definition of the managed_by permission matrix — who may edit, delete,
// deprovision, reactivate, sponsor, or be sponsored — so that rule exists in
// exactly one place instead of being re-derived by web pre-checks, reconcile
// re-checks, and template branches independently.
//
//   - Edit and Delete are offered for manual AND family rows — both are
//     locally-created with a name/email to edit (or, for delete, a row to
//     remove), and nothing else offers a way to do either. A Wix row has no
//     local name/email to edit, and its lifecycle is driven by the
//     entitlement diff instead.
//   - Deprovision and Reactivate stay manual-only, unlike Edit/Delete: a
//     family row's active/suspended status is already driven automatically
//     every reconcile pass by its sponsor's entitlement (see the cascade in
//     reconcile.Engine.ReconcileOnce), so a manual toggle here would just get
//     overridden by the next pass. A Wix row's status is driven by the
//     entitlement diff the same way.
//   - ResendWelcome applies to any managed_by: resetting a password and
//     re-sending an email doesn't touch status or the entitlement diff, so
//     it's safe to offer for a Wix-managed member too.
//   - Sponsor requires a Wix-managed member — a dependent can't sponsor
//     another dependent (issue #57) — the same rule as CanSponsor, which this
//     delegates to.
//   - BecomeDependent (being linked under a sponsor) is offered for manual or
//     Wix rows: a family dependent already rides on a different sponsor, and
//     re-linking it here is out of scope.
//   - LeaveFamily (detaching from a sponsor) is offered for any row that has
//     a SponsorID: a family dependent becomes a manual member, and a Wix row
//     with a sponsor fallback simply loses the fallback. Unlike the rest of
//     the matrix, this keys on SponsorID rather than managed_by alone.
//   - ClearUnifi (dropping a stale UniFi id) is offered for any managed_by
//     whose row has a UniFi id at all. Whether that id is really stale is a
//     controller fact, re-checked live by reconcile.Engine.ClearStaleUnifi.
func Allow(m *Member, mut Mutation) error {
	if m == nil {
		return fmt.Errorf("%w: no member", ErrNotAllowed)
	}
	switch mut {
	case MutateEdit, MutateDelete:
		if m.ManagedBy != ManagedByManual && m.ManagedBy != ManagedByFamily {
			return fmt.Errorf("%w: member %s is not manually or family managed", ErrNotAllowed, m.ID)
		}
	case MutateDeprovision, MutateReactivate:
		if m.ManagedBy != ManagedByManual {
			return fmt.Errorf("%w: member %s is not manually managed", ErrNotAllowed, m.ID)
		}
	case MutateResendWelcome:
		// Any managed_by may have its welcome email resent.
	case MutateSponsor:
		if err := CanSponsor(m); err != nil {
			return fmt.Errorf("%w: %s", ErrNotAllowed, err)
		}
	case MutateLeaveFamily:
		if m.SponsorID == "" {
			return fmt.Errorf("%w: member %s has no sponsor", ErrNotAllowed, m.ID)
		}
		if m.ManagedBy != ManagedByFamily && m.ManagedBy != ManagedByWix {
			return fmt.Errorf("%w: member %s is not a family dependent or sponsor-fallback member", ErrNotAllowed, m.ID)
		}
	case MutateClearUnifi:
		if m.UnifiUserID == "" {
			return fmt.Errorf("%w: member %s has no UniFi user id", ErrNotAllowed, m.ID)
		}
	case MutateBecomeDependent:
		if m.ManagedBy != ManagedByManual && m.ManagedBy != ManagedByWix {
			return fmt.Errorf("%w: member %s is already a family dependent", ErrNotAllowed, m.ID)
		}
	default:
		return fmt.Errorf("%w: unknown mutation %q", ErrNotAllowed, mut)
	}
	return nil
}

// Allows is Allow reduced to a bool, for templates deciding whether to render
// a write action.
func Allows(m *Member, mut Mutation) bool {
	return Allow(m, mut) == nil
}
