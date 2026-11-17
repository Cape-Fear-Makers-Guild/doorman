// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
)

func TestRemoveFromFamily(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name          string
		managedBy     string
		status        string
		wantManagedBy string
	}{
		{"family dependent becomes manual, keeps access", domain.ManagedByFamily, domain.StatusMemberActive, domain.ManagedByManual},
		{"suspended dependent stays suspended", domain.ManagedByFamily, domain.StatusMemberSuspended, domain.ManagedByManual},
		{"sponsor-fallback Wix member stays Wix", domain.ManagedByWix, domain.StatusMemberActive, domain.ManagedByWix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng, dir, door, st := newManualTestEngine()
			sponsor := &domain.Member{WixMemberID: "wix-s", FirstName: "S", LastName: "P",
				ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
			if err := st.Upsert(ctx, sponsor); err != nil {
				t.Fatal(err)
			}
			m := &domain.Member{SponsorID: sponsor.ID, GoogleEmail: "kid@cfmakers.com", FirstName: "Kid", LastName: "P",
				ManagedBy: tc.managedBy, Status: tc.status}
			if tc.managedBy == domain.ManagedByWix {
				m.WixMemberID = "wix-kid"
			}
			if err := st.Upsert(ctx, m); err != nil {
				t.Fatal(err)
			}

			got, err := eng.RemoveFromFamily(ctx, m.ID)
			if err != nil {
				t.Fatalf("RemoveFromFamily: %v", err)
			}
			row, err := st.GetByID(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range []*domain.Member{got, row} {
				if r.SponsorID != "" || r.ManagedBy != tc.wantManagedBy || r.Status != tc.status {
					t.Errorf("row = sponsor %q managed_by %s status %s, want no sponsor, %s, %s",
						r.SponsorID, r.ManagedBy, r.Status, tc.wantManagedBy, tc.status)
				}
			}
			if len(dir.suspended) != 0 || len(door.deactivated) != 0 {
				t.Errorf("touched external accounts: suspended=%v deactivated=%v", dir.suspended, door.deactivated)
			}
		})
	}
}

func TestRemoveFromFamily_RejectsMemberWithoutSponsor(t *testing.T) {
	eng, _, _, st := newManualTestEngine()
	m := &domain.Member{FirstName: "Solo", ManagedBy: domain.ManagedByWix, WixMemberID: "wix-1", Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RemoveFromFamily(context.Background(), m.ID); !errors.Is(err, domain.ErrNotAllowed) {
		t.Errorf("err = %v, want ErrNotAllowed", err)
	}
}
