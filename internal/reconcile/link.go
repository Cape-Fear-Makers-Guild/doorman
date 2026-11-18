// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
)

// ErrLinkNeedsApply is returned when a link would correct a door user's email
// but the process is running read-only.
var ErrLinkNeedsApply = errors.New("this link corrects the UniFi user's email, which needs apply mode (LINKS_APPLY=true or RECONCILE_APPLY=true)")

// ErrBusy is returned by Runner.Do/Trigger when another operation (a reconcile
// pass, or any other Do) already holds the runner's lock, rather than making
// the caller wait out something that can run far longer than its own request.
var ErrBusy = errors.New("another operation is in progress — try again in a moment")

// LinkAccounts adopts pre-existing Google and/or UniFi accounts into the member
// row for a Wix member, so later passes see them as already provisioned instead
// of creating duplicates. It re-reads Wix orders to derive the row's status from
// current entitlement rather than assuming active. It never reactivates a
// deactivated UniFi door user itself — if the member turns out to be entitled,
// the next reconcile pass reactivates it as ordinary drift correction, same as
// any other member. The only outbound mutation here is the optional UniFi email
// correction, gated on apply.
func (e *Engine) LinkAccounts(ctx context.Context, req domain.LinkRequest, apply bool) error {
	if req.WixMemberID == "" {
		return errors.New("link: wix member id required")
	}
	if req.GoogleUserID == "" && req.GoogleEmail == "" && req.UnifiUserID == "" {
		return errors.New("link: nothing to link (no Google or UniFi account given)")
	}
	if req.UnifiEmailFix != "" && req.UnifiUserID == "" {
		return errors.New("link: email correction given without a UniFi user")
	}

	// UniFi email correction first: if it fails we haven't claimed anything in
	// the store yet, so the proposal simply reappears on the next snapshot.
	if req.UnifiEmailFix != "" {
		if !apply {
			return ErrLinkNeedsApply
		}
		if err := retryErr(ctx, e.log, "unifi.UpdateUserEmail", func() error {
			return e.door.UpdateUserEmail(ctx, req.UnifiUserID, req.UnifiEmailFix)
		}); err != nil {
			return fmt.Errorf("link: update unifi email: %w", err)
		}
	}

	// Status is derived from current Wix entitlement rather than assumed active:
	// a link can just as easily adopt accounts for a member whose order has
	// already lapsed (e.g. correcting an earlier bad link), and a hardcoded
	// "active" would misreport them until the next reconcile pass caught it.
	orders, err := retry(ctx, e.log, "wix.ListEntitlementOrders", func() ([]domain.Order, error) {
		return e.wix.ListEntitlementOrders(ctx)
	})
	if err != nil {
		return fmt.Errorf("link: list wix orders: %w", err)
	}
	status := domain.StatusMemberSuspended
	if _, ok := EntitledBuyers(orders, e.opt.Now())[req.WixMemberID]; ok {
		status = domain.StatusMemberActive
	}

	row, err := e.store.GetByWixID(ctx, req.WixMemberID)
	switch {
	case err == nil:
	case errors.Is(err, store.ErrNotFound):
		row = &domain.Member{
			WixMemberID:   req.WixMemberID,
			FirstName:     req.FirstName,
			LastName:      req.LastName,
			PersonalEmail: req.PersonalEmail,
			PlanName:      req.PlanName,
			ManagedBy:     domain.ManagedByWix,
			// The account already exists and the member already has its password:
			// nothing to welcome them to. Left false, ListWelcomePending would pick
			// the row up and resendWelcome would reset a working Google password and
			// mail out a temporary one.
			WelcomeSent: true,
		}
	default:
		return fmt.Errorf("link: look up member: %w", err)
	}
	row.Status = status

	if req.GoogleEmail != "" {
		row.GoogleEmail = req.GoogleEmail
	}
	if req.GoogleUserID != "" {
		row.GoogleUserID = req.GoogleUserID
	}
	if req.UnifiUserID != "" {
		row.UnifiUserID = req.UnifiUserID
	}
	if err := e.store.Upsert(ctx, row); err != nil {
		return fmt.Errorf("link: persist member: %w", err)
	}

	e.log.Info("linked pre-existing accounts to member",
		"wix_member_id", req.WixMemberID, "member_id", row.ID,
		"google_email", row.GoogleEmail, "unifi_user_id", row.UnifiUserID,
		"unifi_email_fix", req.UnifiEmailFix != "", "status", status)
	return nil
}

