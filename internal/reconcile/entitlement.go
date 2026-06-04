// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

// IsEntitled reports whether a single Wix order currently grants access.
//
//   - ACTIVE   → entitled (includes lifetime, where EndDate == nil).
//   - CANCELED → entitled while still inside the paid-through period (EndDate in
//     the future, or nil meaning open-ended).
//   - PAUSED / ENDED / DRAFT / PENDING → not entitled. PAUSED in particular means
//     suspend immediately (no grace period — PLAN §1).
func IsEntitled(o domain.Order, now time.Time) bool {
	switch o.Status {
	case domain.StatusActive:
		return true
	case domain.StatusCanceled:
		return o.EndDate == nil || o.EndDate.After(now)
	default:
		return false
	}
}

// EntitledBuyers aggregates orders by buyer and returns the set of Wix member ids
// that have at least one entitled order. A person is entitled if ANY of their
// orders is entitled.
func EntitledBuyers(orders []domain.Order, now time.Time) map[string]struct{} {
	entitled := make(map[string]struct{})
	for _, o := range orders {
		if o.BuyerMemberID == "" {
			continue
		}
		if IsEntitled(o, now) {
			entitled[o.BuyerMemberID] = struct{}{}
		}
	}
	return entitled
}
