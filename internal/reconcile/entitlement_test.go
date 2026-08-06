// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

func TestIsEntitled(t *testing.T) {
	now := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)
	past := now.Add(-24 * time.Hour)
	future := now.Add(24 * time.Hour)

	cases := []struct {
		name string
		o    domain.Order
		want bool
	}{
		{"active", domain.Order{Status: domain.StatusActive}, true},
		{"active lifetime (nil end)", domain.Order{Status: domain.StatusActive, EndDate: nil}, true},
		{"canceled future (paid through)", domain.Order{Status: domain.StatusCanceled, EndDate: &future}, true},
		{"canceled open-ended", domain.Order{Status: domain.StatusCanceled, EndDate: nil}, true},
		{"canceled past", domain.Order{Status: domain.StatusCanceled, EndDate: &past}, false},
		{"paused suspends immediately", domain.Order{Status: domain.StatusPaused}, false},
		{"ended", domain.Order{Status: domain.StatusEnded}, false},
		{"draft", domain.Order{Status: domain.StatusDraft}, false},
		{"pending", domain.Order{Status: domain.StatusPending}, false},
		{"founding member active", domain.Order{Status: domain.StatusActive, PlanName: "Founding Member"}, false},
		{"founding member canceled open-ended", domain.Order{Status: domain.StatusCanceled, PlanName: "Founding Member"}, false},
		{"founding member case-insensitive", domain.Order{Status: domain.StatusActive, PlanName: "founding member"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsEntitled(tc.o, now); got != tc.want {
				t.Errorf("IsEntitled(%+v) = %v, want %v", tc.o, got, tc.want)
			}
		})
	}
}

func TestEntitledBuyers_AnyOrderEntitles(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Hour)
	orders := []domain.Order{
		{Status: domain.StatusEnded, BuyerMemberID: "alice"},                  // not entitled
		{Status: domain.StatusActive, BuyerMemberID: "alice"},                 // entitles alice
		{Status: domain.StatusCanceled, EndDate: &past, BuyerMemberID: "bob"}, // expired
		{Status: domain.StatusActive, BuyerMemberID: ""},                      // no buyer, ignored
	}
	got := EntitledBuyers(orders, now)
	if _, ok := got["alice"]; !ok {
		t.Errorf("alice should be entitled")
	}
	if _, ok := got["bob"]; ok {
		t.Errorf("bob should NOT be entitled (canceled+past)")
	}
	if len(got) != 1 {
		t.Errorf("expected exactly 1 entitled buyer, got %d: %v", len(got), got)
	}
}

func TestEntitledBuyers_FoundingMemberExcluded(t *testing.T) {
	now := time.Now()
	orders := []domain.Order{
		{Status: domain.StatusActive, PlanName: "Founding Member", BuyerMemberID: "carol"},
		{Status: domain.StatusActive, PlanName: "Founding Member", BuyerMemberID: "dave"},
		{Status: domain.StatusActive, PlanName: "Maker Membership", BuyerMemberID: "dave"},
	}
	got := EntitledBuyers(orders, now)
	if _, ok := got["carol"]; ok {
		t.Errorf("carol should NOT be entitled (founding member only)")
	}
	if _, ok := got["dave"]; !ok {
		t.Errorf("dave should be entitled (has a real membership order too)")
	}
	if len(got) != 1 {
		t.Errorf("expected exactly 1 entitled buyer, got %d: %v", len(got), got)
	}
}