// LinkFamily adopts pre-existing Google and/or UniFi accounts into a
// family-managed dependent member row, whose access rides on the sponsor's
// entitlement rather than an order of its own (see ReconcileOnce's family
// cascade). The sponsor must already be a ManagedByWix member — chaining a
// dependent off another dependent isn't allowed (issue #57). Unlike
// LinkAccounts this never corrects a UniFi email: the family-match tier has no
// Wix-side email to correct toward, so it only ever adopts accounts as-is and
// makes no mutating third-party calls.
func (e *Engine) LinkFamily(ctx context.Context, req domain.FamilyLinkRequest) error {
	if req.SponsorID == "" {
		return errors.New("link family: sponsor id required")
	}
	if req.GoogleUserID == "" && req.GoogleEmail == "" && req.UnifiUserID == "" {
		return errors.New("link family: nothing to link (no Google or UniFi account given)")
	}

	sponsor, err := e.store.GetByID(ctx, req.SponsorID)
	if err != nil {
		return fmt.Errorf("link family: look up sponsor: %w", err)
	}
	if err := domain.CanSponsor(sponsor); err != nil {
		return fmt.Errorf("link family: %w", err)
	}

	orders, err := retry(ctx, e.log, "wix.ListEntitlementOrders", func() ([]domain.Order, error) {
		return e.wix.ListEntitlementOrders(ctx)
	})
	if err != nil {
		return fmt.Errorf("link family: list wix orders: %w", err)
	}
	// The dependent has no order of its own yet (this is a brand-new family
	// row); its entitlement is purely the sponsor's.
	ent := Resolve(&domain.Member{SponsorID: sponsor.ID, ManagedBy: domain.ManagedByFamily},
		LookupOne(sponsor), IndexOrders(orders, e.opt.Now()), Roles{}, e.opt.Now(), 0)
	status := domain.StatusMemberSuspended
	if ent.Entitled {
		status = domain.StatusMemberActive
	}

	row, err := e.findFamilyRow(ctx, req)
	if err != nil {
		return err
	}
	if row == nil {
		row = &domain.Member{
			SponsorID: req.SponsorID,
			FirstName: req.FirstName,
			LastName:  req.LastName,
			ManagedBy: domain.ManagedByFamily,
			// The account(s) already exist and the dependent already has their
			// password: nothing to welcome them to (same reasoning as LinkAccounts).
			WelcomeSent: true,
		}
	}
	row.Status = status
	if req.PersonalEmail != "" {
		row.PersonalEmail = req.PersonalEmail
	}
	if req.GoogleEmail != "" {
		row.GoogleEmail = req.GoogleEmail
	}
	if req.GoogleUserID != "" {
		row.GoogleUserID = req.GoogleUserID
	}
	if req.UnifiUserID != "" {
		row.UnifiUserID = req.UnifiUserID
	}
	if err := e.store.Upsert(ctx, row); err != nil {
		return fmt.Errorf("link family: persist member: %w", err)
	}

	e.log.Info("linked pre-existing accounts to family dependent",
		"sponsor_id", req.SponsorID, "member_id", row.ID,
		"google_email", row.GoogleEmail, "unifi_user_id", row.UnifiUserID, "status", status)
	return nil
}

