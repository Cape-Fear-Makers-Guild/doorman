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

// ErrLinkNeedsApply is returned when a link would mutate UniFi (correcting a door
// user's email, or reactivating one) but the process is running read-only.
var ErrLinkNeedsApply = errors.New("this link mutates the UniFi user (email correction or reactivation), which needs apply mode (LINKS_APPLY=true or RECONCILE_APPLY=true)")

// ErrLinkBusy is returned when a reconcile pass is in flight: the link would have
// to wait out a pass that can run far longer than the request asking for it.
var ErrLinkBusy = errors.New("a reconcile pass is running — try again once it finishes")

// LinkAccounts adopts pre-existing Google and/or UniFi accounts into the member
// row for a Wix member, so later passes see them as already provisioned instead
// of creating duplicates. Everything it needs comes from the caller (the cached
// snapshot), so it reads nothing from Wix or Google; the only outbound calls are
// the optional UniFi email correction and reactivation, both gated on apply.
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
	if req.UnifiReactivate && req.UnifiUserID == "" {
		return errors.New("link: reactivation given without a UniFi user")
	}

	// UniFi first: if it fails we haven't claimed anything in the store yet, so the
	// proposal simply reappears on the next snapshot.
	if req.UnifiEmailFix != "" || req.UnifiReactivate {
		if !apply {
			return ErrLinkNeedsApply
		}
	}
	if req.UnifiEmailFix != "" {
		if err := retryErr(ctx, e.log, "unifi.UpdateUserEmail", func() error {
			return e.door.UpdateUserEmail(ctx, req.UnifiUserID, req.UnifiEmailFix)
		}); err != nil {
			return fmt.Errorf("link: update unifi email: %w", err)
		}
	}
	if req.UnifiReactivate {
		if err := retryErr(ctx, e.log, "unifi.Reactivate", func() error {
			return e.door.Reactivate(ctx, req.UnifiUserID)
		}); err != nil {
			return fmt.Errorf("link: reactivate unifi: %w", err)
		}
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
			Status:        domain.StatusMemberActive,
			// The account already exists and the member already has its password:
			// nothing to welcome them to. Left false, ListWelcomePending would pick
			// the row up and resendWelcome would reset a working Google password and
			// mail out a temporary one.
			WelcomeSent: true,
		}
	default:
		return fmt.Errorf("link: look up member: %w", err)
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
		return fmt.Errorf("link: persist member: %w", err)
	}

	e.log.Info("linked pre-existing accounts to member",
		"wix_member_id", req.WixMemberID, "member_id", row.ID,
		"google_email", row.GoogleEmail, "unifi_user_id", row.UnifiUserID,
		"unifi_email_fix", req.UnifiEmailFix != "", "unifi_reactivate", req.UnifiReactivate)
	return nil
}
