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

// ErrLinkNeedsApply is returned when a link would correct a door user's email
// but the process is running read-only.
var ErrLinkNeedsApply = errors.New("this link corrects the UniFi user's email, which needs apply mode (LINKS_APPLY=true or RECONCILE_APPLY=true)")

// ErrLinkBusy is returned when a reconcile pass is in flight: the link would have
// to wait out a pass that can run far longer than the request asking for it.
var ErrLinkBusy = errors.New("a reconcile pass is running — try again once it finishes")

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