// LinkExistingDependent links an already-existing member row to the given
// Wix-managed sponsor as a fallback for entitlement. Unlike LinkFamily (which
// adopts external Google/UniFi accounts discovered via the Links page's
// family-match tier) or ProvisionDependent (which creates a brand-new row),
// this handles the case where both people are already separate rows in
// doorman — e.g. two members who joined independently and later turn out to
// be family. It never creates or touches a Google/UniFi account; only the
// member row's ManagedBy/SponsorID/Status change.
//
// A manual member becomes ManagedByFamily, same as before: it has no orders
// of its own, so its access rides entirely on the sponsor.
//
// A Wix-managed member (e.g. someone who joined individually and then
// canceled) stays ManagedByWix — it keeps syncing its own identity and orders
// from Wix — but gains SponsorID as a fallback: entitled(member) :=
// entitled(own orders) OR entitled(sponsor). That way linking never requires
// deleting their Wix history, and if they resubscribe on their own, their own
// order takes over again with no further action needed.
func (e *Engine) LinkExistingDependent(ctx context.Context, sponsorID, memberID string) (*domain.Member, error) {
	if sponsorID == memberID {
		return nil, fmt.Errorf("link family: a member cannot sponsor itself")
	}
	sponsor, err := e.store.GetByID(ctx, sponsorID)
	if err != nil {
		return nil, fmt.Errorf("link family: look up sponsor: %w", err)
	}
	if err := domain.CanSponsor(sponsor); err != nil {
		return nil, fmt.Errorf("link family: %w", err)
	}
	row, err := e.lookupByID(ctx, memberID)
	if err != nil {
		return nil, fmt.Errorf("link family: %w", err)
	}
	if err := domain.Allow(row, domain.MutateBecomeDependent); err != nil {
		return nil, fmt.Errorf("link family: %w", err)
	}

	orders, err := retry(ctx, e.log, "wix.ListEntitlementOrders", func() ([]domain.Order, error) {
		return e.wix.ListEntitlementOrders(ctx)
	})
	if err != nil {
		return nil, fmt.Errorf("link family: list wix orders: %w", err)
	}
	now := e.opt.Now()
	// row.SponsorID isn't set yet, so build a throwaway copy carrying it —
	// Resolve needs SponsorID to consider the sponsor side at all.
	prospective := *row
	prospective.SponsorID = sponsorID
	ent := Resolve(&prospective, LookupOne(sponsor), IndexOrders(orders, now), Roles{}, now, 0)
	status := domain.StatusMemberSuspended
	if ent.Entitled {
		status = domain.StatusMemberActive
	}

	row.SponsorID = sponsorID
	if row.ManagedBy == domain.ManagedByManual {
		row.ManagedBy = domain.ManagedByFamily
	}
	row.Status = status
	if err := e.store.Upsert(ctx, row); err != nil {
		return nil, fmt.Errorf("link family: persist member: %w", err)
	}

	e.log.Info("linked existing member as family dependent",
		"sponsor_id", sponsorID, "member_id", row.ID, "own_entitled", ent.Source == SourceOwn, "status", status)
	return row, nil
}

// RemoveFromFamily detaches a member from its sponsor — the inverse of
// LinkExistingDependent. Like it, it only changes doorman's own row and never
// touches a Google/UniFi account:
//
//   - A family dependent becomes ManagedByManual with its current Status kept,
//     so whoever had access keeps it (and whoever was suspended stays so)
//     until an admin deprovisions, reactivates, or deletes it — sync passes
//     leave manual rows alone.
//   - A Wix-managed row with a sponsor fallback just loses the fallback; the
//     next sync pass re-resolves it against its own Wix order alone, and
//     suspends it then if that order isn't entitled.
func (e *Engine) RemoveFromFamily(ctx context.Context, id string) (*domain.Member, error) {
	row, err := e.lookupAllowed(ctx, id, domain.MutateLeaveFamily)
	if err != nil {
		return nil, fmt.Errorf("remove from family: %w", err)
	}
	formerSponsor := row.SponsorID
	row.SponsorID = ""
	if row.ManagedBy == domain.ManagedByFamily {
		row.ManagedBy = domain.ManagedByManual
	}
	if err := e.store.Upsert(ctx, row); err != nil {
		return nil, fmt.Errorf("remove from family: persist member: %w", err)
	}
	e.log.Info("removed member from family",
		"member_id", row.ID, "former_sponsor_id", formerSponsor, "managed_by", row.ManagedBy, "status", row.Status)
	return row, nil
}

// findFamilyRow looks for an existing dependent row this request should update
// rather than duplicate: first by an identity (Google/UniFi user id) already
// recorded against this sponsor, then — since the two sides of one dependent
// can be proposed and confirmed separately when they didn't pair up at
// proposal time — by the same sponsor and name with the requested side still
// unset. Returns (nil, nil) when nothing matches, meaning a fresh row is
// warranted.
func (e *Engine) findFamilyRow(ctx context.Context, req domain.FamilyLinkRequest) (*domain.Member, error) {
	rows, err := e.store.ListByManagedBy(ctx, domain.ManagedByFamily)
	if err != nil {
		return nil, fmt.Errorf("link family: list existing dependents: %w", err)
	}
	for _, row := range rows {
		if row.SponsorID != req.SponsorID {
			continue
		}
		if req.GoogleUserID != "" && row.GoogleUserID == req.GoogleUserID {
			return row, nil
		}
		if req.UnifiUserID != "" && row.UnifiUserID == req.UnifiUserID {
			return row, nil
		}
	}
	for _, row := range rows {
		if row.SponsorID != req.SponsorID {
			continue
		}
		if !strings.EqualFold(row.FirstName, req.FirstName) || !strings.EqualFold(row.LastName, req.LastName) {
			continue
		}
		if req.GoogleUserID != "" && row.GoogleUserID == "" {
			return row, nil
		}
		if req.UnifiUserID != "" && row.UnifiUserID == "" {
			return row, nil
		}
	}
	return nil, nil
}
