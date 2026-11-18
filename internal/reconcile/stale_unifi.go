// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"fmt"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
)

// ErrUnifiIDNotStale is returned by ClearStaleUnifi when the member's stored
// UniFi id is on the controller after all, so there is nothing to clear.
var ErrUnifiIDNotStale = errors.New("unifi user id is on the controller; not stale")

// ClearStaleUnifi drops a member's stored UniFi user id once a live listing
// confirms the controller doesn't have it (the stale_unifi_id problem — e.g.
// a former member whose door user wasn't moved to a new controller). It only
// updates doorman's own row: nothing on UniFi changes. Afterwards the row is
// treated like one that never had a door user: a suspended member simply
// stops being flagged, and gets a door user (adopted by email if one exists)
// when reactivated; an active own-plan member gets one on the next sync pass;
// a family dependent is linked to an existing door user with its email by
// the next sync pass, and otherwise shows missing_unifi_account.
//
// The live check, rather than trusting the dashboard snapshot, keeps a
// clear from racing a relink or a controller that was briefly unreachable
// when the snapshot was taken. It returns the row as it was before the clear,
// so the caller's audit line can name the id that was dropped.
func (e *Engine) ClearStaleUnifi(ctx context.Context, id string) (*domain.Member, error) {
	row, err := e.lookupAllowed(ctx, id, domain.MutateClearUnifi)
	if err != nil {
		return nil, err
	}
	onController, err := e.unifiUserIDs(ctx)
	if err != nil {
		return nil, err
	}
	if onController[row.UnifiUserID] {
		return nil, fmt.Errorf("member %s: %w", row.ID, ErrUnifiIDNotStale)
	}
	if err := e.clearUnifiID(ctx, row); err != nil {
		return nil, err
	}
	return row, nil
}

// ClearStaleUnifiResult reports what ClearStaleUnifiMany did.
type ClearStaleUnifiResult struct {
	// Cleared holds each cleared row as it was before the clear, so the
	// caller's audit lines can name the id that was dropped.
	Cleared []*domain.Member
	// Skipped counts ids left alone: no such member, no UniFi id any more, or
	// an id the controller has after all.
	Skipped int
}

// ClearStaleUnifiMany is ClearStaleUnifi for a batch, from one controller
// listing (the Problems page's "Clear all" on the stale_unifi_id group).
// Members that no longer qualify are skipped and counted rather than failing
// the batch, so a pass that relinked one of them since the page loaded doesn't
// block the rest. A failed listing clears nothing.
func (e *Engine) ClearStaleUnifiMany(ctx context.Context, ids []string) (ClearStaleUnifiResult, error) {
	var res ClearStaleUnifiResult
	onController, err := e.unifiUserIDs(ctx)
	if err != nil {
		return res, err
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		row, err := e.lookupAllowed(ctx, id, domain.MutateClearUnifi)
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, domain.ErrNotAllowed) {
			res.Skipped++
			continue
		}
		if err != nil {
			return res, err
		}
		if onController[row.UnifiUserID] {
			res.Skipped++
			continue
		}
		if err := e.clearUnifiID(ctx, row); err != nil {
			return res, err
		}
		res.Cleared = append(res.Cleared, row)
	}
	return res, nil
}

// unifiUserIDs lists the controller and returns the set of its user ids.
func (e *Engine) unifiUserIDs(ctx context.Context) (map[string]bool, error) {
	users, err := retry(ctx, e.log, "unifi.ListUsers", func() ([]unifi.User, error) {
		return e.door.ListUsers(ctx)
	})
	if err != nil {
		return nil, fmt.Errorf("list unifi users: %w", err)
	}
	ids := make(map[string]bool, len(users))
	for _, u := range users {
		ids[u.ID] = true
	}
	return ids, nil
}

func (e *Engine) clearUnifiID(ctx context.Context, row *domain.Member) error {
	if err := e.store.ClearStaleUnifiID(ctx, row.ID); err != nil {
		return err
	}
	e.log.Info("cleared stale unifi user id", "member_id", row.ID, "unifi_user_id", row.UnifiUserID)
	return nil
}
